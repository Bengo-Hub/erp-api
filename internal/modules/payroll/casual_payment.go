package payroll

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/advance"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/tenantref"
)

// CasualPaymentInput is the unified create/update payload for a casual payment (both a direct
// payout to a casual employee and a reimbursement to a PM who paid an informal worker).
type CasualPaymentInput struct {
	SettlementMode      string // direct_payout | reimburse_engager
	EmployeeID          *uuid.UUID
	WorkerName          string
	WorkerIDNumber      string
	WorkerPhone         string
	EngagedByEmployeeID *uuid.UUID
	ImprestAdvanceID    *uuid.UUID
	WageType            string
	Quantity            decimal.Decimal
	Rate                decimal.Decimal
	TaskDescription     string
	WorkDate            *time.Time
	PaymentDate         *time.Time
	PayrollMonth        *time.Time
	ProjectID           *uuid.UUID
	CostCenterID        *uuid.UUID
	PaymentOption       string
	Repeat              *Repeat // nil leaves it as it is
}

// CasualPaymentFilter narrows the casual-payments list. The search of People also looks in the name,
// the phone number and the work of somebody without a staff record.
type CasualPaymentFilter struct {
	People         people.Filter
	PayrollMonth   *time.Time
	ProjectID      *uuid.UUID
	SettlementMode string
	WageType       string
	Status         string
	Repeat         string // RepeatMonthly for the payments that come back
}

// normalize computes amount = quantity × rate, defaulting lump_sum quantity to 1.
func (in *CasualPaymentInput) amount() decimal.Decimal {
	q := in.Quantity
	if in.WageType == "lump_sum" && q.IsZero() {
		q = decimal.NewFromInt(1)
	}
	return q.Mul(in.Rate)
}

// casualQuery selects the payments a filter picks.
func (s *Service) casualQuery(tenantID uuid.UUID, f CasualPaymentFilter) *ent.CasualPaymentQuery {
	q := s.orm.CasualPayment.Query().Where(casualpayment.TenantID(tenantID), casualpayment.DeleteStatus(false))
	about := func(who people.Filter) predicate.CasualPayment {
		return casualpayment.Or(who.On(tenantID, casualpayment.FieldEmployeeID), who.On(tenantID, casualpayment.FieldEngagedByEmployeeID))
	}
	if words := f.People.Words(); len(words) > 0 {
		named := make([]predicate.CasualPayment, len(words))
		for i, w := range words {
			named[i] = casualpayment.Or(casualpayment.WorkerNameContainsFold(w), casualpayment.WorkerPhoneContains(w), casualpayment.TaskDescriptionContainsFold(w))
		}
		q = q.Where(casualpayment.Or(casualpayment.And(named...), about(people.Filter{Search: f.People.Search})))
	}
	who := f.People
	who.Search = ""
	if who.Any() {
		match := about(who)
		// Somebody without a staff record belongs to no outlet, so every outlet sees their payments.
		if who.OutletID = nil; !who.Any() {
			match = casualpayment.Or(match, casualpayment.And(casualpayment.EmployeeIDIsNil(), casualpayment.EngagedByEmployeeIDIsNil()))
		}
		q = q.Where(match)
	}
	if f.ProjectID != nil {
		q = q.Where(casualpayment.ProjectID(*f.ProjectID))
	}
	if f.Status != "" {
		q = q.Where(casualpayment.StatusEQ(casualpayment.Status(f.Status)))
	}
	if f.Repeat != "" {
		q = q.Where(metaIs(metaRepeat, f.Repeat))
	}
	if f.SettlementMode != "" {
		q = q.Where(casualpayment.SettlementModeEQ(casualpayment.SettlementMode(f.SettlementMode)))
	}
	if f.WageType != "" {
		q = q.Where(casualpayment.WageTypeEQ(casualpayment.WageType(f.WageType)))
	}
	if f.PayrollMonth != nil {
		start := *f.PayrollMonth
		end := start.AddDate(0, 1, 0)
		q = q.Where(casualpayment.PayrollMonthGTE(start), casualpayment.PayrollMonthLT(end))
	}
	return q
}

