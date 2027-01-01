// Package payroll runs payroll generation (using payrollengine) and persists payslips,
// all tenant-isolated. Recoverable persistence is a separate atomic step from calc.
package payroll

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancededuction"
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeprojectallocation"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/salarydetails"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// errPayslipLocked marks a payslip a re-run must not change: it is posted for payment or paid.
var errPayslipLocked = errors.New("payroll: payslip is posted for payment")

// Service generates and stores payslips.
type Service struct {
	orm       *ent.Client
	settings  *payrollsettings.Service
	publisher *events.Publisher
	log       *zap.Logger
	budgets   BudgetChecker
	approvals ApprovalEngine // run approval (payslip_approval.go)
	approved  PapersApproved // optional
}

// PapersApproved hears which papers about pay (payrollsettings.PaperPayslip and so on) were just approved
// and may go to the people they belong to. It handles its own errors.
type PapersApproved func(ctx context.Context, tenantID uuid.UUID, paper string, ids ...uuid.UUID)

// OnApproved sets who hears about approved papers.
func (s *Service) OnApproved(f PapersApproved) { s.approved = f }

func (s *Service) tellApproved(ctx context.Context, tenantID uuid.UUID, paper string, ids ...uuid.UUID) {
	if s.approved != nil && len(ids) > 0 {
		s.approved(ctx, tenantID, paper, ids...)
	}
}

func NewService(orm *ent.Client, settings *payrollsettings.Service) *Service {
	return &Service{orm: orm, settings: settings}
}

// WithPublisher wires the outbox event publisher so claim approval can emit
// erp.expense_claim.approved for treasury to post the reimbursement to the GL. Returns the
// service for chaining; optional (nil publisher = no event, approval still works).
func (s *Service) WithPublisher(p *events.Publisher) *Service {
	s.publisher = p
	return s
}

// paySettings are the payroll settings; a service built without them reads the company's own rows.
func (s *Service) paySettings() *payrollsettings.Service {
	if s.settings != nil {
		return s.settings
	}
	return payrollsettings.NewService(s.orm, uuid.Nil)
}

// RunParams controls a payroll run.
type RunParams struct {
	TenantID        uuid.UUID
	OutletID        uuid.UUID // uuid.Nil = all outlets
	DepartmentID    uuid.UUID // uuid.Nil = all departments
	RegionID        uuid.UUID // uuid.Nil = all regions
	ProjectID       uuid.UUID // uuid.Nil = all projects (else: only employees allocated to it)
	Period          time.Time // first of month
	EmployeeIDs     []uuid.UUID
	EmploymentType  string // one of EmploymentTypes; "" = everybody
	RecoverAdvances bool
	CreatedBy       uuid.UUID
	Persist         bool // true = generate (write payslips); false = preview only
	// FinalPayDraft previews the last payslip of a leaver with a final pay HR has not confirmed.
	// It is ignored when payslips are written.
	FinalPayDraft *finalpay.Statement
	// OnProgress, when set, is called with (0, total) before the first employee and after each
	// one, so a background run can report progress.
	OnProgress func(done, total int)
}

// LineResult pairs an employee with their engine output.
type LineResult struct {
	EmployeeID     uuid.UUID                   `json:"employee_id"`
	EmployeeName   string                      `json:"employee_name"`
	EmployeeNumber string                      `json:"employee_number,omitempty"`
	Result         payrollengine.PayslipResult `json:"result"`
	PayslipID      *uuid.UUID                  `json:"payslip_id,omitempty"`
	// PayType is staff, casual or consultant; EmploymentType is the type in the HR details.
	PayType        string `json:"pay_type"`
	EmploymentType string `json:"employment_type,omitempty"`
	// What came off the net pay for each.
	Loans           decimal.Decimal `json:"loans"`
	Advances        decimal.Decimal `json:"advances"`
	LossDamages     decimal.Decimal `json:"losses_damages"`
	StaffPurchases  decimal.Decimal `json:"staff_purchases"`
	WithholdingTax  decimal.Decimal `json:"withholding_tax"`
	OtherDeductions decimal.Decimal `json:"other_deductions"`
	// Lines are the itemised payslip lines of the result, on a preview (a run stores them instead).
	Lines []ComposedLine `json:"-"`
}

