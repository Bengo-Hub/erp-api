package payroll

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/advance"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/expenseclaim"
	"github.com/Bengo-Hub/erp-api/internal/ent/lossanddamage"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/modules/recoveries"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/tenantref"
)

// This file adds the read/CRUD surface the erp-ui payroll screens need on top of
// the run/disburse engine: payslip listing/detail, plus advances, loss-damages and
// expense claims management. All queries are tenant-isolated.

// ---- Payslips ----

// PayslipFilter narrows a payslip list; the zero value is every payslip of the tenant.
type PayslipFilter struct {
	Period *time.Time
	People people.Filter
	Status string // approval status: draft, submitted, approved and so on
	// Released leaves out what the employee may not see yet.
	Released bool
}

// Released matches the payslips their own employee may see: approved or paid, never a draft that
// payroll still works on.
func Released() predicate.Payslip {
	return payslip.Or(payslip.ApprovalStatus("approved"), payslip.Published(true))
}

// IsReleased is Released for one loaded payslip.
func IsReleased(p *ent.Payslip) bool { return p.Published || p.ApprovalStatus == "approved" }

// payslips is the query a filter stands for, newest period first.
func (s *Service) payslips(tenantID uuid.UUID, f PayslipFilter) *ent.PayslipQuery {
	q := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.DeleteStatus(false),
		f.People.On(tenantID, payslip.FieldEmployeeID))
	if f.Period != nil {
		q = q.Where(payslip.PaymentPeriod(*f.Period))
	}
	if f.Status != "" {
		q = q.Where(payslip.ApprovalStatus(f.Status))
	}
	if f.Released {
		q = q.Where(Released())
	}
	return q.Order(ent.Desc(payslip.FieldPaymentPeriod), ent.Desc(payslip.FieldCreatedAt))
}

// PayslipsOfMonth returns every released payslip of one month, however many there are.
func (s *Service) PayslipsOfMonth(ctx context.Context, tenantID uuid.UUID, period time.Time) ([]*ent.Payslip, error) {
	rows, err := s.payslips(tenantID, PayslipFilter{Period: &period, Released: true}).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("payroll: payslips of the month: %w", err)
	}
	return rows, nil
}

// ListPayslips returns one page of tenant-scoped payslips, newest period first.
func (s *Service) ListPayslips(ctx context.Context, tenantID uuid.UUID, f PayslipFilter, limit, offset int) ([]*ent.Payslip, int, error) {
	q := s.payslips(tenantID, f)
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: count payslips: %w", err)
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: list payslips: %w", err)
	}
	return rows, total, nil
}

func (s *Service) GetPayslip(ctx context.Context, tenantID, id uuid.UUID) (*ent.Payslip, error) {
	return s.orm.Payslip.Query().
		Where(payslip.ID(id), payslip.TenantID(tenantID), payslip.DeleteStatus(false)).
		Only(ctx)
}

// SoftDeletePayslip marks a payslip deleted. What it carried is due again on the next run. A payslip
// posted for payment or paid stays: the books and the bank know it.
func (s *Service) SoftDeletePayslip(ctx context.Context, tenantID, id uuid.UUID) error {
	err := withTx(ctx, s.orm, func(tx *ent.Tx) error {
		row, err := tx.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.ID(id), payslip.DeleteStatus(false)).ForUpdate().Only(ctx)
		if err != nil {
			return err
		}
		if row.Published || (row.BatchRef != nil && row.ApprovalStatus == "approved") {
			return refuse.Because("this payslip is already posted for payment, so it has to stay; correct it with a payroll reversal")
		}
		if err := row.Update().SetDeleteStatus(true).Exec(ctx); err != nil {
			return err
		}
		return freePickedUp(ctx, tx, tenantID, []uuid.UUID{id})
	})
	if err != nil {
		return fmt.Errorf("payroll: delete payslip: %w", err)
	}
	return nil
}