// ListCasualPayments returns a page of the tenant's casual payments, the newest first.
func (s *Service) ListCasualPayments(ctx context.Context, tenantID uuid.UUID, f CasualPaymentFilter, limit, offset int) ([]*ent.CasualPayment, int, error) {
	q := s.casualQuery(tenantID, f)
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("casual payment: count: %w", err)
	}
	rows, err := q.Order(ent.Desc(casualpayment.FieldCreatedAt), ent.Asc(casualpayment.FieldID)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("casual payment: list: %w", err)
	}
	return rows, total, nil
}

// CasualTotalIssued sums the amount of all non-deleted casual payments matching the filter
// (drives the "Total Issued" tile).
func (s *Service) CasualTotalIssued(ctx context.Context, tenantID uuid.UUID, f CasualPaymentFilter) (decimal.Decimal, error) {
	var sums []struct {
		Sum decimal.NullDecimal `json:"sum"`
	}
	if err := s.casualQuery(tenantID, f).Aggregate(ent.Sum(casualpayment.FieldAmount)).Scan(ctx, &sums); err != nil {
		return decimal.Zero, fmt.Errorf("casual payment: total: %w", err)
	}
	if len(sums) == 0 {
		return decimal.Zero, nil
	}
	return sums[0].Sum.Decimal, nil
}

// GetCasualPayment fetches one record.
func (s *Service) GetCasualPayment(ctx context.Context, tenantID, id uuid.UUID) (*ent.CasualPayment, error) {
	return s.orm.CasualPayment.Query().
		Where(casualpayment.ID(id), casualpayment.TenantID(tenantID), casualpayment.DeleteStatus(false)).Only(ctx)
}

// checkCasualRefs requires the worker, the engaging employee and the imprest advance to be the
// tenant's own. Projects and cost centres belong to other services and are references only.
func (s *Service) checkCasualRefs(ctx context.Context, tenantID uuid.UUID, in CasualPaymentInput) error {
	if err := tenantref.Employee(ctx, s.orm, tenantID, "employee", in.EmployeeID); err != nil {
		return err
	}
	if err := tenantref.Employee(ctx, s.orm, tenantID, "engaging employee", in.EngagedByEmployeeID); err != nil {
		return err
	}
	if in.ImprestAdvanceID == nil {
		return nil
	}
	return tenantref.Require(ctx, "imprest advance", s.orm.Advance.Query().
		Where(advance.TenantID(tenantID), advance.ID(*in.ImprestAdvanceID)))
}

// CreateCasualPayment creates a casual payment (status=pending), computing amount = quantity × rate.
func (s *Service) CreateCasualPayment(ctx context.Context, tenantID uuid.UUID, in CasualPaymentInput) (*ent.CasualPayment, error) {
	if in.SettlementMode == "" {
		in.SettlementMode = "direct_payout"
	}
	if err := s.checkCasual(ctx, tenantID, &in); err != nil {
		return nil, err
	}
	c := s.orm.CasualPayment.Create().SetTenantID(tenantID)
	in.fill(c.Mutation())
	repeats := in.Repeat != nil && in.Repeat.Every != ""
	if repeats {
		c.SetMetadata(in.Repeat.write(nil))
	}
	row, err := c.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("casual payment: create: %w", err)
	}
	if repeats {
		s.startRepeat(ctx, row)
	}
	return row, nil
}

// checkCasual refuses a payment to nobody or of nothing.
func (s *Service) checkCasual(ctx context.Context, tenantID uuid.UUID, in *CasualPaymentInput) error {
	in.WorkerName, in.WorkerPhone, in.WorkerIDNumber = strings.TrimSpace(in.WorkerName), strings.TrimSpace(in.WorkerPhone), strings.TrimSpace(in.WorkerIDNumber)
	switch {
	// Somebody paid for a piece of work (rubbish collection, a repair) needs no employee record.
	case in.SettlementMode == "direct_payout" && in.EmployeeID == nil && in.WorkerName == "":
		return refuse.Because("Choose the casual employee, or write the name of the person paid.")
	case in.SettlementMode == "reimburse_engager" && in.WorkerName == "":
		return refuse.Because("Write the name of the worker who was paid.")
	case !in.amount().IsPositive():
		return refuse.Because("The amount must be more than zero.")
	}
	if in.Repeat != nil {
		if err := in.Repeat.check(in); err != nil {
			return err
		}
	}
	return s.checkCasualRefs(ctx, tenantID, *in)
}

