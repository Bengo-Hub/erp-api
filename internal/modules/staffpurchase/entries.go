package staffpurchase

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/recoveries"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

const (
	maxDescription  = 120
	maxInstallments = 60
)

// Entry is a purchase HR writes down, or the terms HR sets for one made at the till.
type Entry struct {
	EmployeeID   uuid.UUID
	Description  string
	Amount       decimal.Decimal
	PurchasedOn  time.Time
	RecoverFrom  *time.Time // payroll month that takes it first; nil = the month of the purchase
	Installments int        // months to take it over, at least 1
}

func (e *Entry) check() error {
	e.Description = strings.TrimSpace(e.Description)
	e.Amount = e.Amount.Round(2)
	switch {
	case e.EmployeeID == uuid.Nil:
		return refuse.Because("Choose the employee.")
	case e.Description == "":
		return refuse.Because("Write what was bought. It is shown on the payslip.")
	case utf8.RuneCountInString(e.Description) > maxDescription:
		return refuse.Because("Keep the description under %d characters.", maxDescription)
	case !e.Amount.IsPositive():
		return refuse.Because("Enter the amount.")
	case e.PurchasedOn.IsZero():
		return refuse.Because("Enter the date of the purchase.")
	case e.Installments > maxInstallments:
		return refuse.Because("A purchase is taken back over at most %d months.", maxInstallments)
	}
	if e.Installments < 1 {
		e.Installments = 1
	}
	e.PurchasedOn = day(e.PurchasedOn)
	if e.RecoverFrom != nil {
		m := firstOfMonth(*e.RecoverFrom)
		e.RecoverFrom = &m
		if m.Before(firstOfMonth(e.PurchasedOn)) {
			return refuse.Because("The payroll month cannot be before the purchase.")
		}
	}
	return nil
}

// installment is the part taken each month; the last month takes what is left.
func (e *Entry) installment() decimal.Decimal {
	return e.Amount.Div(decimal.NewFromInt(int64(e.Installments))).RoundUp(2)
}

func day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func firstOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Month is the first payroll month that takes a purchase.
func Month(p *ent.StaffPurchaseDeduction) time.Time {
	switch {
	case p.RecoverFrom != nil:
		return firstOfMonth(*p.RecoverFrom)
	case p.PurchasedOn != nil:
		return firstOfMonth(*p.PurchasedOn)
	}
	return firstOfMonth(p.CreatedAt)
}

// Label names a purchase on the payslip.
func Label(p *ent.StaffPurchaseDeduction) string {
	if p.Description == "" {
		return "Staff purchase"
	}
	return "Staff purchase: " + p.Description
}

// Record writes down a purchase that was not made through the till.
func (s *Service) Record(ctx context.Context, tenantID uuid.UUID, e Entry) (View, error) {
	if err := e.check(); err != nil {
		return View{}, err
	}
	if err := s.onStaff(ctx, tenantID, e.EmployeeID); err != nil {
		return View{}, err
	}
	id := uuid.New()
	row, err := s.orm.StaffPurchaseDeduction.Create().SetID(id).SetTenantID(tenantID).SetEmployeeID(e.EmployeeID).
		SetOrigin(staffpurchasededuction.OriginManual).SetSourceKey("manual:" + id.String()).
		SetDescription(e.Description).SetPurchasedOn(e.PurchasedOn).SetNillableRecoverFrom(e.RecoverFrom).
		SetPrincipal(e.Amount).SetInstallmentAmount(e.installment()).SetInstallmentsTotal(e.Installments).Save(ctx)
	if err != nil {
		return View{}, fmt.Errorf("staffpurchase: record: %w", err)
	}
	return s.view(ctx, row)
}

func (s *Service) onStaff(ctx context.Context, tenantID, employeeID uuid.UUID) error {
	ok, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(employeeID), employee.Deleted(false)).Exist(ctx)
	if err != nil {
		return fmt.Errorf("staffpurchase: employee: %w", err)
	}
	if !ok {
		return refuse.Because("This person is not on the staff list.")
	}
	return nil
}

