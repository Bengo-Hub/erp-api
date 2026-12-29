package exits

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/leave"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Proposal is the final pay worked out from the records, for HR to check and change.
type Proposal struct {
	MonthlySalary  decimal.Decimal   `json:"monthly_salary"`
	DateJoined     string            `json:"date_joined,omitempty"`
	CompletedYears int               `json:"completed_years"`
	NoticeDays     int               `json:"notice_days"`
	NoticeServed   int               `json:"notice_served"`
	PensionCovered bool              `json:"pension_covered"`
	Leave          []leave.ExitLeave `json:"leave"`
	UnusedLeave    decimal.Decimal   `json:"unused_leave"`
	Lines          []finalpay.Line   `json:"lines"`
	// Month is the payroll month (YYYY-MM) the final pay goes on.
	Month string `json:"month"`
	// Warnings are gaps in the records that change the sums.
	Warnings []string `json:"warnings"`
}

// Propose works out what the person is still owed.
func (s *Service) Propose(ctx context.Context, tenantID, id uuid.UUID) (*Proposal, error) {
	x, err := s.payable(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	rates, err := s.rates.FinalPay(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("exits: final pay rates: %w", err)
	}
	facts, err := s.pay.FinalPayFactsFor(ctx, tenantID, x.EmployeeID, x.LastWorkingDay)
	if err != nil {
		return nil, err
	}
	days, err := s.leave.ExitBalance(ctx, tenantID, x.EmployeeID, rates.Value, facts.JoinedOn, x.LastWorkingDay)
	if err != nil {
		return nil, err
	}
	month, err := s.pay.FinalPayMonth(ctx, tenantID, x.EmployeeID, x.LastWorkingDay)
	if err != nil {
		return nil, err
	}
	out := &Proposal{MonthlySalary: facts.MonthlySalary, DateJoined: dayOf(facts.JoinedOn), NoticeDays: rates.Value.NoticeDays,
		NoticeServed:   finalpay.NoticeDaysServed(x.NoticeDate, x.LastWorkingDay, rates.Value.NoticeDays),
		PensionCovered: facts.PensionCovered, Leave: days, Month: month.Format("2006-01"), Warnings: []string{}}
	for _, l := range days {
		out.UnusedLeave = out.UnusedLeave.Add(l.Unused)
	}
	if facts.JoinedOn != nil {
		out.CompletedYears = finalpay.CompletedYears(*facts.JoinedOn, x.LastWorkingDay.AddDate(0, 0, 1))
	} else {
		out.Warnings = append(out.Warnings, "The date joined is not set, so years of service and leave earned may be wrong.")
	}
	if !facts.MonthlySalary.IsPositive() {
		out.Warnings = append(out.Warnings, "No salary is set, so nothing can be worked out.")
	}
	if len(days) == 0 {
		out.Warnings = append(out.Warnings, "No paid leave type carries days over, so no unused leave is counted. Set Annual leave to carry over under Leave settings.")
	}
	if out.UnusedLeave.IsNegative() {
		out.Warnings = append(out.Warnings, fmt.Sprintf("%s more leave days were taken than earned. Add a deduction if you want them back.", out.UnusedLeave.Abs()))
	}
	out.Lines = finalpay.Propose(rates.Value, finalpay.Facts{Kind: x.Kind, MonthlySalary: facts.MonthlySalary, JoinedOn: facts.JoinedOn,
		NoticeOn: x.NoticeDate, LastDay: x.LastWorkingDay, UnusedLeave: out.UnusedLeave, PensionCovered: facts.PensionCovered})
	if out.Lines == nil {
		out.Lines = []finalpay.Line{}
	}
	return out, nil
}

// PayInput is the final pay as HR wants it.
type PayInput struct {
	Lines []finalpay.Line
	// LumpSumTax replaces the worked out tax on severance, service and notice pay.
	LumpSumTax *decimal.Decimal
}

// Preview is the last payslip as it would come out.
type Preview struct {
	LumpSumTax     decimal.Decimal     `json:"lump_sum_tax"`
	LumpSumTaxNote string              `json:"lump_sum_tax_note,omitempty"`
	Month          string              `json:"month"`
	Payslip        *payroll.PaySummary `json:"payslip"`
}

// statement checks HR's lines and adds the tax on the lines payroll does not tax itself.
func (s *Service) statement(ctx context.Context, x *ent.EmployeeExit, in PayInput) (*finalpay.Statement, error) {
	if err := finalpay.ValidateLines(in.Lines); err != nil {
		return nil, refuse.Because("%s", err.Error())
	}
	st := &finalpay.Statement{Lines: make([]finalpay.Line, len(in.Lines))}
	apart := decimal.Zero
	for i, l := range in.Lines {
		l.Label, l.Amount, l.Optional = strings.TrimSpace(l.Label), l.Amount.Round(2), false
		switch {
		case l.Deduct:
			l.Tax = ""
			if l.Code != finalpay.CodeNoticeOwed {
				l.Code = finalpay.CodeOtherOwed
			}
		case !finalpay.IsEarning(l.Code):
			l.Code = finalpay.CodeOther
		}
		if !l.Deduct && (l.Tax == finalpay.TaxSpreadBack || l.Tax == finalpay.TaxNextMonth) {
			apart = apart.Add(l.Amount)
		}
		st.Lines[i] = l
	}
	if in.LumpSumTax != nil {
		if in.LumpSumTax.IsNegative() || in.LumpSumTax.GreaterThan(apart) {
			return nil, refuse.Because("the tax on severance, service and notice pay must be between zero and %s", apart.StringFixed(2))
		}
		st.LumpSumTax, st.LumpSumTaxNote = in.LumpSumTax.Round(2), "Entered by hand."
		return st, nil
	}
	tax, note, err := s.pay.LumpSumTax(ctx, x.TenantID, x.EmployeeID, st.Lines, x.LastWorkingDay)
	if err != nil {
		return nil, err
	}
	st.LumpSumTax, st.LumpSumTaxNote = tax, note
	return st, nil
}

// PreviewPay shows the last payslip with these lines, before anything is confirmed.
func (s *Service) PreviewPay(ctx context.Context, tenantID, id uuid.UUID, in PayInput) (*Preview, error) {
	x, err := s.payable(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	st, err := s.statement(ctx, x, in)
	if err != nil {
		return nil, err
	}
	month, err := s.pay.FinalPayMonth(ctx, tenantID, x.EmployeeID, x.LastWorkingDay)
	if err != nil {
		return nil, err
	}
	slip, err := s.pay.FinalPaySummary(ctx, tenantID, x.EmployeeID, month, *st)
	if err != nil {
		return nil, err
	}
	return &Preview{LumpSumTax: st.LumpSumTax, LumpSumTaxNote: st.LumpSumTaxNote, Month: month.Format("2006-01"), Payslip: slip}, nil
}

// Confirm releases the final pay to payroll, which pays it on the next run of the month.
func (s *Service) Confirm(ctx context.Context, tenantID, id uuid.UUID, in PayInput, by *uuid.UUID) (*Detail, error) {
	x, err := s.payable(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.FinalPay.Confirmed() {
		return nil, refuse.Because("the final pay is already confirmed; reopen it to change it")
	}
	st, err := s.statement(ctx, x, in)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	st.ConfirmedAt, st.ConfirmedBy = &now, by
	if err := s.orm.EmployeeExit.UpdateOneID(x.ID).SetFinalPay(st).Exec(ctx); err != nil {
		return nil, fmt.Errorf("exits: confirm final pay: %w", err)
	}
	return s.Get(ctx, tenantID, id)
}

// Reopen takes the final pay back from payroll to change it.
func (s *Service) Reopen(ctx context.Context, tenantID, id uuid.UUID) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if !x.FinalPay.Confirmed() {
		return nil, refuse.Because("the final pay is not confirmed")
	}
	if err := s.releasePayslip(ctx, x); err != nil {
		return nil, err
	}
	st := *x.FinalPay
	st.ConfirmedAt, st.ConfirmedBy = nil, nil
	if err := s.orm.EmployeeExit.UpdateOneID(x.ID).SetFinalPay(&st).ClearFinalPayslipID().Exec(ctx); err != nil {
		return nil, fmt.Errorf("exits: reopen final pay: %w", err)
	}
	return s.Get(ctx, tenantID, id)
}

// payable loads an exit whose final pay can still be worked on.
func (s *Service) payable(ctx context.Context, tenantID, id uuid.UUID) (*ent.EmployeeExit, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	switch x.Status {
	case employeeexit.StatusRequested:
		return nil, refuse.Because("accept the resignation first")
	case employeeexit.StatusCancelled:
		return nil, refuse.Because("the exit was cancelled")
	}
	paid, err := s.paid(ctx, x)
	if err != nil {
		return nil, err
	}
	if paid {
		return nil, refuse.Because("the final pay is on a payslip that is posted for payment; correct it with a payroll reversal")
	}
	return x, nil
}

// paid reports whether the final pay is on a payslip that is posted for payment.
func (s *Service) paid(ctx context.Context, x *ent.EmployeeExit) (bool, error) {
	if x.FinalPayslipID == nil {
		return false, nil
	}
	return s.pay.PayslipLocked(ctx, x.TenantID, *x.FinalPayslipID)
}

// releasePayslip removes the draft payslip that carries the final pay, so nobody approves figures
// that no longer hold; the next payroll run writes the month again. A posted one refuses.
func (s *Service) releasePayslip(ctx context.Context, x *ent.EmployeeExit) error {
	if x.FinalPayslipID == nil {
		return nil
	}
	paid, err := s.paid(ctx, x)
	if err != nil {
		return err
	}
	if paid {
		return refuse.Because("the final pay is on a payslip that is posted for payment; correct it with a payroll reversal")
	}
	if _, err := s.pay.GetPayslip(ctx, x.TenantID, *x.FinalPayslipID); ent.IsNotFound(err) {
		return nil // already removed
	} else if err != nil {
		return fmt.Errorf("exits: draft payslip: %w", err)
	}
	return s.pay.SoftDeletePayslip(ctx, x.TenantID, *x.FinalPayslipID)
}
