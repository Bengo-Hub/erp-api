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
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebenefit"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeloan"
	"github.com/Bengo-Hub/erp-api/internal/ent/loantype"
	"github.com/Bengo-Hub/erp-api/internal/ent/lossanddamage"
	"github.com/Bengo-Hub/erp-api/internal/ent/repayoption"
	"github.com/Bengo-Hub/erp-api/internal/ent/salarydetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/loans"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/staffpurchase"
)

// runChunk bounds each IN (...) list so a large payroll never builds an oversized query.
const runChunk = 1000

// runInputs is everything buildEmployeeInput reads, loaded once per run: a fixed handful of
// grouped reads per 1000 employees instead of seven or more queries per employee.
type runInputs struct {
	salaries       map[uuid.UUID][]*ent.SalaryDetails
	loans          map[uuid.UUID][]*ent.EmployeeLoan
	advances       map[uuid.UUID][]*ent.Advance
	lossDamages    map[uuid.UUID][]*ent.LossAndDamage
	staffPurchases map[uuid.UUID][]*ent.StaffPurchaseDeduction
	benefits       map[uuid.UUID][]*ent.EmployeeBenefit
	installments   map[uuid.UUID]decimal.Decimal // repay option id -> per-period installment
	// waiting holds the advances and losses nobody has approved yet. They come off no pay; the
	// report names them (run_report.go).
	waiting map[uuid.UUID][]waitingItem
	titles  map[uuid.UUID]string // payroll component id -> title the tenant sees
	// inactive marks components the tenant has switched off (an opt-in catalogue item it never
	// enabled, or its own component deactivated): benefits, earnings and deductions assigned on
	// them are not applied.
	inactive map[uuid.UUID]bool
	// components is every assigned component as the tenant sees it (category, taxability, phase,
	// default amount or rate).
	components map[uuid.UUID]payrollsettings.ResolvedComponent
	// gratuity holds contract and pay history for employees with a gratuity earning (nil when none).
	gratuity map[uuid.UUID]*gratuityHistory
	// levy answers which levies each earning counts for this run's month (nil: the defaults).
	levy *payrollsettings.LevyResolver
	// limits are the Employment Act s.19 deduction limits in force; their ByLaw list marks the
	// assigned deductions a law or court order requires.
	limits payrollsettings.DeductionLimits
	// employment is how much of the month each person was employed and whose final pay is due
	// (a missing entry is a full month).
	employment map[uuid.UUID]employment
	// loanTypes names each loan type, for the payslip line of a loan.
	loanTypes map[uuid.UUID]string
	// statutory is what HR set for one person on the statutory items: employee, engine component, on
	// or off. An item that is not listed follows the person's pay type (run_people.go).
	statutory map[uuid.UUID]map[string]bool
	// wht is the withholding tax on consultancy fees (nil until a consultant is on the run).
	wht *WHTRates
	// period is the run's month, and byBank the people paid by bank transfer (run_report.go).
	period time.Time
	byBank map[uuid.UUID]bool
}

