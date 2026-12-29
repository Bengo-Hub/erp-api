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
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeprojectallocation"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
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

// RunParams controls a payroll run.
type RunParams struct {
	TenantID        uuid.UUID
	OutletID        uuid.UUID // uuid.Nil = all outlets
	DepartmentID    uuid.UUID // uuid.Nil = all departments
	RegionID        uuid.UUID // uuid.Nil = all regions
	ProjectID       uuid.UUID // uuid.Nil = all projects (else: only employees allocated to it)
	Period          time.Time // first of month
	EmployeeIDs     []uuid.UUID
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
	EmployeeID uuid.UUID                   `json:"employee_id"`
	Result     payrollengine.PayslipResult `json:"result"`
	PayslipID  *uuid.UUID                  `json:"payslip_id,omitempty"`
	// Lines are the itemised payslip lines of the result (the ones a persisted run stores).
	Lines []ComposedLine `json:"-"`
}

// Run computes (and optionally persists) payslips for the matching employees. It builds
// the tenant-scoped engine config ONCE and fails loud if a required statutory formula is
// missing — aborting before any payslip is written.
func (s *Service) Run(ctx context.Context, p RunParams) ([]LineResult, error) {
	cfg, err := s.settings.BuildEngineConfig(ctx, p.TenantID, p.Period, p.RecoverAdvances)
	if err != nil {
		return nil, fmt.Errorf("payroll: config: %w", err)
	}

	emps, jobs, err := s.selectEmployees(ctx, p)
	if err != nil {
		return nil, err
	}
	// Everything the engine input needs, and the month's approved attendance deductions, are
	// loaded once for the whole run rather than per employee.
	pre, err := s.loadRunInputs(ctx, p.TenantID, emps)
	if err != nil {
		return nil, fmt.Errorf("payroll: load inputs: %w", err)
	}
	pre.employment = jobs
	// Which levies each earning counts for this month (no rules: the old single gross base).
	if s.settings != nil {
		if pre.levy, err = s.settings.LevyResolver(ctx, p.TenantID, p.Period); err != nil {
			return nil, fmt.Errorf("payroll: levy bases: %w", err)
		}
	}
	attendance, err := s.approvedAttendanceDeductions(ctx, p.TenantID, p.Period)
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
	if p.OnProgress != nil {
		p.OnProgress(0, len(emps))
	}

	out := make([]LineResult, 0, len(emps))
	for i, emp := range emps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		in, items, ierr := s.buildEmployeeInput(p, emp, pre)
		if ierr != nil {
			return nil, fmt.Errorf("payroll: employee %s: %w", emp.ID, ierr)
		}
		for _, d := range attendance[emp.ID] {
			in.UnpaidTime = in.UnpaidTime.Add(d.Amount)
			items.Attendance = append(items.Attendance, LabeledAmount{Label: attendanceLabel(d), Amount: d.Amount})
			items.AttendanceIDs = append(items.AttendanceIDs, d.ID)
		}
		earnings.apply(emp.ID, &in, &items)
		applyClaims(claims[emp.ID], cfg.PerDiemDailyExempt, &in, &items)
		// Overtime, holiday work, piece pay, taxable claims and the final pay taxed with the month
		// are taxable cash earnings.
		for _, e := range items.Earnings {
			countEarning(&in, pre.levy.Flags(e.Code, "taxable"), e.Amount, true, true)
		}
		in.PensionablePay = pensionableFor(p.Period, in.PensionablePay)
		empCfg := cfg
		empCfg.RecoverAdvances = cfg.RecoverAdvances || items.LastPayslip
		res, cerr := payrollengine.Compute(empCfg, in)
		if cerr != nil {
			return nil, fmt.Errorf("payroll: employee %s: %w", emp.ID, cerr)
		}
		// The payslip lines and the frozen recoveries carry what the deduction limits let through.
		capRecoveries(in, res, &items)
		line := LineResult{EmployeeID: emp.ID, Result: res}
		if !p.Persist && len(p.EmployeeIDs) > 0 {
			line.Lines = composeLines(in.GrossPay, res, items)
		}
		if p.Persist {
			id, perr := s.persistPayslip(ctx, p, emp, res)
			if errors.Is(perr, errPayslipLocked) {
				// Posted or paid: leave the payslip and its lines as they are.
				line.PayslipID = &id
				out = append(out, line)
				if p.OnProgress != nil {
					p.OnProgress(i+1, len(emps))
				}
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
			if xerr := s.markFinalPayPaid(ctx, jobs[emp.ID].final, id); xerr != nil {
				return nil, fmt.Errorf("payroll: final pay %s: %w", emp.ID, xerr)
			}
		}
		out = append(out, line)
		if p.OnProgress != nil {
			p.OnProgress(i+1, len(emps))
		}
	}
	return out, nil
}

// selectEmployees finds who is on the run and how much of the month each was employed: staff, and
// people who left but worked in the month or have a confirmed final pay to be paid.
func (s *Service) selectEmployees(ctx context.Context, p RunParams) ([]*ent.Employee, map[uuid.UUID]employment, error) {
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
	candidates, err := q.All(ctx)
	if err != nil || len(candidates) == 0 {
		return candidates, nil, err
	}
	return s.gateByContractAndType(ctx, p, candidates, exits)
}

// gateByContractAndType applies the standard payroll-eligibility rules (decision 2026-06-26):
// permanent (or unspecified) employees are always on PAYE payroll; fixed-term "contract" employees
// are included only when an ACTIVE contract covers a part of the month; "casual" workers are
// excluded (paid via the casual-labour module) and "consultant" engagements are excluded (paid via
// WHT/AP, not PAYE). A person with an exit does not need the contract, which ends with the exit.
// Nobody is paid for a month before they joined or after they left.
func (s *Service) gateByContractAndType(ctx context.Context, p RunParams, candidates []*ent.Employee, exits runExits) ([]*ent.Employee, map[uuid.UUID]employment, error) {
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
		if !employed {
			continue
		}
		switch etype[e.ID] {
		case "casual", "consultant":
			// casual -> casual-labour module; consultant -> WHT/AP, not PAYE payroll.
			continue
		case "contract":
			if !activeContract[e.ID] && exits[e.ID] == nil {
				continue
			}
		}
		out = append(out, e) // permanent or unspecified: always on payroll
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
func (s *Service) persistPayslip(ctx context.Context, p RunParams, emp *ent.Employee, res payrollengine.PayslipResult) (uuid.UUID, error) {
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

	// New figures need a new approval.
	row, uerr := existing.Update().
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

// dateActive reports whether period falls within [start, end] (nil bounds are open).
func dateActive(start, end *time.Time, period time.Time) bool {
	if start != nil && period.Before(*start) {
		return false
	}
	if end != nil && period.After(*end) {
		return false
	}
	return true
}