// PreviewItem is one amount on a person's pay as the preview shows it. Column groups the same kind of
// item across people: every staff purchase is in one column, whatever was bought.
type PreviewItem struct {
	Section string          `json:"section"`
	Code    string          `json:"code"`
	Column  string          `json:"column"`
	Label   string          `json:"label"`
	Amount  decimal.Decimal `json:"amount"`
}

// itemColumns names the columns of items that carry a reason or a rate in their own label.
var itemColumns = map[string]string{
	"basic": "Basic Pay", "advance": "Salary Advance", "loss_damage": "Losses & Damages", "staff_purchase": "Staff Purchases",
	CodeWithholdingTax: "Withholding Tax", "attendance_deduction": "Unpaid Time", claimEarningCode: "Expense Claims",
}

// ItemColumn is the column a payslip line belongs to on the preview and the muster roll, where the same
// kind of item of different people stands in one column.
func ItemColumn(code, label string) string {
	if column := itemColumns[code]; column != "" {
		return column
	}
	return label
}

// Items lists everything that makes up the pay, in payslip order. They are the lines the payslip gets,
// so the preview and the payslip cannot differ.
func (l LineResult) Items() []PreviewItem {
	out := make([]PreviewItem, 0, len(l.Lines))
	for _, ln := range l.Lines {
		amount := ln.Cash
		if ln.Section == secEmployer {
			amount = ln.Employer
		}
		if amount.IsZero() {
			continue
		}
		out = append(out, PreviewItem{Section: ln.Section, Code: ln.Code, Column: ItemColumn(ln.Code, ln.Label), Label: ln.Label, Amount: amount.Round(2)})
	}
	return out
}

// Run is RunAll without the report on who was left out.
func (s *Service) Run(ctx context.Context, p RunParams) ([]LineResult, error) {
	rep, err := s.RunAll(ctx, p)
	if err != nil {
		return nil, err
	}
	return rep.Lines, nil
}