// EmployeeLabel resolves "First Last" + employee_number (best-effort).
func (s *Service) EmployeeLabel(ctx context.Context, tenantID, employeeID uuid.UUID) (name, number string) {
	l := s.EmployeeLabels(ctx, tenantID, []uuid.UUID{employeeID})[employeeID]
	return l.Name, l.Number
}

// PersonLabel is how a list names a person: "First Last" and the staff number.
type PersonLabel struct{ Name, Number string }

// EmployeeLabels resolves the people of one page of a list in one query (best-effort: a person who
// cannot be read has an empty label).
func (s *Service) EmployeeLabels(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) map[uuid.UUID]PersonLabel {
	out := make(map[uuid.UUID]PersonLabel, len(ids))
	if len(ids) == 0 {
		return out
	}
	rows, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(ids...)).
		Select(employee.FieldID, employee.FieldFirstName, employee.FieldLastName, employee.FieldEmployeeNumber).All(ctx)
	if err != nil {
		if s.log != nil {
			s.log.Warn("employee names not loaded", zap.Error(err))
		}
		return out
	}
	for _, e := range rows {
		l := PersonLabel{Name: strings.TrimSpace(e.FirstName + " " + e.LastName)}
		if e.EmployeeNumber != nil {
			l.Number = *e.EmployeeNumber
		}
		out[e.ID] = l
	}
	return out
}

// ---- Advances ----

// RecoverableInput is the create payload shared by advances and loss-damages.
type RecoverableInput struct {
	EmployeeID  uuid.UUID
	Amount      decimal.Decimal
	Description *string // nil keeps it on update, "" clears it
	IssueDate   *time.Time
	IsActive    *bool // nil: active on create, unchanged on update
	// NoOfInstallments drives the RepayOption installment plan (installment_amount = amount/n).
	// 0 or 1 means a single lump-sum recovery (no plan created).
	NoOfInstallments int
	// ApprovedBy, on create, is the person who records it and may approve it: it is approved at once.
	// Nil leaves it waiting for an approval.
	ApprovedBy *uuid.UUID
	// EditorEmployeeID, on update, is the employee record of whoever saves (Nil when they have none). A
	// change to a record about themselves waits for somebody else's approval again.
	EditorEmployeeID uuid.UUID
	// RepayOptionID is the existing plan id on update (so editing the installment count reuses
	// the row instead of orphaning it). Nil on create.
	RepayOptionID *uuid.UUID
}

// GetEmployee returns a tenant-scoped employee (identity fields for payslip docs / the
// self-or-manager download check). Returns an ent NotFound error when absent.
func (s *Service) GetEmployee(ctx context.Context, tenantID, employeeID uuid.UUID) (*ent.Employee, error) {
	return s.orm.Employee.Query().
		Where(employee.ID(employeeID), employee.TenantID(tenantID)).Only(ctx)
}

func (s *Service) employeeBelongs(ctx context.Context, tenantID, employeeID uuid.UUID) error {
	if employeeID == uuid.Nil {
		return refuse.Because("Choose the employee.")
	}
	return tenantref.Employee(ctx, s.orm, tenantID, "employee", &employeeID)
}

// checkNew requires what an advance or a loss cannot do without.
func (s *Service) checkNew(ctx context.Context, tenantID uuid.UUID, in RecoverableInput) error {
	if !in.Amount.IsPositive() {
		return refuse.Because("Enter an amount above zero.")
	}
	return s.employeeBelongs(ctx, tenantID, in.EmployeeID)
}

// checkAmount refuses a changed amount that is not above zero or below what payroll recovered already.
func checkAmount(amount, repaid decimal.Decimal) error {
	if !amount.IsPositive() {
		return refuse.Because("Enter an amount above zero.")
	}
	if amount.LessThan(repaid) {
		return refuse.Because("Payroll has already recovered %s of this record, so the amount cannot be lower.", repaid.StringFixed(2))
	}
	return nil
}

