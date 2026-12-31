package payroll

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/generalhrsettings"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/ent/salarydetails"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
)

// Joiners and leavers. A person who joined or left during the month is paid for the days they were
// employed (general HR setting partial_months), and the confirmed final pay of an exit is paid on
// one payslip: that of the month of the last working day, or a later month when it was confirmed
// after that payroll was posted.

// partMonthRule is how a company pays the month somebody joins or leaves in.
type partMonthRule struct {
	mode       string // finalpay.PartMonth*
	sixDayWeek bool
}

// employment is how much of the run's month a person was employed. The zero value is a full month.
type employment struct {
	days, total int  // days employed and days in the month, as the company counts them
	partMonth   bool // the pay is for those days only
	// first and last are the days of the month the person was employed from and to.
	first, last time.Time
	joined      bool // the date joined is on record
	// kind is the employment type from the HR details ("" when none is set).
	kind string
	// final is the exit whose confirmed final pay goes on this payslip; nil otherwise.
	final *ent.EmployeeExit
}

// share is the part of a monthly amount that is due.
func (e employment) share(amount decimal.Decimal) decimal.Decimal {
	if part := e.unrounded(amount); !part.Equal(amount) {
		return part.Round(2)
	}
	return amount
}

// unrounded is share before rounding, for sums that take more off the month.
func (e employment) unrounded(amount decimal.Decimal) decimal.Decimal {
	switch {
	case e.notEmployed():
		return decimal.Zero // the last working day was in an earlier month
	case !e.partMonth || e.days >= e.total:
		return amount
	}
	return amount.Mul(decimal.NewFromInt(int64(e.days))).Div(decimal.NewFromInt(int64(e.total)))
}

// notEmployed reports a person whose last working day was before the month: only the final pay is
// left to pay.
func (e employment) notEmployed() bool { return e.total > 0 && e.days <= 0 }

// basicLabel is the name of the basic pay line: it says so when only part of the month is paid.
func (e employment) basicLabel() string {
	if e.partMonth && e.total > 0 && e.days < e.total {
		return fmt.Sprintf("Basic Pay (%d of %d days)", e.days, e.total)
	}
	return "Basic Pay"
}

// runExits are the exits that matter to a run, by employee.
type runExits map[uuid.UUID]*runExit

type runExit struct {
	*ent.EmployeeExit
	due bool // the confirmed final pay goes on this run's payslip
}

func firstOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// loadExits reads every open exit (its last working day ends the pay also when nobody has closed the
// exit yet), the closed ones that end in the run's month or later, and those whose confirmed final
// pay is not on a payslip yet or is on the one this run writes again.
func (s *Service) loadExits(ctx context.Context, p RunParams) (runExits, error) {
	first := firstOfMonth(p.Period)
	onThisPayslip := func(sel *entsql.Selector) {
		t := entsql.Table(payslip.Table)
		sel.Where(entsql.In(sel.C(employeeexit.FieldFinalPayslipID),
			entsql.Select(t.C(payslip.FieldID)).From(t).Where(entsql.And(
				entsql.EQ(t.C(payslip.FieldTenantID), p.TenantID),
				entsql.Or(entsql.EQ(t.C(payslip.FieldPaymentPeriod), p.Period), entsql.EQ(t.C(payslip.FieldDeleteStatus), true))))))
	}
	q := s.orm.EmployeeExit.Query().Where(
		employeeexit.TenantID(p.TenantID),
		employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed),
		employeeexit.Or(employeeexit.StatusEQ(employeeexit.StatusOpen), employeeexit.LastWorkingDayGTE(first),
			employeeexit.FinalPayslipIDIsNil(), onThisPayslip))
	if len(p.EmployeeIDs) > 0 {
		q = q.Where(employeeexit.EmployeeIDIn(p.EmployeeIDs...))
	}
	rows, err := q.Order(ent.Asc(employeeexit.FieldLastWorkingDay)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("payroll: exits: %w", err)
	}
	// Final pay already on another month's payslip is not paid again.
	slipIDs := map[uuid.UUID]bool{}
	for _, x := range rows {
		if x.FinalPayslipID != nil {
			slipIDs[*x.FinalPayslipID] = true
		}
	}
	elsewhere := map[uuid.UUID]bool{}
	for _, chunk := range chunkIDs(slipIDs) {
		ids, err := s.orm.Payslip.Query().Where(payslip.TenantID(p.TenantID), payslip.IDIn(chunk...),
			payslip.DeleteStatus(false), payslip.PaymentPeriodNEQ(p.Period)).IDs(ctx)
		if err != nil {
			return nil, fmt.Errorf("payroll: final payslips: %w", err)
		}
		for _, id := range ids {
			elsewhere[id] = true
		}
	}
	out := make(runExits, len(rows))
	for _, x := range rows {
		paid := x.FinalPayslipID != nil && elsewhere[*x.FinalPayslipID]
		left := !firstOfMonth(x.LastWorkingDay).After(first) // not before the month of the last day
		confirmed := x.FinalPay.Confirmed()
		if p.FinalPayDraft != nil && !p.Persist {
			x.FinalPay, confirmed = p.FinalPayDraft, true
		}
		out[x.EmployeeID] = &runExit{EmployeeExit: x, due: confirmed && !paid && left}
	}
	return out, nil
}