// fill writes a payment. What a form leaves blank is cleared, so a payment that moves from an
// employee to a named person no longer goes to the employee. The advance it was paid from, the cost
// centre and the day of the work are not on every form, so they only change when they are given.
func (in *CasualPaymentInput) fill(m *ent.CasualPaymentMutation) {
	m.SetSettlementMode(casualpayment.SettlementMode(in.SettlementMode))
	if in.WageType != "" {
		m.SetWageType(casualpayment.WageType(in.WageType))
	}
	m.SetQuantity(in.Quantity)
	m.SetRate(in.Rate)
	m.SetAmount(in.amount())
	m.SetWorkerName(in.WorkerName)
	m.SetWorkerPhone(in.WorkerPhone)
	m.SetWorkerIDNumber(in.WorkerIDNumber)
	m.SetTaskDescription(in.TaskDescription)
	m.SetPaymentOption(in.PaymentOption)
	setOrClear(in.EmployeeID, m.SetEmployeeID, m.ClearEmployeeID)
	setOrClear(in.EngagedByEmployeeID, m.SetEngagedByEmployeeID, m.ClearEngagedByEmployeeID)
	setOrClear(in.ProjectID, m.SetProjectID, m.ClearProjectID)
	setOrClear(in.PayrollMonth, m.SetPayrollMonth, m.ClearPayrollMonth)
	setOrClear(in.PaymentDate, m.SetPaymentDate, m.ClearPaymentDate)
	keep := func() {}
	setOrClear(in.ImprestAdvanceID, m.SetImprestAdvanceID, keep)
	setOrClear(in.CostCenterID, m.SetCostCenterID, keep)
	setOrClear(in.WorkDate, m.SetWorkDate, keep)
}

func setOrClear[T any](v *T, set func(T), clear func()) {
	if v == nil {
		clear()
		return
	}
	set(*v)
}

// UpdateCasualPayment saves an edited record and works out the amount again.
func (s *Service) UpdateCasualPayment(ctx context.Context, tenantID, id uuid.UUID, in CasualPaymentInput) (*ent.CasualPayment, error) {
	existing, err := s.GetCasualPayment(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if in.SettlementMode == "" {
		in.SettlementMode = existing.SettlementMode.String()
	}
	if err := s.checkCasual(ctx, tenantID, &in); err != nil {
		return nil, err
	}
	u := existing.Update()
	m := u.Mutation()
	repeats := in.Repeat != nil && *in.Repeat != RepeatOf(existing)
	switch {
	case !booked(existing):
		in.fill(m)
	case !in.sameCost(existing):
		return nil, errCasualBooked
	case existing.Status == casualpayment.StatusPaid:
		// The money has left. Only whether the payment comes back next month can still change.
		if !repeats || !sameDay(in.PaymentDate, existing.PaymentDate) {
			return nil, errCasualBooked
		}
	default:
		// The cost is in the books, the money has not left yet: the day of payment and a wrong phone
		// number can still be put right.
		setOrClear(in.PaymentDate, m.SetPaymentDate, m.ClearPaymentDate)
		if in.WorkerPhone != "" {
			m.SetWorkerPhone(in.WorkerPhone)
		}
		if in.PaymentOption != "" {
			m.SetPaymentOption(in.PaymentOption)
		}
	}
	if repeats {
		m.SetMetadata(in.Repeat.write(existing.Metadata))
	}
	row, err := u.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("casual payment: save: %w", err)
	}
	if repeats && in.Repeat.Every != "" {
		s.startRepeat(ctx, row)
	}
	return row, nil
}

func sameDay(a, b *time.Time) bool {
	return a == b || a != nil && b != nil && a.Format(time.DateOnly) == b.Format(time.DateOnly)
}