// RunAll computes (and optionally persists) payslips for the matching employees and reports what HR
// should look at. One person's missing details never stop the others: the person is left out and
// named in the report. The run itself fails only for what concerns everybody. It builds the
// tenant-scoped engine config ONCE and fails loud if a required statutory formula is missing,
// before any payslip is written.
func (s *Service) RunAll(ctx context.Context, p RunParams) (*RunReport, error) {
	cfg, err := s.settings.BuildEngineConfig(ctx, p.TenantID, p.Period, p.RecoverAdvances)
	if err != nil {
		return nil, fmt.Errorf("payroll: config: %w", err)
	}
	if cfg.Income == nil && !cfg.Disabled[payrollengine.CompPAYE] {
		return nil, fmt.Errorf("payroll: %w: income/PAYE", payrollengine.ErrFormulaNotConfigured)
	}

	rep := &RunReport{Issues: []RunIssue{}}
	emps, jobs, err := s.selectEmployees(ctx, p, rep)
	if err != nil {
		return nil, err
	}
	// Everything the engine input needs, and the month's approved attendance deductions, are
	// loaded once for the whole run rather than per employee.
	pre, err := s.loadRunInputs(ctx, p.TenantID, emps, p.Period)
	if err != nil {
		return nil, fmt.Errorf("payroll: load inputs: %w", err)
	}
	pre.employment = jobs
	for _, job := range jobs {
		if payTypeOf(job.kind) == PayTypeConsultant {
			rates, rerr := s.GetWHTRates(ctx, p.TenantID)
			if rerr != nil {
				return nil, rerr
			}
			pre.wht = &rates
			break
		}
	}
	// Which levies each earning counts for this month (no rules: the old single gross base).
	if s.settings != nil {
		if pre.levy, err = s.settings.LevyResolver(ctx, p.TenantID, p.Period); err != nil {
			return nil, fmt.Errorf("payroll: levy bases: %w", err)
		}
	}
	// Absence, unpaid leave and half days come off by themselves (attendance_pay.go); late arrivals,
	// and absence at a company with a fixed pay, once HR approved them.
	pay, err := s.attendanceOfRun(ctx, p, emps, jobs)
	if err != nil {
		return nil, err
	}
	approved, err := s.approvedAttendanceDeductions(ctx, p.TenantID, p.Period)
	if err != nil {
		return nil, fmt.Errorf("payroll: attendance deductions: %w", err)
	}
	// Overtime, holiday work and approved piece output are paid as taxable cash earnings.
	earnings, err := s.loadAttendanceEarnings(ctx, p, emps)
	if err != nil {
		return nil, fmt.Errorf("payroll: attendance earnings: %w", err)
	}
	// Approved taxable expense claims are paid through the payslip as taxable earnings.
	claims, err := s.loadPayrollClaims(ctx, p.TenantID, p.Period, emps)
	if err != nil {
		return nil, err
	}
	if p.Persist {
		if err := s.withdrawApproval(ctx, p, emps); err != nil {
			return nil, err
		}
	}
	progress := func(done int) {
		if p.OnProgress != nil {
			p.OnProgress(done, len(emps))
		}
	}

	out := make([]LineResult, 0, len(emps))
	for i, emp := range emps {
		progress(i)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		job := jobs[emp.ID]
		payType := payTypeOf(job.kind)
		in, items, ierr := s.buildEmployeeInput(p, emp, pre)
		if errors.Is(ierr, errNoSalary) {
			rep.leaveOut(emp, IssueNoSalary, noSalaryMessage(payType))
			continue
		}
		if ierr != nil {
			return nil, fmt.Errorf("payroll: employee %s: %w", emp.ID, ierr)
		}
		if pay.blocked(emp.ID) {
			rep.leaveOut(emp, IssueEmptyDays, pay.emptyMessage(emp.ID))
			continue
		}
		items.Attendance = pay.unpaidTime(emp.ID, job, items.MonthlySalary)
		for _, d := range approved[emp.ID] {
			if d.Kind == attendancededuction.KindAbsence && pay.follows() {
				continue // already in the days above
			}
			items.Attendance = append(items.Attendance, LabeledAmount{Label: attendanceLabel(d), Amount: d.Amount})
			items.AttendanceIDs = append(items.AttendanceIDs, d.ID)
		}
		for _, a := range items.Attendance {
			in.UnpaidTime = in.UnpaidTime.Add(a.Amount)
		}
		earnings.apply(emp.ID, &in, &items)
		applyClaims(claims[emp.ID], cfg.PerDiemDailyExempt, &in, &items)
		// Overtime, holiday work, piece pay, taxable claims and the final pay taxed with the month
		// are taxable cash earnings.
		for _, e := range items.Earnings {
			countEarning(&in, pre.levy.Flags(e.Code, "taxable"), e.Amount, true, true)
		}
		in.PensionablePay = pensionableFor(p.Period, in.PensionablePay)
		in.NSSFInPensionLimit = !p.Period.Before(NSSFInPensionLimitFrom)
		if nothingToPay(in, items) {
			rep.leaveOut(emp, IssueNoSalary, noSalaryMessage(payType))
			continue
		}
		if payType == PayTypeConsultant && pre.wht != nil {
			applyWithholdingTax(*pre.wht, emp, &in, &items)
		}
		empCfg := pre.configFor(cfg, emp.ID, payType)
		empCfg.RecoverAdvances = cfg.RecoverAdvances || items.LastPayslip
		res, cerr := payrollengine.Compute(empCfg, in)
		if errors.Is(cerr, payrollengine.ErrFormulaNotConfigured) {
			return nil, fmt.Errorf("payroll: %w", cerr) // concerns everybody on the run
		}
		if cerr != nil {
			rep.leaveOut(emp, IssueNotComputed, "The pay could not be worked out: "+cerr.Error())
			continue
		}
		// The payslip lines and the frozen recoveries carry what the deduction limits let through.
		capRecoveries(in, res, &items)
		line := LineResult{EmployeeID: emp.ID, EmployeeName: people.FullName(emp),
			EmployeeNumber: text(emp.EmployeeNumber), Result: res, PayType: payType, EmploymentType: job.kind}
		line.sumDeductions(res, items)
		if msg := pay.emptyMessage(emp.ID); msg != "" {
			rep.check(emp, IssueEmptyDays, msg)
		}
		if msg := pay.reviewMessage(emp.ID); msg != "" {
			rep.check(emp, IssueAttendance, msg)
		}
		rep.review(emp, line, pre)
		rep.reviewItems(emp, items, res, pre)
		if !p.Persist {
			line.Lines = composeLines(in.GrossPay, res, items)
		}
		if p.Persist {
			id, perr := s.persistPayslip(ctx, p, emp, payType, res)
			if errors.Is(perr, errPayslipLocked) {
				// Posted or paid: leave the payslip and its lines as they are.
				line.PayslipID = &id
				out = append(out, line)
				continue
			}
			if perr != nil {
				return nil, fmt.Errorf("payroll: persist %s: %w", emp.ID, perr)
			}
			line.PayslipID = &id
			// Itemised payslip lines (best-effort, additive): power the rich payslip PDF,
			// Muster Roll, Payroll Summary and P9. Failure must not abort the run.
			if lerr := s.writePayslipLines(ctx, p.TenantID, id, in.GrossPay, res, items); lerr != nil {
				return nil, fmt.Errorf("payroll: payslip lines %s: %w", emp.ID, lerr)
			}
			// Freeze this period's per-recoverable recoveries so disburse can write them back
			// to each loan/advance/loss-damage/staff-purchase exactly once.
			if rerr := s.writeRecoveryLines(ctx, p.TenantID, id, emp.ID, items.Recoveries); rerr != nil {
				return nil, fmt.Errorf("payroll: recovery lines %s: %w", emp.ID, rerr)
			}
			if aerr := s.markAttendanceApplied(ctx, p.TenantID, id, items.AttendanceIDs); aerr != nil {
				return nil, fmt.Errorf("payroll: attendance deductions %s: %w", emp.ID, aerr)
			}
			if perr := s.markPieceOutputsPaid(ctx, p.TenantID, id, items.PieceOutputIDs); perr != nil {
				return nil, fmt.Errorf("payroll: piece output %s: %w", emp.ID, perr)
			}
			if cerr := s.linkClaimsToPayslip(ctx, p.TenantID, id, p.Period, items.ClaimIDs); cerr != nil {
				return nil, fmt.Errorf("payroll: expense claims %s: %w", emp.ID, cerr)
			}
			if xerr := s.markFinalPayPaid(ctx, job.final, id); xerr != nil {
				return nil, fmt.Errorf("payroll: final pay %s: %w", emp.ID, xerr)
			}
		}
		out = append(out, line)
	}
	progress(len(emps))
	rep.Lines = out
	if p.Persist {
		if err := s.dropLeftBehind(ctx, p, out); err != nil {
			return nil, err
		}
	}
	if err := s.reviewRun(ctx, p, emps, pre, rep); err != nil {
		return nil, err
	}
	rep.sort()
	return rep, nil
}