// onPayroll lists the people an exit keeps on the run although they are already marked as left:
// they worked in the month, or their final pay is due.
func (r runExits) onPayroll(period time.Time) []uuid.UUID {
	var ids []uuid.UUID
	for id, x := range r {
		if x.due || !x.LastWorkingDay.Before(firstOfMonth(period)) {
			ids = append(ids, id)
		}
	}
	return ids
}

// employmentIn works out how much of the month a person was employed. ok is false when they were
// not employed in it and no final pay is due, so they are not on the run.
func (r runExits) employmentIn(emp *ent.Employee, joined *time.Time, period time.Time, rule partMonthRule) (job employment, ok bool) {
	var lastDay *time.Time
	x := r[emp.ID]
	// A closed exit of a person who is on staff again belongs to the earlier employment.
	if x != nil && (emp.Terminated || x.Status == employeeexit.StatusOpen) {
		lastDay = &x.LastWorkingDay
	}
	job.first, job.last, job.joined = firstOfMonth(period), employees.MonthEnd(period), joined != nil
	if joined != nil && joined.After(job.first) {
		job.first = *joined
	}
	if lastDay != nil && lastDay.Before(job.last) {
		job.last = *lastDay
	}
	job.partMonth = rule.mode != finalpay.PartMonthFull
	job.days, job.total = finalpay.EmployedDays(period, joined, lastDay)
	if rule.mode == finalpay.PartMonthWorking {
		// Somebody employed on days off only is still paid for calendar days.
		if days, total := finalpay.EmployedWorkingDays(period, joined, lastDay, rule.sixDayWeek); days > 0 {
			job.days, job.total = days, total
		}
	}
	if x != nil && x.due {
		job.final = x.EmployeeExit
	}
	return job, job.days > 0 || job.final != nil
}

// applyFinalPay adds the confirmed final pay to the engine input and the payslip items.
func applyFinalPay(x *ent.EmployeeExit, in *payrollengine.EmployeeInput, items *EmployeeItemized) {
	if x == nil || x.FinalPay == nil {
		return
	}
	for _, l := range x.FinalPay.Lines {
		switch {
		case l.Deduct:
			items.OtherDeductions = append(items.OtherDeductions, DeductionLine{
				Code: l.Code, Label: l.Label, Phase: payrollengine.PhaseAfterPAYE, Amount: l.Amount, Index: len(in.OtherDeductions),
			})
			in.OtherDeductions = append(in.OtherDeductions, payrollengine.Deduction{
				Phase: payrollengine.PhaseAfterPAYE, Priority: finalDeductionPriority, Amount: l.Amount,
			})
		case l.Tax == finalpay.TaxMonth:
			in.TaxableAllowances = in.TaxableAllowances.Add(l.Amount)
			items.Earnings = append(items.Earnings, EarningLine{Code: l.Code, Label: l.Label, Amount: l.Amount})
		case l.Tax == finalpay.TaxNone:
			in.NonTaxableEarnings = in.NonTaxableEarnings.Add(l.Amount)
			items.Allowances = append(items.Allowances, LabeledAmount{Code: l.Code, Label: l.Label, Amount: l.Amount})
		default: // taxed by a rule of its own; the tax was worked out when the statement was confirmed
			in.LumpSum = in.LumpSum.Add(l.Amount)
			items.Allowances = append(items.Allowances, LabeledAmount{Code: l.Code, Label: l.Label, Amount: l.Amount})
		}
	}
	in.LumpSumTax = x.FinalPay.LumpSumTax
}

