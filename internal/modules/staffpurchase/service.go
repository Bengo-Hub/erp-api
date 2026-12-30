// Package staffpurchase keeps what employees buy from the company and pay from their salary. A sale at
// the till on credit or layaway arrives from pos-api, keyed on the shared auth user id; HR writes
// down the others (entries.go). Payroll takes each one off the pay from its month on.
package staffpurchase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	subs "github.com/Bengo-Hub/erp-api/internal/platform/subscriptions"
)

// ErrNotEntitled is returned when the tenant's plan does not include staff_fund_from_salary.
var ErrNotEntitled = errors.New("staff_fund_from_salary feature not included in the tenant's plan")

// ErrNotStaff is returned when the buyer cannot be an employee (a platform system account).
var ErrNotStaff = errors.New("the buyer is not staff of this company")

// FeatureCode is the premium entitlement that unlocks staff fund-from-salary credit.
const FeatureCode = "staff_fund_from_salary"

// Service creates + reconciles staff-purchase recoverables.
type Service struct {
	orm       *ent.Client
	employees *employees.Service
	subs      *subs.Client
	publisher *events.Publisher
	log       *zap.Logger
}

func NewService(orm *ent.Client, empSvc *employees.Service, subsClient *subs.Client, publisher *events.Publisher, log *zap.Logger) *Service {
	return &Service{orm: orm, employees: empSvc, subs: subsClient, publisher: publisher, log: log.Named("staffpurchase")}
}

// CreateInput is the S2S payload from pos-api.
type CreateInput struct {
	AuthUserID        uuid.UUID
	Origin            string // layaway | credit_sale
	POSReference      string
	SourceKey         string // pos:layaway:<id> | pos:credit_sale:<id>
	Principal         decimal.Decimal
	InstallmentAmount decimal.Decimal
	InstallmentsTotal int
	EmployeeEmail     string
	EmployeeName      string
	Description       string // what was bought, for the payslip
}

// Result is returned to pos-api.
type Result struct {
	ID          uuid.UUID       `json:"id"`
	EmployeeID  uuid.UUID       `json:"employee_id"`
	Outstanding decimal.Decimal `json:"outstanding"`
	Status      string          `json:"status"`
}

// Create is idempotent on (tenant, source_key): a replay returns the existing recoverable. It
// resolves/creates the employee from the auth user id (get-or-create, so an as-yet-unsynced staff
// member is materialised just-in-time), enforces the premium feature, then creates the recoverable.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, in CreateInput) (*Result, error) {
	if strings.TrimSpace(in.SourceKey) == "" {
		return nil, errors.New("source_key is required")
	}
	// Idempotency: return the existing recoverable if this source_key was already ingested.
	if existing, err := s.orm.StaffPurchaseDeduction.Query().
		Where(staffpurchasededuction.TenantID(tenantID), staffpurchasededuction.SourceKey(in.SourceKey)).
		Only(ctx); err == nil && existing != nil {
		return s.toResult(existing), nil
	}

	// Premium gate (fail-open on pricing-API outage; hard-deny only on an authoritative "not entitled").
	if s.subs != nil && !s.subs.HasFeature(ctx, tenantID, FeatureCode) {
		return nil, ErrNotEntitled
	}

	// Resolve or create the employee from the shared auth user id. pos-api recovers this purchase
	// from salary, so it vouches the buyer is staff; a system account is still never an employee.
	emp, _, err := s.employees.ProjectAuthMember(ctx, employees.AuthMember{
		TenantID: tenantID, AuthUserID: in.AuthUserID, Email: in.EmployeeEmail, FullName: in.EmployeeName,
		VouchedStaff: true,
	})
	if err != nil {
		return nil, err
	}
	if emp == nil {
		return nil, ErrNotStaff
	}

	origin := staffpurchasededuction.Origin(in.Origin)
	if origin != staffpurchasededuction.OriginLayaway && origin != staffpurchasededuction.OriginCreditSale {
		origin = staffpurchasededuction.OriginCreditSale
	}
	install := in.InstallmentAmount
	if !install.IsPositive() {
		install = in.Principal // default: recover in one period
	}

	row, err := s.orm.StaffPurchaseDeduction.Create().
		SetTenantID(tenantID).
		SetEmployeeID(emp.ID).
		SetOrigin(origin).
		SetPosReference(in.POSReference).
		SetSourceKey(in.SourceKey).
		SetDescription(shorten(in.Description)).
		SetPurchasedOn(day(time.Now().UTC())).
		SetPrincipal(in.Principal).
		SetInstallmentAmount(install).
		SetInstallmentsTotal(in.InstallmentsTotal).
		SetStatus("active").
		SetIsActive(true).
		Save(ctx)
	if err != nil {
		return nil, err
	}

	// Reverse-sync hint: let POS learn this employee's HR number (best-effort).
	if s.publisher != nil {
		empNo := ""
		if emp.EmployeeNumber != nil {
			empNo = *emp.EmployeeNumber
		}
		_ = s.publisher.Publish(ctx, tenantID, emp.ID, "employee.upserted", map[string]any{
			"employee_id":     emp.ID.String(),
			"auth_user_id":    in.AuthUserID.String(),
			"employee_number": empNo,
			"name":            in.EmployeeName,
		})
	}
	return s.toResult(row), nil
}