// selectEmployees finds who is on the run and how much of the month each was employed: staff, casual
// workers and consultants, and people who left but worked in the month or have a confirmed final pay
// to be paid. It notes in rep who should be on it and is not.
func (s *Service) selectEmployees(ctx context.Context, p RunParams, rep *RunReport) ([]*ent.Employee, map[uuid.UUID]employment, error) {
	exits, err := s.loadExits(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	onStaff := employee.Terminated(false)
	if leavers := exits.onPayroll(p.Period); len(leavers) > 0 {
		onStaff = employee.Or(onStaff, employee.IDIn(leavers...))
	}
	q := s.orm.Employee.Query().Where(
		employee.TenantID(p.TenantID),
		employee.Deleted(false),
		onStaff,
	)
	if p.OutletID != uuid.Nil {
		q = q.Where(employee.OutletID(p.OutletID))
	}
	if len(p.EmployeeIDs) > 0 {
		q = q.Where(employee.IDIn(p.EmployeeIDs...))
	}
	// Department / Region live on hr_details — restrict to the matching employees.
	if p.DepartmentID != uuid.Nil || p.RegionID != uuid.Nil {
		hq := s.orm.HRDetails.Query().Where(hrdetails.TenantID(p.TenantID))
		if p.DepartmentID != uuid.Nil {
			hq = hq.Where(hrdetails.DepartmentID(p.DepartmentID))
		}
		if p.RegionID != uuid.Nil {
			hq = hq.Where(hrdetails.RegionID(p.RegionID))
		}
		hrs, err := hq.All(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("payroll: filter dept/region: %w", err)
		}
		ids := make([]uuid.UUID, len(hrs))
		for i, h := range hrs {
			ids[i] = h.EmployeeID
		}
		q = q.Where(employee.IDIn(ids...))
	}
	// Project filter — only employees with an ACTIVE allocation to the project for the period.
	if p.ProjectID != uuid.Nil {
		allocs, err := s.orm.EmployeeProjectAllocation.Query().
			Where(
				employeeprojectallocation.TenantID(p.TenantID),
				employeeprojectallocation.ProjectID(p.ProjectID),
				employeeprojectallocation.IsActive(true),
			).All(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("payroll: filter project: %w", err)
		}
		ids := make([]uuid.UUID, len(allocs))
		for i, a := range allocs {
			ids[i] = a.EmployeeID
		}
		q = q.Where(employee.IDIn(ids...))
	}
	candidates, err := q.Order(ent.Asc(employee.FieldFirstName), ent.Asc(employee.FieldLastName)).All(ctx)
	if err != nil || len(candidates) == 0 {
		return candidates, nil, err
	}
	if candidates, err = s.withoutUnpaidOfficers(ctx, p, candidates); err != nil || len(candidates) == 0 {
		return candidates, nil, err
	}
	return s.gateByContractAndType(ctx, p, candidates, exits, rep)
}

// withoutUnpaidOfficers leaves out the directors and shareholders who are paid outside payroll (see
// employees.OfficerOnPayroll). That is how the company set it up, so the report does not mention it.
func (s *Service) withoutUnpaidOfficers(ctx context.Context, p RunParams, candidates []*ent.Employee) ([]*ent.Employee, error) {
	var officers []uuid.UUID
	for _, e := range candidates {
		if e.IsDirector || e.IsShareholder {
			officers = append(officers, e.ID)
		}
	}
	if len(officers) == 0 {
		return candidates, nil
	}
	rows, err := s.orm.SalaryDetails.Query().Where(salarydetails.TenantID(p.TenantID),
		salarydetails.EmployeeIDIn(officers...), salarydetails.IsActive(true)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("payroll: directors' salaries: %w", err)
	}
	salaries := map[uuid.UUID][]*ent.SalaryDetails{}
	for _, r := range rows {
		salaries[r.EmployeeID] = append(salaries[r.EmployeeID], r)
	}
	kept := candidates[:0]
	for _, e := range candidates {
		sal := employees.SalaryInForce(salaries[e.ID], employees.MonthEnd(p.Period))
		if employees.OfficerOnPayroll(e, sal != nil && sal.MonthlySalary.IsPositive()) {
			kept = append(kept, e)
		}
	}
	return kept, nil
}

// gateByContractAndType applies the payroll-eligibility rules: permanent (or unspecified) employees,
// casual workers and consultants are on the run; fixed-term "contract" employees only when an ACTIVE
// contract covers a part of the month. A person with an exit does not need the contract, which ends
// with the exit. Nobody is paid for a month before they joined or after they left.
func (s *Service) gateByContractAndType(ctx context.Context, p RunParams, candidates []*ent.Employee, exits runExits, rep *RunReport) ([]*ent.Employee, map[uuid.UUID]employment, error) {
	ids := make([]uuid.UUID, len(candidates))
	for i, e := range candidates {
		ids[i] = e.ID
	}
	partMonth, err := s.partMonthRule(ctx, p.TenantID)
	if err != nil {
		return nil, nil, err
	}
	// Employment type and joining date per employee (from hr_details).
	etype := map[uuid.UUID]string{}
	joined := map[uuid.UUID]*time.Time{}
	hrs, err := s.orm.HRDetails.Query().
		Where(hrdetails.TenantID(p.TenantID), hrdetails.EmployeeIDIn(ids...)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, h := range hrs {
		etype[h.EmployeeID] = strings.ToLower(strings.TrimSpace(h.EmploymentType))
		joined[h.EmployeeID] = h.DateJoined
	}
	// Employees with an active contract covering the period.
	activeContract := map[uuid.UUID]bool{}
	cons, err := s.orm.Contract.Query().
		Where(contract.TenantID(p.TenantID), contract.EmployeeIDIn(ids...), contract.Status("active")).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range cons {
		if contractCovers(c, p.Period) {
			activeContract[c.EmployeeID] = true
		}
	}

	out := make([]*ent.Employee, 0, len(candidates))
	jobs := make(map[uuid.UUID]employment, len(candidates))
	for _, e := range candidates {
		job, employed := exits.employmentIn(e, joined[e.ID], p.Period, partMonth)
		if !employed || !ofType(p.EmploymentType, etype[e.ID]) {
			continue
		}
		if etype[e.ID] == "contract" && !activeContract[e.ID] && exits[e.ID] == nil {
			rep.leaveOut(e, IssueNoContract, "Employed on contract, but no active contract covers this month. Add or renew the contract, or change the employment type.")
			continue
		}
		job.kind = etype[e.ID]
		out = append(out, e)
		jobs[e.ID] = job
	}
	return out, jobs, nil
}

// contractCovers reports whether an active contract covers any part of the payroll month (an open
// start or end covers it). A person who starts in the middle of the month is on that month's run.
func contractCovers(c *ent.Contract, period time.Time) bool {
	if c.StartDate != nil && c.StartDate.After(employees.MonthEnd(period)) {
		return false
	}
	if c.EndDate != nil && c.EndDate.Before(firstOfMonth(period)) {
		return false
	}
	return true
}

// recovered returns the amount actually recovered this period: min(installment, outstanding),
// or zero when either is non-positive (what the engine wants to recover before the deduction
// limits; the engine's *Applied amounts are what is actually taken).
func recovered(installment, outstanding decimal.Decimal) decimal.Decimal {
	if installment.LessThanOrEqual(decimal.Zero) || outstanding.LessThanOrEqual(decimal.Zero) {
		return decimal.Zero
	}
	if installment.LessThan(outstanding) {
		return installment
	}
	return outstanding
}

// persistPayslip upserts the payslip for (employee, period) and writes the engine output.
func (s *Service) persistPayslip(ctx context.Context, p RunParams, emp *ent.Employee, payType string, res payrollengine.PayslipResult) (uuid.UUID, error) {
	existing, err := s.orm.Payslip.Query().
		Where(
			payslip.TenantID(p.TenantID),
			payslip.EmployeeID(emp.ID),
			payslip.PaymentPeriod(p.Period),
			payslip.DeleteStatus(false),
		).First(ctx)

	if ent.IsNotFound(err) {
		c := s.orm.Payslip.Create().
			SetTenantID(p.TenantID).
			SetEmployeeID(emp.ID).
			SetPaymentPeriod(p.Period).
			SetPayType(payType).
			SetPayrollStatus("complete").
			SetApprovalStatus("draft").
			SetGrossPay(res.GrossPay).
			SetTaxablePay(res.TaxablePay).
			SetPaye(res.PAYE).
			SetTaxRelief(res.PersonalRelief.Add(res.InsuranceRelief)).
			SetReliefs(res.PersonalRelief.Add(res.InsuranceRelief)).
			SetInsuranceRelief(res.InsuranceRelief).
			SetPensionDeduction(res.PensionDeduction).
			SetMortgageDeduction(res.MortgageDeduction).
			SetDisabilityExemption(res.DisabilityExemption).
			SetGrossPayAfterTax(res.GrossPayAfterTax).
			SetShifOrNhifContribution(res.SHIFOrNHIF).
			SetHousingLevy(res.HousingLevy).
			SetNssfEmployeeTier1(res.NSSFEmployeeTier1).
			SetNssfEmployeeTier2(res.NSSFEmployeeTier2).
			SetNssfEmployerContribution(res.NSSFEmployer).
			SetDeductionsBeforeTax(res.DeductionsBeforeTax).
			SetDeductionsAfterTax(res.DeductionsAfterTax).
			SetDeductionsAfterPaye(res.DeductionsAfterPAYE).
			SetDeductionsFinal(res.DeductionsFinal).
			SetNetPay(res.NetPay)
		if emp.OutletID != nil {
			c = c.SetOutletID(*emp.OutletID)
		}
		if p.CreatedBy != uuid.Nil {
			c = c.SetCreatedBy(p.CreatedBy)
		}
		row, cerr := c.Save(ctx)
		if cerr != nil {
			return uuid.Nil, cerr
		}
		return row.ID, nil
	}
	if err != nil {
		return uuid.Nil, err
	}
	// A payslip posted for payment or paid keeps its figures; corrections go through a reversal
	// or the next run.
	if existing.Published || (existing.BatchRef != nil && existing.ApprovalStatus == "approved") {
		return existing.ID, errPayslipLocked
	}

	// New figures need a new approval, and whoever ran them prepared them.
	u := existing.Update()
	if p.CreatedBy != uuid.Nil {
		u = u.SetCreatedBy(p.CreatedBy)
	}
	row, uerr := u.
		SetPayType(payType).
		SetApprovalStatus("draft").
		SetPayrollStatus("complete").
		SetGrossPay(res.GrossPay).
		SetTaxablePay(res.TaxablePay).
		SetPaye(res.PAYE).
		SetTaxRelief(res.PersonalRelief.Add(res.InsuranceRelief)).
		SetReliefs(res.PersonalRelief.Add(res.InsuranceRelief)).
		SetInsuranceRelief(res.InsuranceRelief).
		SetPensionDeduction(res.PensionDeduction).
		SetMortgageDeduction(res.MortgageDeduction).
		SetDisabilityExemption(res.DisabilityExemption).
		SetGrossPayAfterTax(res.GrossPayAfterTax).
		SetShifOrNhifContribution(res.SHIFOrNHIF).
		SetHousingLevy(res.HousingLevy).
		SetNssfEmployeeTier1(res.NSSFEmployeeTier1).
		SetNssfEmployeeTier2(res.NSSFEmployeeTier2).
		SetNssfEmployerContribution(res.NSSFEmployer).
		SetDeductionsBeforeTax(res.DeductionsBeforeTax).
		SetDeductionsAfterTax(res.DeductionsAfterTax).
		SetDeductionsAfterPaye(res.DeductionsAfterPAYE).
		SetDeductionsFinal(res.DeductionsFinal).
		SetNetPay(res.NetPay).
		Save(ctx)
	if uerr != nil {
		return uuid.Nil, uerr
	}
	return row.ID, nil
}

// dateActive reports whether something with these dates applies in the period's month (nil bounds are
// open). Any day of the month counts: a loan effective on the 15th is on that month's payslip.
func dateActive(start, end *time.Time, period time.Time) bool {
	if start != nil && start.After(employees.MonthEnd(period)) {
		return false
	}
	if end != nil && period.After(*end) {
		return false
	}
	return true
}