// sameCost reports whether an edited form leaves what treasury booked as it is: who is paid, how much,
// and what for.
func (in *CasualPaymentInput) sameCost(c *ent.CasualPayment) bool {
	same := func(given, saved *uuid.UUID) bool {
		return given == saved || given != nil && saved != nil && *given == *saved
	}
	return in.SettlementMode == c.SettlementMode.String() && in.WorkerName == c.WorkerName && in.amount().Equal(c.Amount) &&
		same(in.EmployeeID, c.EmployeeID) && same(in.EngagedByEmployeeID, c.EngagedByEmployeeID) && same(in.ProjectID, c.ProjectID) &&
		(in.CostCenterID == nil || same(in.CostCenterID, c.CostCenterID))
}

// booked reports whether treasury already has the cost of a payment.
func booked(c *ent.CasualPayment) bool {
	return c.Status == casualpayment.StatusApproved || c.Status == casualpayment.StatusPaid
}

var errCasualBooked = refuse.Because("This payment is approved and in the books, so it cannot be deleted. Until it is paid you can still change the payment date, the phone number and how it is paid.")

// DeleteCasualPayment soft-deletes a record that is not in the books yet.
func (s *Service) DeleteCasualPayment(ctx context.Context, tenantID, id uuid.UUID) error {
	existing, err := s.GetCasualPayment(ctx, tenantID, id)
	if err != nil {
		return fmt.Errorf("casual payment: %w", err)
	}
	if booked(existing) {
		return errCasualBooked
	}
	if err := existing.Update().SetDeleteStatus(true).Exec(ctx); err != nil {
		return fmt.Errorf("casual payment: delete: %w", err)
	}
	return nil
}

// ApproveCasualPayment approves a record and emits erp.casual_payment.approved so treasury posts
// the cost to the GL — DR wages (direct_payout) or DR casual-labour (reimburse_engager), CR the
// matching credit — attributed to the project/cost-center. Idempotent.
func (s *Service) ApproveCasualPayment(ctx context.Context, tenantID, id, approverID uuid.UUID) (*ent.CasualPayment, error) {
	existing, err := s.GetCasualPayment(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if booked(existing) {
		return existing, nil // idempotent
	}
	updated, err := existing.Update().
		SetStatus(casualpayment.StatusApproved).
		SetNillableApproverID(&approverID).
		SetApprovedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("casual payment: approve: %w", err)
	}
	s.tellApproved(ctx, tenantID, payrollsettings.PaperCasual, updated.ID)
	if s.publisher != nil {
		// worker_name: informal worker name (reimburse mode) or the casual employee's name
		// (direct_payout) — treasury labels the GL line with it.
		workerName := updated.WorkerName
		if workerName == "" && updated.EmployeeID != nil {
			if name, _ := s.EmployeeLabel(ctx, tenantID, *updated.EmployeeID); name != "" {
				workerName = name
			}
		}
		projectID := ""
		if updated.ProjectID != nil {
			projectID = updated.ProjectID.String()
		}
		// Inner payload MUST match treasury casualLaborPayload (record_id, tenant_id, worker_name,
		// amount, currency, project_id, cost_center_id). Treasury posts every approved casual
		// payment the same way, DR 6300 Casual Labour and CR 2600 Employee Reimbursements Payable,
		// whatever the settlement mode, and the payable is then settled through accounts payable.
		// settlement_mode, wage_type and employee_id travel with the event so treasury can book a
		// direct payout differently once its subscriber reads them; today it does not.
		payload := map[string]any{
			"record_id":       updated.ID.String(),
			"tenant_id":       tenantID.String(),
			"worker_name":     workerName,
			"amount":          updated.Amount.StringFixed(2),
			"currency":        "KES",
			"project_id":      projectID,
			"settlement_mode": updated.SettlementMode.String(),
			"wage_type":       updated.WageType.String(),
		}
		if updated.EmployeeID != nil {
			payload["employee_id"] = updated.EmployeeID.String()
		}
		if updated.EngagedByEmployeeID != nil {
			payload["engaged_by_employee_id"] = updated.EngagedByEmployeeID.String()
		}
		if updated.CostCenterID != nil {
			payload["cost_center_id"] = updated.CostCenterID.String()
		}
		if err := s.publisher.Publish(ctx, tenantID, updated.ID, "casual_payment.approved", payload); err != nil {
			return updated, fmt.Errorf("casual payment: publish approved: %w", err)
		}
	}
	return updated, nil
}