// Change corrects a purchase until payroll has taken a part of it. One made at the till keeps its
// buyer, amount, date and description, which belong to the till.
func (s *Service) Change(ctx context.Context, tenantID, id uuid.UUID, e Entry) (View, error) {
	row, use, err := s.load(ctx, tenantID, id)
	if err != nil {
		return View{}, err
	}
	if use.Recovered || row.Status != staffpurchasededuction.StatusActive {
		return View{}, refuse.Because("Payroll has already taken this purchase off the pay, so it stays as it is.")
	}
	u := row.Update()
	if row.Origin == staffpurchasededuction.OriginManual {
		if err := e.check(); err != nil {
			return View{}, err
		}
		if e.EmployeeID != row.EmployeeID {
			if use.OnDraft {
				return View{}, refuse.Because("This purchase is on a payslip that is not paid yet. Remove that payslip first, then give the purchase to the right person.")
			}
			if err := s.onStaff(ctx, tenantID, e.EmployeeID); err != nil {
				return View{}, err
			}
		}
		u.SetEmployeeID(e.EmployeeID).SetDescription(e.Description).SetPurchasedOn(e.PurchasedOn).SetPrincipal(e.Amount)
	} else {
		e.EmployeeID, e.Description, e.Amount, e.PurchasedOn = row.EmployeeID, Label(row), row.Principal, row.CreatedAt
		if row.PurchasedOn != nil {
			e.PurchasedOn = *row.PurchasedOn
		}
		if err := e.check(); err != nil {
			return View{}, err
		}
	}
	u.SetInstallmentAmount(e.installment()).SetInstallmentsTotal(e.Installments)
	if e.RecoverFrom != nil {
		u.SetRecoverFrom(*e.RecoverFrom)
	} else {
		u.ClearRecoverFrom()
	}
	if row, err = u.Save(ctx); err != nil {
		return View{}, fmt.Errorf("staffpurchase: change: %w", err)
	}
	return s.view(ctx, row)
}

// Remove takes back a purchase HR wrote down by mistake.
func (s *Service) Remove(ctx context.Context, tenantID, id uuid.UUID) error {
	row, use, err := s.load(ctx, tenantID, id)
	if err != nil {
		return err
	}
	switch {
	case row.Origin != staffpurchasededuction.OriginManual:
		return refuse.Because("This purchase was made at the till. Return it there and it is taken off here.")
	case use.Recovered:
		return refuse.Because("Payroll has already taken this purchase off the pay, so it cannot be removed.")
	case use.OnDraft:
		return refuse.Because("This purchase is on a payslip that is not paid yet. Remove that payslip first.")
	}
	if err := s.orm.StaffPurchaseDeduction.DeleteOne(row).Exec(ctx); err != nil {
		return fmt.Errorf("staffpurchase: remove: %w", err)
	}
	return nil
}

func (s *Service) load(ctx context.Context, tenantID, id uuid.UUID) (*ent.StaffPurchaseDeduction, recoveries.Use, error) {
	row, err := s.orm.StaffPurchaseDeduction.Query().
		Where(staffpurchasededuction.TenantID(tenantID), staffpurchasededuction.ID(id)).Only(ctx)
	if err != nil {
		return nil, recoveries.Use{}, fmt.Errorf("staffpurchase: load: %w", err)
	}
	uses, err := recoveries.Uses(ctx, s.orm, tenantID, recoveryline.RecoverableTypeStaffPurchase, id)
	return row, uses[id], err
}