// removable refuses to delete an advance or a loss payroll works with, so its history and the payslip stay
// whole. Declining it stops the recovery.
func (s *Service) removable(ctx context.Context, tenantID uuid.UUID, kind recoveryline.RecoverableType, id uuid.UUID) error {
	uses, err := recoveries.Uses(ctx, s.orm, tenantID, kind, id)
	if err != nil {
		return err
	}
	switch use := uses[id]; {
	case use.Recovered:
		return refuse.Because("Payroll has already recovered from this record, so it cannot be deleted. Decline it instead and nothing more is taken.")
	case use.OnDraft:
		return refuse.Because("This record is on a payslip that is not paid yet. Decline it and run that payroll again, then it can be deleted.")
	}
	return nil
}

// Decider is who decides on an advance or a loss: their login, and their employee record (Nil when
// they have none).
type Decider struct{ UserID, EmployeeID uuid.UUID }

// decide refuses a decision about oneself: another person approves or turns down what is yours.
func (d Decider) decide(employeeID uuid.UUID) error {
	if d.EmployeeID != uuid.Nil && d.EmployeeID == employeeID {
		return refuse.Because("This record is about you, so somebody else with the payroll permission has to approve or decline it.")
	}
	return nil
}

// recordedBetween keeps the records dated in the period: the date the lists show, which is dateField, or
// the day of recording where none was given.
func recordedBetween(dateField string, from, to *time.Time) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		day := "COALESCE(" + s.C(dateField) + ", " + s.C(advance.FieldCreatedAt) + ")"
		if from != nil {
			s.Where(entsql.P(func(b *entsql.Builder) { b.WriteString(day + " >= ").Arg(*from) }))
		}
		if to != nil {
			s.Where(entsql.P(func(b *entsql.Builder) { b.WriteString(day + " < ").Arg(to.AddDate(0, 0, 1)) }))
		}
	}
}

// ListFilter narrows the lists of advances, losses and damages, and expense claims. The status and the
// dates are those the lists show.
type ListFilter struct {
	People   people.Filter
	Status   string
	From, To *time.Time
}

