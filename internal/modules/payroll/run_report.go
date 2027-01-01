package payroll

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/consultantvoucher"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebankaccount"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/loans"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// What HR should look at before a payroll is processed. The preview shows it above the figures, and
// the finished run keeps the people it left out.

// Issue levels.
const (
	LevelLeftOut = "left_out" // the person gets no payslip in this run
	LevelCheck   = "check"    // the person is paid, but something is missing or looks wrong
)

// Issue codes.
const (
	IssueNoSalary       = "no_salary"
	IssueNoContract     = "no_contract"
	IssueNotComputed    = "not_computed"
	IssueNoType         = "no_employment_type"
	IssueNoBankAccount  = "no_bank_account"
	IssueNoPhone        = "no_payout_phone"
	IssueNumbersMissing = "statutory_numbers"
	IssueNothingToPay   = "zero_net_pay"
	IssuePaidElsewhere  = "paid_elsewhere"
	IssueLoanInterest   = "loan_interest"
	IssueOldPayslip     = "old_payslip"
	IssueWaiting        = "waiting_approval"     // recorded for the person, but nobody approved it
	IssueLoanStuck      = "loan_not_deducted"    // money is owed, but the loan's terms take nothing
	IssueItemOff        = "component_off"        // given to the person, but switched off for the company
	IssueItemEmpty      = "component_no_value"   // given to the person without an amount or a rate
	IssueLimited        = "deduction_limited"    // the legal limits or the net pay left stopped a deduction
	IssueEmptyDays      = "empty_days"           // planned days nobody clocked in or filled in
	IssueAttendance     = "attendance_review"    // paid days somebody should look at first
	IssueNewAccount     = "bank_account_changed" // the pay goes to an account changed since the last payroll
	IssueNoStartDate    = "no_start_date"        // a new record without the date joined is paid the full month
	IssueSamePerson     = "same_person"          // two records on the run look like one person
)

// RunIssue is one thing to look at for one person.
type RunIssue struct {
	EmployeeID     uuid.UUID `json:"employee_id"`
	EmployeeName   string    `json:"employee_name"`
	EmployeeNumber string    `json:"employee_number,omitempty"`
	Level          string    `json:"level"`
	Code           string    `json:"code"`
	Message        string    `json:"message"`
}

// RunReport is the outcome of a run or a preview.
type RunReport struct {
	Lines  []LineResult
	Issues []RunIssue
}

// errNoSalary marks a person without a salary for the month.
var errNoSalary = errors.New("no active salary details")

func noSalaryMessage(payType string) string {
	switch payType {
	case PayTypeCasual:
		return "No pay is set for this casual worker. Set the monthly pay on the Salary tab, or pay the days worked under Casual Payments."
	case PayTypeConsultant:
		return "No monthly fee is set for this consultant. Set it on the Salary tab, or pay by voucher under Consultants."
	}
	return "No salary is set for this month. Set it on the Salary tab of the employee."
}

// nothingToPay reports a person who has neither pay nor a payment this month.
func nothingToPay(in payrollengine.EmployeeInput, items EmployeeItemized) bool {
	if items.LastPayslip {
		return false
	}
	for _, v := range []decimal.Decimal{in.GrossPay, in.TaxableAllowances, in.NonTaxableEarnings, in.Reimbursements, in.LumpSum, in.NonCashBenefits} {
		if v.IsPositive() {
			return false
		}
	}
	return true
}

func (r *RunReport) add(e *ent.Employee, level, code, message string) {
	i := RunIssue{EmployeeID: e.ID, EmployeeName: people.FullName(e), Level: level, Code: code, Message: message}
	if e.EmployeeNumber != nil {
		i.EmployeeNumber = *e.EmployeeNumber
	}
	r.Issues = append(r.Issues, i)
}

func (r *RunReport) leaveOut(e *ent.Employee, code, message string) {
	r.add(e, LevelLeftOut, code, message)
}
func (r *RunReport) check(e *ent.Employee, code, message string) {
	r.add(e, LevelCheck, code, message)
}

// LeftOut lists the people without a payslip in this run.
func (r *RunReport) LeftOut() []RunIssue {
	out := []RunIssue{}
	for _, i := range r.Issues {
		if i.Level == LevelLeftOut {
			out = append(out, i)
		}
	}
	return out
}

// sort puts the people who are left out first, then goes by name.
func (r *RunReport) sort() {
	sort.SliceStable(r.Issues, func(a, b int) bool {
		x, y := r.Issues[a], r.Issues[b]
		if x.Level != y.Level {
			return x.Level == LevelLeftOut
		}
		return strings.ToLower(x.EmployeeName) < strings.ToLower(y.EmployeeName)
	})
}