// finalDeductionPriority takes what the leaver owes after the deductions of the catalogue.
const finalDeductionPriority = 20

// FinalPayFacts reads what the final pay sums need to know: the salary in force on the last day,
// the date joined and whether NSSF or a pension scheme covers the person.
type FinalPayFacts struct {
	MonthlySalary  decimal.Decimal
	JoinedOn       *time.Time
	PensionCovered bool
	TaxCategory    string
}

// FinalPayFactsFor loads the facts of one employee.
func (s *Service) FinalPayFactsFor(ctx context.Context, tenantID, employeeID uuid.UUID, lastDay time.Time) (FinalPayFacts, error) {
	var f FinalPayFacts
	rows, err := s.orm.SalaryDetails.Query().Where(salarydetails.TenantID(tenantID),
		salarydetails.EmployeeID(employeeID), salarydetails.IsActive(true)).All(ctx)
	if err != nil {
		return f, fmt.Errorf("final pay: salary: %w", err)
	}
	if sd := employees.SalaryInForce(rows, employees.MonthEnd(lastDay)); sd != nil {
		f.MonthlySalary, f.TaxCategory = sd.MonthlySalary, sd.IncomeTax
		f.PensionCovered = sd.PensionContribution.IsPositive()
	}
	hr, err := s.orm.HRDetails.Query().Where(hrdetails.TenantID(tenantID), hrdetails.EmployeeID(employeeID)).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return f, fmt.Errorf("final pay: hr details: %w", err)
	}
	if hr != nil {
		f.JoinedOn = hr.DateJoined
	}
	if !f.PensionCovered && s.settings != nil {
		// Payroll takes NSSF from everyone on it unless the company switched it off.
		cfg, err := s.settings.BuildEngineConfig(ctx, tenantID, firstOfMonth(lastDay), false)
		if err != nil {
			return f, fmt.Errorf("final pay: payroll settings: %w", err)
		}
		f.PensionCovered = cfg.NSSF != nil && !cfg.Disabled[payrollengine.CompNSSF]
	}
	return f, nil
}