// View is a purchase as the list shows it.
type View struct {
	ID             uuid.UUID       `json:"id"`
	EmployeeID     uuid.UUID       `json:"employee_id"`
	EmployeeName   string          `json:"employee_name"`
	EmployeeNumber string          `json:"employee_number"`
	Origin         string          `json:"origin"` // layaway | credit_sale | manual
	Reference      string          `json:"pos_reference"`
	Description    string          `json:"description"`
	PurchasedOn    string          `json:"purchased_on"`
	Month          string          `json:"recover_from"` // first payroll month, YYYY-MM
	Amount         decimal.Decimal `json:"amount"`
	Installment    decimal.Decimal `json:"installment_amount"`
	Installments   int             `json:"installments"`
	Recovered      decimal.Decimal `json:"recovered"`
	Outstanding    decimal.Decimal `json:"outstanding"`
	Status         string          `json:"status"`     // active | settled | cancelled
	Locked         bool            `json:"locked"`     // payroll has taken a part
	OnPayslip      bool            `json:"on_payslip"` // on a payslip that is not paid yet
}

// Filter narrows the list. Who picks the employees; the dates are the days of the purchase.
type Filter struct {
	Who      func(*entsql.Selector)
	Status   string
	From, To *time.Time
}

// List returns a page of purchases, the newest first.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, f Filter, limit, offset int) ([]View, int, error) {
	q := s.orm.StaffPurchaseDeduction.Query().Where(staffpurchasededuction.TenantID(tenantID))
	if f.Who != nil {
		q = q.Where(f.Who)
	}
	if f.Status != "" {
		q = q.Where(staffpurchasededuction.StatusEQ(staffpurchasededuction.Status(f.Status)))
	}
	if f.From != nil {
		q = q.Where(staffpurchasededuction.PurchasedOnGTE(*f.From))
	}
	if f.To != nil {
		q = q.Where(staffpurchasededuction.PurchasedOnLT(f.To.AddDate(0, 0, 1)))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("staffpurchase: count: %w", err)
	}
	rows, err := q.Order(staffpurchasededuction.ByPurchasedOn(entsql.OrderDesc(), entsql.OrderNullsLast()),
		staffpurchasededuction.ByCreatedAt(entsql.OrderDesc()), staffpurchasededuction.ByID()).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("staffpurchase: list: %w", err)
	}
	out, err := s.views(ctx, tenantID, rows...)
	return out, total, err
}

func (s *Service) view(ctx context.Context, row *ent.StaffPurchaseDeduction) (View, error) {
	out, err := s.views(ctx, row.TenantID, row)
	if err != nil {
		return View{}, err
	}
	return out[0], nil
}

func (s *Service) views(ctx context.Context, tenantID uuid.UUID, rows ...*ent.StaffPurchaseDeduction) ([]View, error) {
	ids, who := make([]uuid.UUID, 0, len(rows)), make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids, who = append(ids, r.ID), append(who, r.EmployeeID)
	}
	uses, err := recoveries.Uses(ctx, s.orm, tenantID, recoveryline.RecoverableTypeStaffPurchase, ids...)
	if err != nil {
		return nil, err
	}
	names, err := s.employees.People(ctx, tenantID, who...)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		bought := r.CreatedAt
		if r.PurchasedOn != nil {
			bought = *r.PurchasedOn
		}
		p, use := names[r.EmployeeID], uses[r.ID]
		out = append(out, View{ID: r.ID, EmployeeID: r.EmployeeID, EmployeeName: p.Name, EmployeeNumber: p.EmployeeNumber,
			Origin: string(r.Origin), Reference: r.PosReference, Description: r.Description,
			PurchasedOn: bought.Format("2006-01-02"), Month: Month(r).Format("2006-01"),
			Amount: r.Principal, Installment: r.InstallmentAmount, Installments: max(r.InstallmentsTotal, 1),
			Recovered: r.AmountRecovered, Outstanding: r.Principal.Sub(r.AmountRecovered), Status: string(r.Status),
			Locked: use.Recovered, OnPayslip: use.OnDraft})
	}
	return out, nil
}
