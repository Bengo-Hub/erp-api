package payroll

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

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
	i := RunIssue{EmployeeID: e.ID, EmployeeName: strings.TrimSpace(e.FirstName + " " + e.LastName), Level: level, Code: code, Message: message}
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
	}{{&l.Loans, res.LoansApplied}, {&l.Advances, res.AdvancesApplied}, {&l.Advances, res.LossDamagesApplied}, {&l.StaffPurchases, res.StaffPurchasesApplied}} {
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
	for _, chunk := range chunkIDs(pre.byBank) {
		rows, err := s.orm.EmployeeBankAccount.Query().Where(employeebankaccount.TenantID(p.TenantID),
			employeebankaccount.EmployeeIDIn(chunk...)).All(ctx)
		if err != nil {
			return fmt.Errorf("payroll: bank accounts: %w", err)
		}
		for _, a := range rows {
			delete(pre.byBank, a.EmployeeID)
		}
	}
	first := firstOfMonth(p.Period)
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
		if sum := elsewhere[e.ID]; sum.IsPositive() {
			rep.check(e, IssuePaidElsewhere, fmt.Sprintf("Payments of %s for this month are already recorded under Casual Payments or Consultants. Make sure the same work is not paid twice.", sum.StringFixed(2)))
		}
	}
	return s.oldPayslips(ctx, p, paid, rep)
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