// LumpSumTax works out the PAYE on the final pay lines that are not taxed with the month's salary,
// and says how. Severance and service pay are spread back over the years worked, at most five,
// starting with the year before the exit; pay instead of notice is taxed as the pay of the months
// after it.
func (s *Service) LumpSumTax(ctx context.Context, tenantID, employeeID uuid.UUID, lines []finalpay.Line, lastDay time.Time) (decimal.Decimal, string, error) {
	spread, notice := decimal.Zero, decimal.Zero
	for _, l := range lines {
		switch {
		case l.Deduct:
		case l.Tax == finalpay.TaxSpreadBack:
			spread = spread.Add(l.Amount)
		case l.Tax == finalpay.TaxNextMonth:
			notice = notice.Add(l.Amount)
		}
	}
	if !spread.IsPositive() && !notice.IsPositive() {
		return decimal.Zero, "", nil
	}
	facts, err := s.FinalPayFactsFor(ctx, tenantID, employeeID, lastDay)
	if err != nil {
		return decimal.Zero, "", err
	}
	if facts.TaxCategory == "none" {
		return decimal.Zero, "No income tax: the person is tax exempt.", nil
	}
	nowTable, err := s.incomeTable(ctx, tenantID, firstOfMonth(lastDay), facts.TaxCategory)
	if err != nil {
		return decimal.Zero, "", err
	}
	if nowTable == nil {
		return decimal.Zero, "No income tax: PAYE is switched off for the company.", nil
	}

	tax := decimal.Zero
	var notes []string
	if spread.IsPositive() {
		served := 0
		if facts.JoinedOn != nil {
			served = finalpay.CompletedYears(*facts.JoinedOn, lastDay.AddDate(0, 0, 1))
		}
		shares := payrollengine.SpreadBackShares(spread, served)
		years := make([]payrollengine.YearIncome, len(shares))
		for i := range shares {
			year := lastDay.Year() - 1 - i
			table, err := s.incomeTable(ctx, tenantID, time.Date(year, time.December, 1, 0, 0, 0, 0, time.UTC), facts.TaxCategory)
			if errors.Is(err, payrollengine.ErrFormulaNotConfigured) || (err == nil && table == nil) {
				table, err = nowTable, nil // no table kept for that year
			}
			if err != nil {
				return decimal.Zero, "", err
			}
			taxable, err := s.taxablePayOfYear(ctx, tenantID, employeeID, year, facts)
			if err != nil {
				return decimal.Zero, "", err
			}
			years[i] = payrollengine.YearIncome{Table: table, Taxable: taxable}
		}
		part, err := payrollengine.SpreadBackTax(shares, years)
		if err != nil {
			return decimal.Zero, "", fmt.Errorf("final pay: tax: %w", err)
		}
		tax = tax.Add(part)
		first, last := lastDay.Year()-len(shares), lastDay.Year()-1
		span := fmt.Sprintf("%d to %d", first, last)
		if first == last {
			span = fmt.Sprint(last)
		}
		notes = append(notes, fmt.Sprintf("Severance and service pay of %s spread back over %s: tax %s.",
			spread.StringFixed(2), span, part.StringFixed(2)))
	}
	if notice.IsPositive() {
		months := decimal.NewFromInt(1)
		if facts.MonthlySalary.IsPositive() {
			months = notice.Div(facts.MonthlySalary)
		}
		part, err := payrollengine.NextMonthsTax(nowTable, notice, months)
		if err != nil {
			return decimal.Zero, "", fmt.Errorf("final pay: tax: %w", err)
		}
		tax = tax.Add(part)
		notes = append(notes, fmt.Sprintf("Pay instead of notice of %s taxed as the pay after the last day: tax %s.",
			notice.StringFixed(2), part.StringFixed(2)))
	}
	return tax, strings.Join(notes, " "), nil
}

// incomeTable is the income tax table in force in a month for a tax category; nil when the company
// switched PAYE off.
func (s *Service) incomeTable(ctx context.Context, tenantID uuid.UUID, month time.Time, category string) (*payrollengine.FormulaRates, error) {
	cfg, err := s.settings.BuildEngineConfig(ctx, tenantID, month, false)
	if err != nil {
		return nil, fmt.Errorf("final pay: payroll settings: %w", err)
	}
	if cfg.Disabled[payrollengine.CompPAYE] {
		return nil, nil
	}
	if category != "secondary" {
		return cfg.Income, nil
	}
	if cfg.IncomeSecondary != nil {
		return cfg.IncomeSecondary, nil
	}
	table := *cfg.Income
	table.PersonalRelief = decimal.Zero // the first employer already gave the relief
	return &table, nil
}