// loadRunInputs reads salaries, active recoverables, the items given to each employee and to
// everyone, repay options and component titles for the run's employees and month.
func (s *Service) loadRunInputs(ctx context.Context, tenantID uuid.UUID, emps []*ent.Employee, period time.Time) (*runInputs, error) {
	in := &runInputs{
		period:         period,
		byBank:         map[uuid.UUID]bool{},
		loanTypes:      map[uuid.UUID]string{},
		statutory:      map[uuid.UUID]map[string]bool{},
		salaries:       map[uuid.UUID][]*ent.SalaryDetails{},
		loans:          map[uuid.UUID][]*ent.EmployeeLoan{},
		advances:       map[uuid.UUID][]*ent.Advance{},
		lossDamages:    map[uuid.UUID][]*ent.LossAndDamage{},
		staffPurchases: map[uuid.UUID][]*ent.StaffPurchaseDeduction{},
		benefits:       map[uuid.UUID][]*ent.EmployeeBenefit{},
		installments:   map[uuid.UUID]decimal.Decimal{},
		waiting:        map[uuid.UUID][]waitingItem{},
		titles:         map[uuid.UUID]string{},
		inactive:       map[uuid.UUID]bool{},
		components:     map[uuid.UUID]payrollsettings.ResolvedComponent{},
	}
	repayIDs := map[uuid.UUID]bool{}
	componentIDs := map[uuid.UUID]bool{}
	loanTypeIDs := map[uuid.UUID]bool{}
	for start := 0; start < len(emps); start += runChunk {
		end := min(start+runChunk, len(emps))
		ids := make([]uuid.UUID, 0, end-start)
		for _, e := range emps[start:end] {
			ids = append(ids, e.ID)
		}

		// Every active salary row: the run pays from the one in force for its month
		// (employees.SalaryInForce), so a scheduled raise starts in its month.
		sals, err := s.orm.SalaryDetails.Query().
			Where(salarydetails.TenantID(tenantID), salarydetails.EmployeeIDIn(ids...), salarydetails.IsActive(true)).
			Order(ent.Desc(salarydetails.FieldCreatedAt)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("salaries: %w", err)
		}
		for _, sd := range sals {
			in.salaries[sd.EmployeeID] = append(in.salaries[sd.EmployeeID], sd)
		}

		owed, err := s.orm.EmployeeLoan.Query().
			Where(employeeloan.TenantID(tenantID), employeeloan.EmployeeIDIn(ids...), employeeloan.IsActive(true)).
			Order(ent.Asc(employeeloan.FieldCreatedAt)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("loans: %w", err)
		}
		for _, l := range owed {
			in.loans[l.EmployeeID] = append(in.loans[l.EmployeeID], l)
			if l.LoanTypeID != nil {
				loanTypeIDs[*l.LoanTypeID] = true
			}
		}

		advs, err := s.orm.Advance.Query().
			Where(advance.TenantID(tenantID), advance.EmployeeIDIn(ids...), advance.IsActive(true)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("advances: %w", err)
		}
		for _, a := range advs {
			if !a.Approved {
				in.wait(a.EmployeeID, a.IssueDate, withReason("Salary Advance", a.Metadata["reason"]), a.AmountIssued.Sub(a.AmountRepaid))
				continue
			}
			in.advances[a.EmployeeID] = append(in.advances[a.EmployeeID], a)
			if a.RepayOptionID != nil {
				repayIDs[*a.RepayOptionID] = true
			}
		}

		lds, err := s.orm.LossAndDamage.Query().
			Where(lossanddamage.TenantID(tenantID), lossanddamage.EmployeeIDIn(ids...), lossanddamage.IsActive(true)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("loss and damage: %w", err)
		}
		for _, ld := range lds {
			if !ld.Approved {
				in.wait(ld.EmployeeID, ld.IssueDate, withReason("Loss & Damage", text(ld.Description)), ld.DamageAmount.Sub(ld.AmountRepaid))
				continue
			}
			in.lossDamages[ld.EmployeeID] = append(in.lossDamages[ld.EmployeeID], ld)
			if ld.RepayOptionID != nil {
				repayIDs[*ld.RepayOptionID] = true
			}
		}

		sps, err := s.orm.StaffPurchaseDeduction.Query().
			Where(staffpurchasededuction.TenantID(tenantID), staffpurchasededuction.EmployeeIDIn(ids...), staffpurchasededuction.IsActive(true)).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("staff purchases: %w", err)
		}
		for _, sp := range sps {
			in.staffPurchases[sp.EmployeeID] = append(in.staffPurchases[sp.EmployeeID], sp)
		}

		// Every assignment: non-cash benefits, and earnings and deductions given to the employee
		// from the components the tenant switched on. Which is which comes from the component's
		// category below. A row that is switched off matters too: it leaves the person out of an
		// item everybody gets, or switches a statutory item off for them (settleItems).
		bens, err := s.orm.EmployeeBenefit.Query().
			Where(employeebenefit.TenantID(tenantID), employeebenefit.EmployeeIDIn(ids...)).
			Order(ent.Asc(employeebenefit.FieldCreatedAt)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("benefits: %w", err)
		}
		for _, b := range bens {
			in.benefits[b.EmployeeID] = append(in.benefits[b.EmployeeID], b)
			if b.ComponentID != nil {
				componentIDs[*b.ComponentID] = true
			}
		}
	}

	// Installment per repay option: amount / number of installments (zero when unset).
	for _, chunk := range chunkIDs(repayIDs) {
		opts, err := s.orm.RepayOption.Query().Where(repayoption.TenantID(tenantID), repayoption.IDIn(chunk...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("repay options: %w", err)
		}
		for _, ro := range opts {
			if ro.NoOfInstallments > 0 {
				in.installments[ro.ID] = ro.Amount.DivRound(decimal.NewFromInt(int64(ro.NoOfInstallments)), 4)
			}
		}
	}
	// Components resolve through the shared payroll settings resolver (the tenant's own
	// components and the platform catalogue with the tenant's choices applied).
	resolver := s.settings
	if resolver == nil {
		resolver = payrollsettings.NewService(s.orm, uuid.Nil)
	}
	for _, chunk := range chunkIDs(componentIDs) {
		rows, err := resolver.ComponentsByID(ctx, tenantID, chunk)
		if err != nil {
			return nil, fmt.Errorf("payroll components: %w", err)
		}
		for id, c := range rows {
			in.titles[id] = c.Title
			in.components[id] = c
			if !c.Active || !c.InForce(period) {
				in.inactive[id] = true
			}
		}
	}
	everyone, err := resolver.CompanyWide(ctx, tenantID, period)
	if err != nil {
		return nil, fmt.Errorf("company-wide components: %w", err)
	}
	for _, c := range everyone {
		in.titles[c.Component.ID], in.components[c.Component.ID] = c.Title, c
	}
	for _, e := range emps {
		in.settleItems(e, everyone, period)
	}
	for _, chunk := range chunkIDs(loanTypeIDs) {
		types, err := s.orm.LoanType.Query().Where(loantype.IDIn(chunk...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("loan types: %w", err)
		}
		for _, t := range types {
			in.loanTypes[t.ID] = t.Title
		}
	}
	if err := s.loadGratuityHistory(ctx, tenantID, in); err != nil {
		return nil, err
	}
	limits, err := resolver.DeductionLimitsFor(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("deduction limits: %w", err)
	}
	in.limits = limits
	return in, nil
}

func chunkIDs(set map[uuid.UUID]bool) [][]uuid.UUID {
	var out [][]uuid.UUID
	cur := make([]uuid.UUID, 0, min(len(set), runChunk))
	for id := range set {
		cur = append(cur, id)
		if len(cur) == runChunk {
			out = append(out, cur)
			cur = make([]uuid.UUID, 0, runChunk)
		}
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// installment is what a month takes of an advance or a loss: the installment of its repayment plan, or
// everything still owed when it has none. A record without a plan is one deduction in full, which is
// also what the lists show for it.
func (in *runInputs) installment(repayOptionID *uuid.UUID, outstanding decimal.Decimal) decimal.Decimal {
	if repayOptionID != nil {
		if per := in.installments[*repayOptionID]; per.IsPositive() {
			return per
		}
	}
	return outstanding
}

// waitingItem is an advance or a loss that still needs an approval.
type waitingItem struct {
	label  string
	amount decimal.Decimal
}

// wait notes a record nobody has approved yet, when it belongs to the run's month or an earlier one.
func (in *runInputs) wait(employeeID uuid.UUID, issued *time.Time, label string, amount decimal.Decimal) {
	if amount.IsPositive() && (issued == nil || !issued.After(employees.MonthEnd(in.period))) {
		in.waiting[employeeID] = append(in.waiting[employeeID], waitingItem{label, amount})
	}
}

// withReason names a deduction on the payslip with what it is for, when that was written down.
func withReason(label string, reason any) string {
	text, _ := reason.(string)
	if text = strings.TrimSpace(text); text == "" {
		return label
	}
	return label + ": " + text
}

// buildEmployeeInput maps an employee's salary and active, effective-dated recoverables and
// benefits (preloaded for the run) to the pure engine input. No persistence.
func (s *Service) buildEmployeeInput(p RunParams, emp *ent.Employee, pre *runInputs) (payrollengine.EmployeeInput, EmployeeItemized, error) {
	var in payrollengine.EmployeeInput
	var items EmployeeItemized

	sal := employees.SalaryInForce(pre.salaries[emp.ID], employees.MonthEnd(p.Period))
	if sal == nil && (emp.IsDirector || emp.IsShareholder) {
		// A director HR put on the payroll may be paid by fees alone (assigned earnings).
		sal = &ent.SalaryDetails{IncomeTax: "primary"}
	}
	if sal == nil {
		return in, items, errNoSalary
	}
	// Someone who joined or left during the month is paid for the days employed (exit_pay.go).
	job := pre.employment[emp.ID]
	basic := job.share(sal.MonthlySalary)
	in.GrossPay = basic
	items.MonthlySalary = sal.MonthlySalary
	items.BasicLabel = job.basicLabel()
	items.LastPayslip = job.final != nil
	countEarning(&in, pre.levy.Flags("basic", "taxable"), basic, true, true)
	in.TaxCategory = sal.IncomeTax
	// Per-employee KRA relief inputs (actual monthly amounts; the engine applies the statutory caps).
	in.InsurancePremium = sal.InsurancePremium
	in.PensionContribution = sal.PensionContribution
	in.MortgageInterest = sal.MortgageInterest
	in.DisabilityExempt = sal.DisabilityExempt

	// The payslip with a leaver's final pay is the last one, so it recovers every balance in full,
	// whatever the instalment or start date; the deduction limits still apply.
	due := func(installment, outstanding decimal.Decimal) decimal.Decimal {
		if items.LastPayslip {
			return outstanding
		}
		return installment
	}
	// Money given or lost during the month comes off that month's pay.
	issuedBy := employees.MonthEnd(p.Period)

	// Loans: the month's installment, or what is left when that is less, for active loans in their
	// months. The payment covers the month's interest first, then the loan amount.
	for _, l := range pre.loans[emp.ID] {
		if !items.LastPayslip && !dateActive(l.StartDate, l.EndDate, p.Period) {
			continue
		}
		balance := loans.Of(l)
		install, interest := balance.Due(items.LastPayslip)
		in.Loans = append(in.Loans, payrollengine.Recoverable{Installment: install, Outstanding: balance.Owed()})
		// Fringe benefit tax compares the interest really charged with the market rate.
		if l.FringeBenefit {
			in.StaffLoans = append(in.StaffLoans, payrollengine.LoanBenefit{Outstanding: balance.PrincipalLeft(), AnnualRate: balance.AnnualRate()})
		}
		if rec := recovered(install, balance.Owed()); rec.IsPositive() {
			items.Loans = append(items.Loans, LabeledAmount{Label: pre.loanLabel(l), Amount: rec})
			items.Recoveries = append(items.Recoveries, RecoveryAlloc{Type: "loan", ID: l.ID, Amount: rec, Interest: interest})
		}
	}

	// Advances (recovered only when the run asks for it, or on a leaver's last payslip).
	for _, a := range pre.advances[emp.ID] {
		if a.IssueDate != nil && a.IssueDate.After(issuedBy) {
			continue
		}
		outstanding := a.AmountIssued.Sub(a.AmountRepaid)
		install := due(pre.installment(a.RepayOptionID, outstanding), outstanding)
		in.Advances = append(in.Advances, payrollengine.Recoverable{Installment: install, Outstanding: outstanding})
		if p.RecoverAdvances || items.LastPayslip {
			if rec := recovered(install, outstanding); rec.IsPositive() {
				items.Advances = append(items.Advances, LabeledAmount{Label: withReason("Salary Advance", a.Metadata["reason"]), Amount: rec})
				items.Recoveries = append(items.Recoveries, RecoveryAlloc{Type: "advance", ID: a.ID, Amount: rec})
			}
		}
	}

	// Loss/damages.
	for _, ld := range pre.lossDamages[emp.ID] {
		if ld.IssueDate != nil && ld.IssueDate.After(issuedBy) {
			continue
		}
		outstanding := ld.DamageAmount.Sub(ld.AmountRepaid)
		install := due(pre.installment(ld.RepayOptionID, outstanding), outstanding)
		in.LossDamages = append(in.LossDamages, payrollengine.Recoverable{Installment: install, Outstanding: outstanding})
		if rec := recovered(install, outstanding); rec.IsPositive() {
			items.LossDamages = append(items.LossDamages, LabeledAmount{Label: withReason("Loss & Damage", text(ld.Description)), Amount: rec})
			items.Recoveries = append(items.Recoveries, RecoveryAlloc{Type: "loss_damage", ID: ld.ID, Amount: rec})
		}
	}

	// Staff purchases, from the till or written down by HR, from their payroll month on.
	for _, sp := range pre.staffPurchases[emp.ID] {
		if !items.LastPayslip && staffpurchase.Month(sp).After(employees.MonthEnd(p.Period)) {
			continue
		}
		outstanding := sp.Principal.Sub(sp.AmountRecovered)
		per := sp.InstallmentAmount
		if !per.IsPositive() {
			per = outstanding // no installments agreed: the whole purchase comes off
		}
		install := due(per, outstanding)
		in.StaffPurchases = append(in.StaffPurchases, payrollengine.Recoverable{Installment: install, Outstanding: outstanding})
		if rec := recovered(install, outstanding); rec.IsPositive() {
			items.StaffPurchases = append(items.StaffPurchases, LabeledAmount{Label: staffpurchase.Label(sp), Amount: rec})
			items.Recoveries = append(items.Recoveries, RecoveryAlloc{Type: "staff_purchase", ID: sp.ID, Amount: rec})
		}
	}

	// Assigned earnings and deductions (opt-in components given to this employee).
	pre.applyAssignedComponents(p, emp.ID, basic, &in, &items)
	if job.final != nil {
		applyFinalPay(job.final, &in, &items)
	}

	// Non-cash benefits (fed to the engine as an aggregate; itemised for the payslip lines).
	total := decimal.Zero
	for _, b := range pre.benefits[emp.ID] {
		if !b.NonCash || pre.assignedPay(b) || job.notEmployed() {
			continue // cash rows are earnings or deductions (handled above) or unused legacy rows
		}
		if !dateActive(b.EffectiveDate, b.EndDate, p.Period) {
			continue
		}
		if b.ComponentID != nil && pre.inactive[*b.ComponentID] {
			continue // the tenant has this component switched off
		}
		amount := b.Amount
		if b.ComponentID != nil {
			amount = payrollsettings.Terms(b, pre.components[*b.ComponentID]).For(basic, basic)
		}
		if recurring(b, p.Period) {
			amount = job.share(amount)
		}
		total = total.Add(amount)
		if b.ComponentID != nil {
			if c, ok := pre.components[*b.ComponentID]; ok && c.Code == "meals_benefit" {
				in.MealBenefits = in.MealBenefits.Add(amount)
			}
		}
		label := "Benefit"
		if b.ComponentID != nil {
			if t, ok := pre.titles[*b.ComponentID]; ok {
				label = t
			}
		}
		items.Benefits = append(items.Benefits, LabeledAmount{
			ComponentID: b.ComponentID, Label: label, Amount: amount, Taxable: amount, NonCash: true,
		})
	}
	in.NonCashBenefits = total
	return in, items, nil
}