// sumDeductions fills in what came off for loans, withholding tax and the assigned deductions.
func (l *LineResult) sumDeductions(res payrollengine.PayslipResult, items EmployeeItemized) {
	for _, g := range []struct {
		sum     *decimal.Decimal
		applied []decimal.Decimal
	}{{&l.Loans, res.LoansApplied}, {&l.Advances, res.AdvancesApplied}, {&l.LossDamages, res.LossDamagesApplied}, {&l.StaffPurchases, res.StaffPurchasesApplied}} {
		for _, a := range g.applied {
			*g.sum = g.sum.Add(a)
		}
	}
	for _, d := range items.OtherDeductions {
		if d.Code == CodeWithholdingTax {
			l.WithholdingTax = l.WithholdingTax.Add(res.OtherDeductionsApplied[d.Index])
		} else {
			l.OtherDeductions = l.OtherDeductions.Add(res.OtherDeductionsApplied[d.Index])
		}
	}
}

// review checks one person who is on the run with what is already loaded.
func (r *RunReport) review(e *ent.Employee, line LineResult, pre *runInputs) {
	res := line.Result
	if line.EmploymentType == "" {
		r.check(e, IssueNoType, "No employment type is set, so this person is paid like permanent staff.")
	}
	var missing []string
	for _, n := range []struct {
		due  bool
		have string
		name string
	}{
		{res.PAYE.IsPositive() || line.WithholdingTax.IsPositive(), e.PinNo, "KRA PIN"},
		{res.NSSFEmployeeTier1.IsPositive(), e.NssfNo, "NSSF number"},
		{res.SHIFOrNHIF.IsPositive(), text(e.ShifOrNhifNumber), "SHIF number"},
	} {
		if n.due && strings.TrimSpace(n.have) == "" {
			missing = append(missing, n.name)
		}
	}
	if len(missing) > 0 {
		r.check(e, IssueNumbersMissing, "Missing for the statutory returns: "+strings.Join(missing, ", ")+".")
	}
	if !res.NetPay.IsPositive() {
		r.check(e, IssueNothingToPay, "The net pay is zero.")
	}
	for _, l := range pre.loans[e.ID] {
		if l.InterestRate.IsPositive() && loans.Of(l).Method == loans.MethodNone {
			r.check(e, IssueLoanInterest, fmt.Sprintf("%s has an interest rate of %s%%, but no way of working it out is chosen, so no interest is charged. Edit the loan to choose flat or reducing balance.",
				pre.loanLabel(l), l.InterestRate))
		}
	}
	if sal := employees.SalaryInForce(pre.salaries[e.ID], employees.MonthEnd(pre.period)); sal != nil {
		switch sal.PreferredPayoutMethod {
		case "", "bank_transfer":
			pre.byBank[e.ID] = true
		case "mpesa_b2c", "airtel", "paystack_mobile":
			if strings.TrimSpace(sal.PayoutPhone) == "" {
				r.check(e, IssueNoPhone, "Paid by mobile money, but no payout phone number is set.")
			}
		}
	}
}