// taxablePayOfYear is a past year's taxable pay: its payslips, scaled to the months employed when
// some of them are not in the system, or the current salary for those months when none is.
func (s *Service) taxablePayOfYear(ctx context.Context, tenantID, employeeID uuid.UUID, year int, f FinalPayFacts) (decimal.Decimal, error) {
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(1, 0, 0)
	months := 12
	if f.JoinedOn != nil && f.JoinedOn.After(from) {
		months = max(finalpay.CompletedMonths(*f.JoinedOn, to.AddDate(0, 0, -1)), 0)
	}
	slips, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.EmployeeID(employeeID),
		payslip.DeleteStatus(false), payslip.ApprovalStatusNEQ("rejected"),
		payslip.PaymentPeriodGTE(from), payslip.PaymentPeriodLT(to)).
		Select(payslip.FieldTaxablePay).All(ctx)
	if err != nil {
		return decimal.Zero, fmt.Errorf("final pay: payslips of %d: %w", year, err)
	}
	if len(slips) == 0 {
		return f.MonthlySalary.Mul(decimal.NewFromInt(int64(months))), nil
	}
	total := decimal.Zero
	for _, p := range slips {
		total = total.Add(p.TaxablePay)
	}
	if len(slips) < months {
		total = total.Mul(decimal.NewFromInt(int64(months))).DivRound(decimal.NewFromInt(int64(len(slips))), 2)
	}
	return total, nil
}

// markFinalPayPaid notes on the exit which payslip carries its final pay.
func (s *Service) markFinalPayPaid(ctx context.Context, x *ent.EmployeeExit, payslipID uuid.UUID) error {
	if x == nil || (x.FinalPayslipID != nil && *x.FinalPayslipID == payslipID) {
		return nil
	}
	return s.orm.EmployeeExit.UpdateOneID(x.ID).SetFinalPayslipID(payslipID).Exec(ctx)
}

// lockedPayslip matches payslips a run must not change: posted for payment or paid.
func lockedPayslip() predicate.Payslip {
	return payslip.And(payslip.DeleteStatus(false), payslip.Or(payslip.Published(true),
		payslip.And(payslip.BatchRefNotNil(), payslip.ApprovalStatus("approved"))))
}

// PayslipLocked reports whether a payslip is posted for payment or paid.
func (s *Service) PayslipLocked(ctx context.Context, tenantID, id uuid.UUID) (bool, error) {
	ok, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.ID(id), lockedPayslip()).Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("payroll: payslip check: %w", err)
	}
	return ok, nil
}

// FinalPayMonth is the month whose payroll will carry a leaver's final pay: that of the last day,
// or the first month after it whose payslip is not posted yet.
func (s *Service) FinalPayMonth(ctx context.Context, tenantID, employeeID uuid.UUID, lastDay time.Time) (time.Time, error) {
	month := firstOfMonth(lastDay)
	rows, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.EmployeeID(employeeID),
		payslip.PaymentPeriodGTE(month), lockedPayslip()).Select(payslip.FieldPaymentPeriod).All(ctx)
	if err != nil {
		return month, fmt.Errorf("payroll: posted payslips: %w", err)
	}
	posted := map[string]bool{}
	for _, r := range rows {
		posted[r.PaymentPeriod.Format("2006-01")] = true
	}
	for posted[month.Format("2006-01")] {
		month = month.AddDate(0, 1, 0)
	}
	return month, nil
}

// partMonthRule reads how the company pays the month somebody joins or leaves in. Without a row of
// its own, or with a value nobody knows, it pays for the calendar days employed.
func (s *Service) partMonthRule(ctx context.Context, tenantID uuid.UUID) (partMonthRule, error) {
	rule := partMonthRule{mode: finalpay.PartMonthCalendar}
	g, err := s.orm.GeneralHRSettings.Query().Where(generalhrsettings.TenantID(tenantID)).First(ctx)
	if ent.IsNotFound(err) {
		return rule, nil
	}
	if err != nil {
		return rule, fmt.Errorf("payroll: part month setting: %w", err)
	}
	if finalpay.ValidPartMonth(g.PartialMonths) {
		rule.mode = g.PartialMonths
	}
	if rule.mode != finalpay.PartMonthWorking {
		return rule, nil
	}
	rates, err := s.paySettings().FinalPay(ctx, tenantID)
	if err != nil {
		return rule, fmt.Errorf("payroll: final pay settings: %w", err)
	}
	rule.sixDayWeek = rates.Value.SixDayWeek()
	return rule, nil
}