func (s *Service) ListAdvances(ctx context.Context, tenantID uuid.UUID, f ListFilter, limit, offset int) ([]*ent.Advance, int, error) {
	q := s.orm.Advance.Query().Where(advance.TenantID(tenantID), f.People.On(tenantID, advance.FieldEmployeeID), recordedBetween(advance.FieldIssueDate, f.From, f.To))
	switch f.Status {
	case "scheduled":
		q = q.Where(advance.Approved(true), advance.IsActive(true))
	case "recovered":
		q = q.Where(advance.Approved(true), advance.IsActive(false))
	case "approved":
		q = q.Where(advance.Approved(true))
	case "pending":
		q = q.Where(advance.Approved(false), advance.IsActive(true))
	case "disapproved":
		q = q.Where(advance.Approved(false), advance.IsActive(false))
	case "nulled":
		q = q.Where(advance.IsActive(false))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: count advances: %w", err)
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.Order(ent.Desc(advance.FieldCreatedAt)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: list advances: %w", err)
	}
	return rows, total, nil
}

func (s *Service) CreateAdvance(ctx context.Context, tenantID uuid.UUID, in RecoverableInput) (*ent.Advance, error) {
	if err := s.checkNew(ctx, tenantID, in); err != nil {
		return nil, err
	}
	repayID, err := s.ensureRepayOption(ctx, tenantID, nil, in.Amount, in.NoOfInstallments)
	if err != nil {
		return nil, err
	}
	b := s.orm.Advance.Create().
		SetTenantID(tenantID).
		SetEmployeeID(in.EmployeeID).
		SetAmountIssued(in.Amount).
		SetIsActive(in.IsActive == nil || *in.IsActive).
		SetApproved(in.ApprovedBy != nil).
		SetNillableApproverID(in.ApprovedBy).
		SetNillableRepayOptionID(repayID)
	if in.IssueDate != nil {
		b = b.SetIssueDate(*in.IssueDate)
	}
	if in.Description != nil {
		b = b.SetMetadata(withText(nil, "reason", *in.Description))
	}
	return b.Save(ctx)
}

func (s *Service) UpdateAdvance(ctx context.Context, tenantID, id uuid.UUID, in RecoverableInput) (*ent.Advance, error) {
	existing, err := s.orm.Advance.Query().Where(advance.ID(id), advance.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	amount := in.Amount
	if amount.IsZero() {
		amount = existing.AmountIssued
	}
	if err := checkAmount(amount, existing.AmountRepaid); err != nil {
		return nil, err
	}
	repayID, err := s.ensureRepayOption(ctx, tenantID, existing.RepayOptionID, amount, in.NoOfInstallments)
	if err != nil {
		return nil, err
	}
	u := existing.Update().SetNillableIsActive(in.IsActive).SetNillableRepayOptionID(repayID)
	if !in.Amount.IsZero() {
		u = u.SetAmountIssued(in.Amount)
	}
	if in.IssueDate != nil {
		u = u.SetIssueDate(*in.IssueDate)
	}
	if in.Description != nil {
		u = u.SetMetadata(withText(existing.Metadata, "reason", *in.Description))
	}
	if in.EditorEmployeeID == existing.EmployeeID {
		u = u.SetApproved(false).ClearApproverID()
	}
	return u.Save(ctx)
}

// SetAdvanceApproval flips the approved + is_active flags driving the status tabs:
//
//	approve    -> approved=true,  is_active=true  (Scheduled for recovery)
//	disapprove -> approved=false, is_active=false (Disapproved)
//	null       -> approved=false, is_active=false (Nulled / withdrawn)
func (s *Service) SetAdvanceApproval(ctx context.Context, tenantID, id uuid.UUID, by Decider, approve bool) (*ent.Advance, error) {
	existing, err := s.orm.Advance.Query().Where(advance.ID(id), advance.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	if err := by.decide(existing.EmployeeID); err != nil {
		return nil, err
	}
	u := existing.Update().SetApproved(approve).SetIsActive(approve)
	if approve {
		u = u.SetApproverID(by.UserID)
	}
	return u.Save(ctx)
}

func (s *Service) DeleteAdvance(ctx context.Context, tenantID, id uuid.UUID) error {
	row, err := s.orm.Advance.Query().Where(advance.ID(id), advance.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return err
	}
	if err := s.removable(ctx, tenantID, recoveryline.RecoverableTypeAdvance, id); err != nil {
		return err
	}
	return s.orm.Advance.DeleteOne(row).Exec(ctx)
}

// ---- Loss & damages ----

func (s *Service) ListLossDamages(ctx context.Context, tenantID uuid.UUID, f ListFilter, limit, offset int) ([]*ent.LossAndDamage, int, error) {
	q := s.orm.LossAndDamage.Query().Where(lossanddamage.TenantID(tenantID), f.People.On(tenantID, lossanddamage.FieldEmployeeID), recordedBetween(lossanddamage.FieldIssueDate, f.From, f.To))
	switch f.Status {
	case "scheduled":
		q = q.Where(lossanddamage.Approved(true), lossanddamage.IsActive(true))
	case "recovered":
		q = q.Where(lossanddamage.Approved(true), lossanddamage.IsActive(false))
	case "approved":
		q = q.Where(lossanddamage.Approved(true))
	case "pending":
		q = q.Where(lossanddamage.Approved(false), lossanddamage.IsActive(true))
	case "disapproved":
		q = q.Where(lossanddamage.Approved(false), lossanddamage.IsActive(false))
	case "nulled":
		q = q.Where(lossanddamage.IsActive(false))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: count loss-damages: %w", err)
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.Order(ent.Desc(lossanddamage.FieldCreatedAt)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: list loss-damages: %w", err)
	}
	return rows, total, nil
}

func (s *Service) CreateLossDamage(ctx context.Context, tenantID uuid.UUID, in RecoverableInput) (*ent.LossAndDamage, error) {
	if err := s.checkNew(ctx, tenantID, in); err != nil {
		return nil, err
	}
	repayID, err := s.ensureRepayOption(ctx, tenantID, nil, in.Amount, in.NoOfInstallments)
	if err != nil {
		return nil, err
	}
	b := s.orm.LossAndDamage.Create().
		SetTenantID(tenantID).
		SetEmployeeID(in.EmployeeID).
		SetDamageAmount(in.Amount).
		SetIsActive(in.IsActive == nil || *in.IsActive).
		SetApproved(in.ApprovedBy != nil).
		SetNillableApproverID(in.ApprovedBy).
		SetNillableRepayOptionID(repayID)
	if in.Description != nil {
		b = b.SetDescription(strings.TrimSpace(*in.Description))
	}
	if in.IssueDate != nil {
		b = b.SetIssueDate(*in.IssueDate)
	}
	return b.Save(ctx)
}

func (s *Service) UpdateLossDamage(ctx context.Context, tenantID, id uuid.UUID, in RecoverableInput) (*ent.LossAndDamage, error) {
	existing, err := s.orm.LossAndDamage.Query().Where(lossanddamage.ID(id), lossanddamage.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	amount := in.Amount
	if amount.IsZero() {
		amount = existing.DamageAmount
	}
	if err := checkAmount(amount, existing.AmountRepaid); err != nil {
		return nil, err
	}
	repayID, err := s.ensureRepayOption(ctx, tenantID, existing.RepayOptionID, amount, in.NoOfInstallments)
	if err != nil {
		return nil, err
	}
	u := existing.Update().SetNillableIsActive(in.IsActive).SetNillableRepayOptionID(repayID)
	if !in.Amount.IsZero() {
		u = u.SetDamageAmount(in.Amount)
	}
	if in.Description != nil {
		u = u.SetDescription(strings.TrimSpace(*in.Description))
	}
	if in.IssueDate != nil {
		u = u.SetIssueDate(*in.IssueDate)
	}
	if in.EditorEmployeeID == existing.EmployeeID {
		u = u.SetApproved(false).ClearApproverID()
	}
	return u.Save(ctx)
}

// SetLossDamageApproval mirrors SetAdvanceApproval for the loss/damage status tabs.
func (s *Service) SetLossDamageApproval(ctx context.Context, tenantID, id uuid.UUID, by Decider, approve bool) (*ent.LossAndDamage, error) {
	existing, err := s.orm.LossAndDamage.Query().Where(lossanddamage.ID(id), lossanddamage.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	if err := by.decide(existing.EmployeeID); err != nil {
		return nil, err
	}
	u := existing.Update().SetApproved(approve).SetIsActive(approve)
	if approve {
		u = u.SetApproverID(by.UserID)
	}
	return u.Save(ctx)
}

func (s *Service) DeleteLossDamage(ctx context.Context, tenantID, id uuid.UUID) error {
	row, err := s.orm.LossAndDamage.Query().Where(lossanddamage.ID(id), lossanddamage.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return err
	}
	if err := s.removable(ctx, tenantID, recoveryline.RecoverableTypeLossDamage, id); err != nil {
		return err
	}
	return s.orm.LossAndDamage.DeleteOne(row).Exec(ctx)
}

// ---- Expense claims ----

// ClaimInput is the create/update payload for an expense claim.
type ClaimInput struct {
	EmployeeID      uuid.UUID
	Amount          decimal.Decimal
	Category        string
	ApplicationDate *time.Time
	// Analytic + tax linkage (additive). ClaimType drives tax treatment; Taxable marks the
	// (portion treated as) taxable income. ProjectID/CostCenterID tag the cost for treasury; nil keeps
	// them on update, uuid.Nil takes them off.
	ProjectID    *uuid.UUID
	CostCenterID *uuid.UUID
	ClaimType    string
	Taxable      *bool
	// Description, Days and DailyRate are kept in the claim's metadata; nil keeps them, "" or zero
	// clears them. Days say how much of a per diem is free of tax (perDiemTaxable).
	Description     *string
	Days, DailyRate *decimal.Decimal
}

// tag writes the project and the cost centre the claim is for.
func (in ClaimInput) tag(m *ent.ExpenseClaimMutation) {
	switch {
	case in.ProjectID == nil:
	case *in.ProjectID == uuid.Nil:
		m.ClearProjectID()
	default:
		m.SetProjectID(*in.ProjectID)
	}
	switch {
	case in.CostCenterID == nil:
	case *in.CostCenterID == uuid.Nil:
		m.ClearCostCenterID()
	default:
		m.SetCostCenterID(*in.CostCenterID)
	}
}

// metadata returns the claim's metadata with the changes applied, and whether there are any.
func (in ClaimInput) metadata(existing map[string]any) (map[string]any, bool) {
	out := existing
	if in.Description != nil {
		out = withText(out, "description", *in.Description)
	}
	if in.DailyRate != nil {
		rate := ""
		if in.DailyRate.IsPositive() {
			rate = in.DailyRate.StringFixed(2)
		}
		out = withText(out, "daily_rate", rate)
	}
	if in.Days != nil {
		out = withText(out, "days", "")
		if in.Days.IsPositive() {
			out["days"] = in.Days.InexactFloat64() // a number, as claims from other services have it
		}
	}
	return out, in.Description != nil || in.DailyRate != nil || in.Days != nil
}

// withText returns a copy of metadata with one text set, or removed when it is empty.
func withText(meta map[string]any, key, text string) map[string]any {
	out := maps.Clone(meta)
	if out == nil {
		out = map[string]any{}
	}
	if text = strings.TrimSpace(text); text == "" {
		delete(out, key)
	} else {
		out[key] = text
	}
	return out
}

func (s *Service) ListClaims(ctx context.Context, tenantID uuid.UUID, f ListFilter, limit, offset int) ([]*ent.ExpenseClaim, int, error) {
	q := s.orm.ExpenseClaim.Query().Where(expenseclaim.TenantID(tenantID), expenseclaim.DeleteStatus(false),
		f.People.On(tenantID, expenseclaim.FieldEmployeeID), recordedBetween(expenseclaim.FieldApplicationDate, f.From, f.To))
	switch f.Status {
	case "pending":
		q = q.Where(expenseclaim.Approved(false), expenseclaim.IsPaid(false))
	case "approved":
		q = q.Where(expenseclaim.Approved(true), expenseclaim.IsPaid(false))
	case "paid":
		q = q.Where(expenseclaim.IsPaid(true))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: count claims: %w", err)
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.Order(ent.Desc(expenseclaim.FieldCreatedAt)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("payroll: list claims: %w", err)
	}
	return rows, total, nil
}

func (s *Service) GetClaim(ctx context.Context, tenantID, id uuid.UUID) (*ent.ExpenseClaim, error) {
	return s.orm.ExpenseClaim.Query().
		Where(expenseclaim.ID(id), expenseclaim.TenantID(tenantID), expenseclaim.DeleteStatus(false)).
		Only(ctx)
}

func (s *Service) CreateClaim(ctx context.Context, tenantID uuid.UUID, in ClaimInput) (*ent.ExpenseClaim, error) {
	if err := s.employeeBelongs(ctx, tenantID, in.EmployeeID); err != nil {
		return nil, err
	}
	b := s.orm.ExpenseClaim.Create().
		SetTenantID(tenantID).
		SetEmployeeID(in.EmployeeID).
		SetAmount(in.Amount)
	in.tag(b.Mutation())
	if in.Category != "" {
		b = b.SetCategory(in.Category)
	}
	if in.ClaimType != "" {
		b = b.SetClaimType(in.ClaimType)
	}
	if in.Taxable != nil {
		b = b.SetTaxable(*in.Taxable)
	}
	if in.ApplicationDate != nil {
		b = b.SetApplicationDate(*in.ApplicationDate)
	}
	if meta, given := in.metadata(nil); given {
		b = b.SetMetadata(meta)
	}
	c, err := b.Save(ctx)
	if err != nil {
		return nil, err
	}
	s.publishClaimBestEffort(ctx, tenantID, c.ID, "expense_claim.created", claimPayload(c))
	return c, nil
}

func (s *Service) UpdateClaim(ctx context.Context, tenantID, id uuid.UUID, in ClaimInput) (*ent.ExpenseClaim, error) {
	existing, err := s.openClaim(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	u := existing.Update()
	if !in.Amount.IsZero() {
		u = u.SetAmount(in.Amount)
	}
	if in.Category != "" {
		u = u.SetCategory(in.Category)
	}
	if in.ClaimType != "" {
		u = u.SetClaimType(in.ClaimType)
	}
	if in.Taxable != nil {
		u = u.SetTaxable(*in.Taxable)
	}
	in.tag(u.Mutation())
	if in.ApplicationDate != nil {
		u = u.SetApplicationDate(*in.ApplicationDate)
	}
	if meta, given := in.metadata(existing.Metadata); given {
		u = u.SetMetadata(meta)
	}
	c, err := u.Save(ctx)
	if err != nil {
		return nil, err
	}
	s.publishClaimBestEffort(ctx, tenantID, c.ID, "expense_claim.updated", claimPayload(c))
	return c, nil
}

// ApproveClaim approves an expense claim and emits erp.expense_claim.approved so treasury posts
// the reimbursement to the GL. The NON-taxable amount is paid via treasury AP (employee payable),
// NOT through payroll gross — so it never inflates PAYE; the taxable portion (when taxable=true)
// is handled through the payslip taxable lane. Idempotent: re-approving an already-approved claim
// does not re-emit. Nobody approves a claim of their own.
//
// With a budget checker wired, the claim is checked against treasury budgets first: a budget set
// to Stop returns *OverBudgetError (nothing changes) unless overrideBudget is set; the caller
// decides who may override.
func (s *Service) ApproveClaim(ctx context.Context, tenantID, id uuid.UUID, by Decider, overrideBudget bool) (*ent.ExpenseClaim, error) {
	existing, err := s.GetClaim(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if existing.Approved {
		return existing, nil // already approved — idempotent, no re-emit
	}
	if err := by.decide(existing.EmployeeID); err != nil {
		return nil, err
	}
	if s.budgets != nil && !overrideBudget {
		if res := s.budgets.CheckClaimBudget(ctx, tenantID, claimCheckOf(existing)); res.Action == "stop" {
			return nil, &OverBudgetError{Result: res}
		}
	}
	updated, err := existing.Update().
		SetApproved(true).
		SetApproverID(by.UserID).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("payroll: approve claim: %w", err)
	}
	if s.publisher != nil {
		// The payload MUST match treasury claimApprovedPayload. taxable=true makes treasury skip
		// AP (the taxable portion is taxed via the payslip lane instead).
		if err := s.publisher.Publish(ctx, tenantID, updated.ID, "expense_claim.approved", claimPayload(updated)); err != nil {
			// Approval persisted; event failure is logged by the caller. Surface so caller can retry.
			return updated, fmt.Errorf("payroll: publish expense_claim.approved: %w", err)
		}
	}
	return updated, nil
}

func (s *Service) DeleteClaim(ctx context.Context, tenantID, id uuid.UUID) error {
	c, err := s.openClaim(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if err := c.Update().SetDeleteStatus(true).Exec(ctx); err != nil {
		return fmt.Errorf("payroll: delete claim: %w", err)
	}
	s.publishClaimBestEffort(ctx, tenantID, id, "expense_claim.deleted", map[string]any{"claim_id": id.String(), "tenant_id": tenantID.String()})
	return nil
}