// reviewItems names every deduction, earning or benefit recorded for a person that the month leaves out
// or takes only in part, with the reason, so nothing goes missing without a word.
func (r *RunReport) reviewItems(e *ent.Employee, items EmployeeItemized, res payrollengine.PayslipResult, pre *runInputs) {
	for _, w := range pre.waiting[e.ID] {
		r.check(e, IssueWaiting, fmt.Sprintf("%s of %s waits for approval, so it does not come off this pay.", w.label, w.amount.StringFixed(2)))
	}
	for _, l := range pre.loans[e.ID] {
		owed := loans.Of(l).Owed()
		switch {
		case items.LastPayslip || !owed.IsPositive() || l.StartDate != nil && l.StartDate.After(employees.MonthEnd(pre.period)):
			// Taken in full, repaid, or not due yet.
		case !dateActive(l.StartDate, l.EndDate, pre.period):
			r.check(e, IssueLoanStuck, fmt.Sprintf("%s still has %s to repay, but its end date %s has passed, so nothing comes off. Edit the loan to move the end date.",
				pre.loanLabel(l), owed.StringFixed(2), l.EndDate.Format("2 January 2006")))
		case !l.MonthlyInstallment.IsPositive():
			r.check(e, IssueLoanStuck, fmt.Sprintf("%s still has %s to repay, but no monthly installment is set, so nothing comes off. Edit the loan to set it.",
				pre.loanLabel(l), owed.StringFixed(2)))
		}
	}
	for _, b := range pre.benefits[e.ID] {
		if b.ComponentID == nil || !dateActive(b.EffectiveDate, b.EndDate, pre.period) {
			continue
		}
		rc, ok := pre.components[*b.ComponentID]
		if !ok || rc.Statutory || rc.ManagedBy != "" || !rc.InForce(pre.period) {
			continue
		}
		if !rc.Active {
			r.check(e, IssueItemOff, rc.Title+" is given to this person, but it is switched off in the payroll settings, so it is not on this pay.")
			continue
		}
		if t := payrollsettings.Terms(b, rc); !t.Amount.IsPositive() && !t.Percentage.IsPositive() {
			r.check(e, IssueItemEmpty, rc.Title+" is given to this person without an amount or a rate, so it is not on this pay.")
		}
	}
	var short []string
	for _, d := range items.Deferred {
		short = append(short, d.Label+" "+d.Amount.StringFixed(2))
	}
	if len(short) > 0 {
		when := "is left for next month"
		if items.LastPayslip {
			when = "is still owed after this last payslip"
		}
		r.check(e, IssueLimited, "The law limits how much may come off a month's pay, so this "+when+": "+strings.Join(short, ", ")+".")
	}
	short = nil
	for _, d := range items.OtherDeductions {
		if left := d.Amount.Sub(res.OtherDeductionsApplied[d.Index]); left.IsPositive() {
			short = append(short, d.Label+" "+left.StringFixed(2))
		}
	}
	if len(short) > 0 {
		r.check(e, IssueLimited, "There is not enough pay left, so this is not deducted and does not carry over: "+strings.Join(short, ", ")+".")
	}
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// reviewRun does the checks that need a look at other records, one query each for the whole run.
func (s *Service) reviewRun(ctx context.Context, p RunParams, emps []*ent.Employee, pre *runInputs, rep *RunReport) error {
	paid := make(map[uuid.UUID]bool, len(rep.Lines))
	outside := map[uuid.UUID]bool{} // casual workers and consultants on the run
	for _, l := range rep.Lines {
		paid[l.EmployeeID] = true
		if l.PayType != PayTypeStaff {
			outside[l.EmployeeID] = true
		}
	}
	accounts := map[uuid.UUID]*ent.EmployeeBankAccount{} // where the pay by bank goes
	for _, chunk := range chunkIDs(pre.byBank) {
		rows, err := s.orm.EmployeeBankAccount.Query().Where(employeebankaccount.TenantID(p.TenantID),
			employeebankaccount.EmployeeIDIn(chunk...)).All(ctx)
		if err != nil {
			return fmt.Errorf("payroll: bank accounts: %w", err)
		}
		for _, a := range rows {
			delete(pre.byBank, a.EmployeeID)
			if a.IsPrimary || accounts[a.EmployeeID] == nil {
				accounts[a.EmployeeID] = a
			}
		}
	}
	first := firstOfMonth(p.Period)
	lastRun, err := s.lastPayrollBefore(ctx, p.TenantID, first)
	if err != nil {
		return err
	}
	next := first.AddDate(0, 1, 0)
	elsewhere := map[uuid.UUID]decimal.Decimal{}
	for _, chunk := range chunkIDs(outside) {
		casual, err := s.orm.CasualPayment.Query().Where(casualpayment.TenantID(p.TenantID), casualpayment.DeleteStatus(false),
			casualpayment.EmployeeIDIn(chunk...), casualpayment.PayrollMonthGTE(first), casualpayment.PayrollMonthLT(next)).All(ctx)
		if err != nil {
			return fmt.Errorf("payroll: casual payments: %w", err)
		}
		for _, c := range casual {
			elsewhere[*c.EmployeeID] = elsewhere[*c.EmployeeID].Add(c.Amount)
		}
		vouchers, err := s.orm.ConsultantVoucher.Query().Where(consultantvoucher.TenantID(p.TenantID), consultantvoucher.DeleteStatus(false),
			consultantvoucher.EmployeeIDIn(chunk...), consultantvoucher.PeriodGTE(first), consultantvoucher.PeriodLT(next)).All(ctx)
		if err != nil {
			return fmt.Errorf("payroll: consultant vouchers: %w", err)
		}
		for _, v := range vouchers {
			elsewhere[v.EmployeeID] = elsewhere[v.EmployeeID].Add(v.GrossAmount)
		}
	}
	for _, e := range emps {
		if pre.byBank[e.ID] {
			rep.check(e, IssueNoBankAccount, "Paid by bank transfer, but no bank account is recorded.")
		}
		if a := accounts[e.ID]; paid[e.ID] && a != nil && !lastRun.IsZero() && a.UpdatedAt.After(lastRun) {
			rep.check(e, IssueNewAccount, fmt.Sprintf("The bank account was added or changed on %s, after the last payroll. Make sure this person asked for it.", a.UpdatedAt.Format("2 January")))
		}
		if sum := elsewhere[e.ID]; sum.IsPositive() {
			rep.check(e, IssuePaidElsewhere, fmt.Sprintf("Payments of %s for this month are already recorded under Casual Payments or Consultants. Make sure the same work is not paid twice.", sum.StringFixed(2)))
		}
		// The record is as new as the month, so the person may have started during it.
		if paid[e.ID] && !pre.employment[e.ID].joined && e.CreatedAt.After(first.AddDate(0, 0, 1)) {
			rep.check(e, IssueNoStartDate, "No start date is set, so the full month is paid. Set the date joined if this person started during the month.")
		}
	}
	rep.samePerson(emps, paid, pre)
	return s.oldPayslips(ctx, p, paid, rep)
}

// lastPayrollBefore is when the payslips of the newest payroll before a month were written, zero
// without one. Payslips that were never approved do not count as a payroll.
func (s *Service) lastPayrollBefore(ctx context.Context, tenantID uuid.UUID, month time.Time) (time.Time, error) {
	last, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.DeleteStatus(false), payslip.PaymentPeriodLT(month),
		payslip.ApprovalStatus("approved")).Order(ent.Desc(payslip.FieldPaymentPeriod), ent.Desc(payslip.FieldCreatedAt)).
		Select(payslip.FieldID, payslip.FieldCreatedAt).First(ctx)
	if ent.IsNotFound(err) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("payroll: last payroll: %w", err)
	}
	return last.CreatedAt, nil
}