// shorten cuts a description from the till to the length the payslip has room for.
func shorten(text string) string {
	r := []rune(strings.TrimSpace(text))
	if len(r) > maxDescription {
		return strings.TrimSpace(string(r[:maxDescription-3])) + "..."
	}
	return string(r)
}

func (s *Service) toResult(r *ent.StaffPurchaseDeduction) *Result {
	return &Result{
		ID:          r.ID,
		EmployeeID:  r.EmployeeID,
		Outstanding: r.Principal.Sub(r.AmountRecovered),
		Status:      r.Status.String(),
	}
}

// StatusRow summarises one employee's outstanding staff-purchase balance for the reconcile view.
type StatusRow struct {
	EmployeeID     uuid.UUID       `json:"employee_id"`
	EmployeeName   string          `json:"employee_name"`
	EmployeeNumber string          `json:"employee_number"`
	OpenCount      int             `json:"open_count"`
	Principal      decimal.Decimal `json:"principal"`
	Recovered      decimal.Decimal `json:"recovered"`
	Outstanding    decimal.Decimal `json:"outstanding"`
}

// SyncStatus returns per-employee staff-purchase summaries (open balances + recovery progress), the
// largest balance first.
func (s *Service) SyncStatus(ctx context.Context, tenantID uuid.UUID) ([]StatusRow, error) {
	var sums []struct {
		EmployeeID uuid.UUID       `json:"employee_id"`
		IsActive   bool            `json:"is_active"`
		N          int             `json:"n"`
		Principal  decimal.Decimal `json:"principal"`
		Recovered  decimal.Decimal `json:"recovered"`
	}
	err := s.orm.StaffPurchaseDeduction.Query().Where(staffpurchasededuction.TenantID(tenantID)).
		GroupBy(staffpurchasededuction.FieldEmployeeID, staffpurchasededuction.FieldIsActive).
		Aggregate(ent.As(ent.Count(), "n"), ent.As(ent.Sum(staffpurchasededuction.FieldPrincipal), "principal"),
			ent.As(ent.Sum(staffpurchasededuction.FieldAmountRecovered), "recovered")).Scan(ctx, &sums)
	if err != nil {
		return nil, fmt.Errorf("staffpurchase: balances: %w", err)
	}
	byEmp, ids := map[uuid.UUID]*StatusRow{}, []uuid.UUID{}
	for _, r := range sums {
		sr := byEmp[r.EmployeeID]
		if sr == nil {
			sr = &StatusRow{EmployeeID: r.EmployeeID}
			byEmp[r.EmployeeID], ids = sr, append(ids, r.EmployeeID)
		}
		sr.Principal, sr.Recovered = sr.Principal.Add(r.Principal), sr.Recovered.Add(r.Recovered)
		if r.IsActive {
			sr.OpenCount += r.N
		}
	}
	names, err := s.employees.People(ctx, tenantID, ids...)
	if err != nil {
		return nil, err
	}
	out := make([]StatusRow, 0, len(byEmp))
	for id, sr := range byEmp {
		sr.EmployeeName, sr.EmployeeNumber = names[id].Name, names[id].EmployeeNumber
		sr.Outstanding = sr.Principal.Sub(sr.Recovered)
		out = append(out, *sr)
	}
	sort.Slice(out, func(i, j int) bool {
		if c := out[i].Outstanding.Cmp(out[j].Outstanding); c != 0 {
			return c > 0
		}
		return out[i].EmployeeName < out[j].EmployeeName
	})
	return out, nil
}