// samePerson names records that are paid side by side and look like one person: the same names in any
// order, or the same payout phone.
func (r *RunReport) samePerson(emps []*ent.Employee, paid map[uuid.UUID]bool, pre *runInputs) {
	seen := map[string]*ent.Employee{}
	for _, e := range emps {
		if !paid[e.ID] {
			continue
		}
		names := strings.Fields(strings.ToLower(e.FirstName + " " + e.LastName))
		sort.Strings(names)
		marks := []struct{ key, why string }{{"name " + strings.Join(names, " "), "the same name"}}
		if len(names) < 2 {
			marks = nil // one name says too little
		}
		if sal := employees.SalaryInForce(pre.salaries[e.ID], employees.MonthEnd(pre.period)); sal != nil {
			if phone := lastDigits(sal.PayoutPhone, 9); phone != "" {
				marks = append(marks, struct{ key, why string }{"phone " + phone, "the same payout phone"})
			}
		}
		for _, m := range marks {
			other := seen[m.key]
			if other == nil {
				seen[m.key] = e
				continue
			}
			r.check(e, IssueSamePerson, fmt.Sprintf("Has %s as %s, who is on this run too. If it is one person with two records, remove one record so the pay does not go out twice.",
				m.why, strings.TrimSpace(other.FirstName+" "+other.LastName+" "+text(other.EmployeeNumber))))
			break
		}
	}
}

// lastDigits is the end of a phone number without spaces or a country code; "" when it is shorter.
func lastDigits(phone string, n int) string {
	digits := strings.Map(func(c rune) rune {
		if c < '0' || c > '9' {
			return -1
		}
		return c
	}, phone)
	if len(digits) < n {
		return ""
	}
	return digits[len(digits)-n:]
}

// oldPayslips names people who have a payslip for the month from an earlier run and are not on this
// one any more, because approving the payroll would pay them.
func (s *Service) oldPayslips(ctx context.Context, p RunParams, paid map[uuid.UUID]bool, rep *RunReport) error {
	if len(p.EmployeeIDs) > 0 || p.EmploymentType != "" || p.OutletID != uuid.Nil || p.DepartmentID != uuid.Nil || p.RegionID != uuid.Nil || p.ProjectID != uuid.Nil {
		return nil // a part of the company: the others are not on this run on purpose
	}
	rows, err := s.orm.Payslip.Query().Where(payslip.TenantID(p.TenantID), payslip.PaymentPeriod(p.Period),
		payslip.DeleteStatus(false), payslip.Published(false), payslip.BatchRefIsNil()).
		Select(payslip.FieldID, payslip.FieldEmployeeID).All(ctx)
	if err != nil {
		return fmt.Errorf("payroll: earlier payslips: %w", err)
	}
	left := map[uuid.UUID]bool{}
	for _, r := range rows {
		if !paid[r.EmployeeID] {
			left[r.EmployeeID] = true
		}
	}
	for _, chunk := range chunkIDs(left) {
		people, err := s.orm.Employee.Query().Where(employee.TenantID(p.TenantID), employee.IDIn(chunk...)).All(ctx)
		if err != nil {
			return fmt.Errorf("payroll: earlier payslips: %w", err)
		}
		for _, e := range people {
			rep.check(e, IssueOldPayslip, "Has a payslip for this month from an earlier run, but is not on this one. Delete that payslip if it should not be paid.")
		}
	}
	return nil
}
