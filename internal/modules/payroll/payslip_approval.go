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
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipline"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/modules/approvals"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// A payroll run (one period, optionally one outlet) is approved through the approvals engine
// before it can be disbursed. A tenant without an active "payroll" workflow still gets a
// request, decided by any holder of the payroll manage permission.
const (
	ModulePayroll               = "payroll"
	payrollFallbackApproverRole = "hrm.payroll.manage"
)

var (
	// ErrApprovalsUnavailable is returned when the approvals engine is not wired.
	ErrApprovalsUnavailable = errors.New("payroll: approvals are not configured")
	// ErrNothingToApprove is returned when the period has no processed, unposted payslips.
	ErrNothingToApprove = errors.New("payroll: no processed payslips awaiting approval for this period")
	// ErrRunPosted is returned when a run that is already posted for payment is sent back.
	ErrRunPosted = errors.New("payroll: this run is already posted for payment; reverse it instead")
)

// ApprovalEngine is the part of the approvals service payroll uses.
type ApprovalEngine interface {
	SubmitWithFallback(ctx context.Context, tenantID uuid.UUID, in approvals.SubmitInput, fallbackRole string) (*ent.ApprovalRequest, error)
	FindRequestForObject(ctx context.Context, tenantID uuid.UUID, module string, objectID uuid.UUID) (*ent.ApprovalRequest, error)
	Cancel(ctx context.Context, tenantID, requestID uuid.UUID) (*ent.ApprovalRequest, error)
	SoleApprover(ctx context.Context, tenantID uuid.UUID, module string) (approvals.SoleApprover, error)
	SetSoleApprover(ctx context.Context, tenantID uuid.UUID, step approvals.SoleStep, employeeID *uuid.UUID) error
	OnlyNamedApprover(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest, actor *uuid.UUID) error
	RegisterHook(module string, h approvals.Hook)
	RegisterGuard(module string, g approvals.Guard)
	RegisterPage(module string, p approvals.PageOf)
}

// SetApprovals wires the approvals engine: only the person a step names approves a run, and the
// hook applies the decision to its payslips.
func (s *Service) SetApprovals(a ApprovalEngine) {
	s.approvals = a
	if a != nil {
		a.RegisterHook(ModulePayroll, s.applyRunDecision)
		a.RegisterGuard(ModulePayroll, a.OnlyNamedApprover)
		a.RegisterPage(ModulePayroll, runPage)
	}
}

// Approver is who approves the company's payroll. Without anybody named, everybody who manages
// payroll may, except that Chain names a longer approval chain that decides instead.
type Approver struct {
	EmployeeID *uuid.UUID `json:"employee_id"`
	Name       string     `json:"employee_name"`
	Chain      string     `json:"chain"`
}

// GetApprover reads who approves the company's payroll.
func (s *Service) GetApprover(ctx context.Context, tenantID uuid.UUID) (Approver, error) {
	if s.approvals == nil {
		return Approver{}, ErrApprovalsUnavailable
	}
	a, err := s.approvals.SoleApprover(ctx, tenantID, ModulePayroll)
	if err != nil {
		return Approver{}, err
	}
	out := Approver{EmployeeID: a.EmployeeID, Chain: a.Chain}
	if a.EmployeeID != nil {
		out.Name, _ = s.EmployeeLabel(ctx, tenantID, *a.EmployeeID)
	}
	return out, nil
}

// SetApprover names the person who approves the company's payroll, nil for nobody in particular. A
// run that waits already goes to them.
func (s *Service) SetApprover(ctx context.Context, tenantID uuid.UUID, employeeID *uuid.UUID) error {
	if s.approvals == nil {
		return ErrApprovalsUnavailable
	}
	if employeeID != nil {
		e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(*employeeID), employee.Deleted(false)).Only(ctx)
		if ent.IsNotFound(err) {
			return refuse.Because("This person is not on the staff list.")
		}
		if err != nil {
			return fmt.Errorf("payroll: load approver: %w", err)
		}
		if e.Terminated {
			return refuse.Because("%s has left the company.", e.FirstName)
		}
		if e.UserID == nil {
			return refuse.Because("%s has no login, so they could not open the payroll to approve it. Give them one first.", e.FirstName)
		}
	}
	return s.approvals.SetSoleApprover(ctx, tenantID, approvals.SoleStep{Module: ModulePayroll, Name: "Payroll approval",
		FallbackRole: payrollFallbackApproverRole}, employeeID)
}

// runMonth is how a run's month stands in the reference of its approval ("Payroll Dec 2026, ...").
const runMonth = "Jan 2006"

func runReference(period time.Time, outlet string, payslips, missing int) string {
	ref := "Payroll " + period.Format(runMonth)
	if outlet != "" {
		ref += " (" + outlet + ")"
	}
	if payslips == 1 {
		ref += ", 1 payslip"
	} else {
		ref += fmt.Sprintf(", %d payslips", payslips)
	}
	switch missing {
	case 0:
		return ref
	case 1:
		return ref + ", 1 person without one"
	}
	return fmt.Sprintf("%s, %d people without one", ref, missing)
}

// missingPeople counts who would be paid and has no payslip, for the approver to see. The run can be
// sent without it.
func (s *Service) missingPeople(ctx context.Context, tenantID uuid.UUID, period time.Time, outletID uuid.UUID) int {
	if s.settings == nil {
		return 0
	}
	c, err := s.RunCoverage(ctx, tenantID, period, outletID, time.Now())
	if err != nil {
		if s.log != nil {
			s.log.Warn("payroll sent for approval without the check for missing people", zap.Stringer("tenant_id", tenantID), zap.Error(err))
		}
		return 0
	}
	return len(c.Missing)
}

// runPage opens the payslips of the month a request is about.
func runPage(req *ent.ApprovalRequest) string {
	month := strings.TrimPrefix(req.ObjectReference, "Payroll ")
	if len(month) >= len(runMonth) {
		if p, err := time.Parse(runMonth, month[:len(runMonth)]); err == nil {
			return "/payroll/process?month=" + p.Format("2006-01") + "&step=approve"
		}
	}
	return "/payroll/process"
}

// RunApprovalObjectID is the approvals object id of a payroll run (period + outlet scope).
func RunApprovalObjectID(tenantID uuid.UUID, period time.Time, outletID uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(tenantID, []byte("payroll_run_approval|"+buildBatchRef(tenantID, period, outletID)))
}

// runScope selects the run's payslips that are processed and not yet posted for payment. A
// posted payslip is approved and tagged with its batch ref.
func runScope(tenantID uuid.UUID, period time.Time, outletID uuid.UUID) []predicate.Payslip {
	ps := []predicate.Payslip{
		payslip.TenantID(tenantID),
		payslip.PaymentPeriod(period),
		payslip.DeleteStatus(false),
		payslip.PayrollStatus("complete"),
		payslip.Published(false),
		payslip.Not(payslip.And(payslip.ApprovalStatus("approved"), payslip.BatchRefNotNil())),
	}
	if outletID != uuid.Nil {
		ps = append(ps, payslip.OutletID(outletID))
	}
	return ps
}

// RunApproval is the approval state of a run returned to the caller.
type RunApproval struct {
	Status    string     `json:"approval_status"` // pending | approved
	RequestID *uuid.UUID `json:"approval_request_id,omitempty"`
	Count     int        `json:"count"`
}

// SubmitRunForApproval puts the run's processed payslips up for approval. It is idempotent: a
// run with a pending request returns that request, and a fully approved run returns approved.
func (s *Service) SubmitRunForApproval(ctx context.Context, tenantID uuid.UUID, period time.Time, outletID uuid.UUID, submittedBy *uuid.UUID) (RunApproval, error) {
	if s.approvals == nil {
		return RunApproval{}, ErrApprovalsUnavailable
	}
	scope := runScope(tenantID, period, outletID)
	total, err := s.orm.Payslip.Query().Where(scope...).Count(ctx)
	if err != nil {
		return RunApproval{}, fmt.Errorf("payroll: count run payslips: %w", err)
	}
	if total == 0 {
		return RunApproval{}, ErrNothingToApprove
	}
	objectID := RunApprovalObjectID(tenantID, period, outletID)
	latest, err := s.approvals.FindRequestForObject(ctx, tenantID, ModulePayroll, objectID)
	if err != nil && !ent.IsNotFound(err) {
		return RunApproval{}, fmt.Errorf("payroll: load run approval: %w", err)
	}
	if latest != nil && latest.Status == approvalrequest.StatusPending {
		changed, err := s.orm.Payslip.Query().Where(scope...).Where(payslip.ApprovalStatusIn("draft", "rejected")).Exist(ctx)
		if err != nil {
			return RunApproval{}, fmt.Errorf("payroll: check submitted run: %w", err)
		}
		if !changed {
			return RunApproval{Status: "pending", RequestID: &latest.ID, Count: total}, nil
		}
		// The approver was asked about other figures or other people than the run has now.
		if _, err := s.approvals.Cancel(ctx, tenantID, latest.ID); err != nil {
			return RunApproval{}, fmt.Errorf("payroll: replace run approval: %w", err)
		}
	}
	open, err := s.orm.Payslip.Query().Where(scope...).Where(payslip.ApprovalStatusNEQ("approved")).Count(ctx)
	if err != nil {
		return RunApproval{}, fmt.Errorf("payroll: count unapproved payslips: %w", err)
	}
	if open == 0 {
		ra := RunApproval{Status: "approved", Count: total}
		if latest != nil {
			ra.RequestID = &latest.ID
		}
		return ra, nil
	}
	// Everything in the run goes up together, so an approver signs off the whole run.
	// A batch tag left from an earlier, reversed posting is cleared so only a new posting tags it.
	if _, err := s.orm.Payslip.Update().Where(scope...).SetApprovalStatus("pending").ClearBatchRef().Save(ctx); err != nil {
		return RunApproval{}, fmt.Errorf("payroll: mark run pending: %w", err)
	}
	outlet := ""
	if outletID != uuid.Nil {
		if o, err := s.orm.AuthOutlet.Get(ctx, outletID); err == nil {
			outlet = o.Name
		}
	}
	req, err := s.approvals.SubmitWithFallback(ctx, tenantID, approvals.SubmitInput{
		Module: ModulePayroll, ObjectID: objectID,
		ObjectReference: runReference(period, outlet, total, s.missingPeople(ctx, tenantID, period, outletID)),
		SubmittedBy:     submittedBy,
		Sender:          approvals.SenderIfNamed, // with nobody named, a second look at the pay stays needed
	}, payrollFallbackApproverRole)
	if err != nil {
		return RunApproval{}, fmt.Errorf("payroll: submit run for approval: %w", err)
	}
	return RunApproval{Status: string(req.Status), RequestID: &req.ID, Count: total}, nil
}

// withdrawApproval cancels the requests that wait for payslips a new run is about to change, for the
// whole company and for each outlet the run touches, so nobody approves figures that are gone.
func (s *Service) withdrawApproval(ctx context.Context, p RunParams, emps []*ent.Employee) error {
	if s.approvals == nil || len(emps) == 0 {
		return nil
	}
	outlets := map[uuid.UUID]bool{uuid.Nil: true, p.OutletID: true}
	for _, e := range emps {
		if e.OutletID != nil {
			outlets[*e.OutletID] = true
		}
	}
	for outlet := range outlets {
		if err := s.withdrawRequest(ctx, p.TenantID, p.Period, outlet); err != nil {
			return err
		}
	}
	return nil
}

// withdrawRequest cancels the request that waits for one run, if there is one.
func (s *Service) withdrawRequest(ctx context.Context, tenantID uuid.UUID, period time.Time, outletID uuid.UUID) error {
	if s.approvals == nil {
		return nil
	}
	req, err := s.approvals.FindRequestForObject(ctx, tenantID, ModulePayroll, RunApprovalObjectID(tenantID, period, outletID))
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("payroll: load run approval: %w", err)
	}
	if req == nil || req.Status != approvalrequest.StatusPending {
		return nil
	}
	if _, err := s.approvals.Cancel(ctx, tenantID, req.ID); err != nil {
		return fmt.Errorf("payroll: withdraw run approval: %w", err)
	}
	return nil
}

// dropLeftBehind removes the unposted payslips of people an earlier run of the month paid and this one
// does not: they left the payroll, or their pay cannot be worked out any more. A run narrowed to a
// group or a department says nothing about the others, so it removes only the payslips of staff records
// that are gone.
func (s *Service) dropLeftBehind(ctx context.Context, p RunParams, lines []LineResult) error {
	narrowed := p.EmploymentType != "" || p.DepartmentID != uuid.Nil || p.RegionID != uuid.Nil || p.ProjectID != uuid.Nil
	kept := make([]uuid.UUID, 0, len(lines))
	for _, l := range lines {
		if l.PayslipID != nil {
			kept = append(kept, *l.PayslipID)
		}
	}
	q := s.orm.Payslip.Query().Where(runScope(p.TenantID, p.Period, p.OutletID)...).Where(payslip.IDNotIn(kept...))
	if len(p.EmployeeIDs) > 0 {
		q = q.Where(payslip.EmployeeIDIn(p.EmployeeIDs...))
	}
	rows, err := q.Select(payslip.FieldID, payslip.FieldEmployeeID).All(ctx)
	if err != nil {
		return fmt.Errorf("payroll: payslips left behind: %w", err)
	}
	onFile := map[uuid.UUID]bool{}
	if narrowed && len(rows) > 0 {
		people := make([]uuid.UUID, len(rows))
		for i, r := range rows {
			people[i] = r.EmployeeID
		}
		ids, err := s.orm.Employee.Query().Where(employee.TenantID(p.TenantID), employee.IDIn(people...), employee.Deleted(false)).IDs(ctx)
		if err != nil {
			return fmt.Errorf("payroll: payslips left behind: %w", err)
		}
		for _, id := range ids {
			onFile[id] = true
		}
	}
	for _, r := range rows {
		if onFile[r.EmployeeID] {
			continue
		}
		if err := s.SoftDeletePayslip(ctx, p.TenantID, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// RejectRun sends an unposted run back for correction: its payslips become rejected and a
// pending approval request is cancelled. A run already posted for payment must be reversed.
func (s *Service) RejectRun(ctx context.Context, tenantID uuid.UUID, period time.Time, outletID uuid.UUID) (int, error) {
	posted := []predicate.Payslip{
		payslip.TenantID(tenantID), payslip.PaymentPeriod(period), payslip.DeleteStatus(false),
		payslip.BatchRefNotNil(), payslip.ApprovalStatus("approved"),
	}
	if outletID != uuid.Nil {
		posted = append(posted, payslip.OutletID(outletID))
	}
	if n, err := s.orm.Payslip.Query().Where(posted...).Count(ctx); err != nil {
		return 0, fmt.Errorf("payroll: check posted run: %w", err)
	} else if n > 0 {
		return 0, ErrRunPosted
	}
	if err := s.withdrawRequest(ctx, tenantID, period, outletID); err != nil {
		return 0, err
	}
	return s.orm.Payslip.Update().Where(runScope(tenantID, period, outletID)...).SetApprovalStatus("rejected").Save(ctx)
}

// applyRunDecision is the approvals hook: it moves the run's pending payslips to approved or
// rejected. The request's object id is derived from the run scope, so the hook finds the run by
// recomputing that id for each period and outlet that has pending payslips. Idempotent: once the
// payslips have left pending there is nothing to change.
func (s *Service) applyRunDecision(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest) error {
	var groups []struct {
		PaymentPeriod *time.Time `json:"payment_period"`
		OutletID      *uuid.UUID `json:"outlet_id"`
	}
	if err := s.orm.Payslip.Query().
		Where(payslip.TenantID(tenantID), payslip.ApprovalStatus("pending"), payslip.DeleteStatus(false), payslip.Published(false)).
		GroupBy(payslip.FieldPaymentPeriod, payslip.FieldOutletID).
		Scan(ctx, &groups); err != nil {
		return fmt.Errorf("load pending payroll runs: %w", err)
	}
	status := "rejected"
	if req.Status == approvalrequest.StatusApproved {
		status = "approved"
	}
	for _, g := range groups {
		if g.PaymentPeriod == nil {
			continue
		}
		period := g.PaymentPeriod.UTC()
		candidates := []uuid.UUID{uuid.Nil}
		if g.OutletID != nil {
			candidates = append(candidates, *g.OutletID)
		}
		for _, outlet := range candidates {
			if RunApprovalObjectID(tenantID, period, outlet) != req.ObjectID {
				continue
			}
			ids, err := s.orm.Payslip.Query().Where(runScope(tenantID, period, outlet)...).
				Where(payslip.ApprovalStatus("pending")).IDs(ctx)
			if err != nil {
				return fmt.Errorf("apply payroll run decision: %w", err)
			}
			if err := s.orm.Payslip.Update().Where(payslip.TenantID(tenantID), payslip.IDIn(ids...), payslip.ApprovalStatus("pending")).
				SetApprovalStatus(status).Exec(ctx); err != nil {
				return fmt.Errorf("apply payroll run decision: %w", err)
			}
			if status == "approved" {
				s.tellApproved(ctx, tenantID, payrollsettings.PaperPayslip, ids...)
			}
			return nil
		}
	}
	return nil
}

// RunStatus is the state of a payroll run shown on the process page: where it is in
// process, approve, disburse, and what the operator may do next.
type RunStatus struct {
	Period   string `json:"payment_period"`
	Payslips int    `json:"payslips"`
	RunCounts
	ApprovalRequestID *uuid.UUID `json:"approval_request_id,omitempty"`
	RequestStatus     string     `json:"approval_request_status,omitempty"`
	CanSubmit         bool       `json:"can_submit"`
	CanDisburse       bool       `json:"can_disburse"`
	CanReverse        bool       `json:"can_reverse"`
	// CanDelete says the whole run may be removed for good. Only the platform owner is offered it.
	CanDelete bool `json:"can_delete"`
	// Shortfalls lists what the run could not deduct: recoveries the deduction limits deferred to
	// later months (kind "deferred", the balance keeps them) and assigned deductions net pay or
	// the limit could not cover (kind "not_deducted").
	Shortfalls    []RunShortfall `json:"shortfalls"`
	DeferredTotal string         `json:"deferred_total"`
}

// RunShortfall is one payslip's deferred recovery or deduction not taken.
type RunShortfall struct {
	EmployeeID   uuid.UUID `json:"employee_id"`
	EmployeeName string    `json:"employee_name"`
	Kind         string    `json:"kind"` // deferred | not_deducted
	Code         string    `json:"code"`
	Label        string    `json:"label"`
	Amount       string    `json:"amount"`
}

// recoveryCodes (gl_breakdown.go) lists the recoverables, which are the deferred kind here.

// runShortfalls reads the informational shortfall lines of a run's payslips.
func (s *Service) runShortfalls(ctx context.Context, tenantID uuid.UUID, rows []*ent.Payslip) ([]RunShortfall, decimal.Decimal, error) {
	out := []RunShortfall{}
	total := decimal.Zero
	if len(rows) == 0 {
		return out, total, nil
	}
	emp := make(map[uuid.UUID]uuid.UUID, len(rows))
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		emp[r.ID] = r.EmployeeID
		ids = append(ids, r.ID)
	}
	lines, err := s.orm.PayslipLine.Query().Where(payslipline.TenantID(tenantID), payslipline.PayslipIDIn(ids...),
		payslipline.Section(secShortfall)).Order(ent.Asc(payslipline.FieldSortOrder)).All(ctx)
	if err != nil {
		return nil, total, fmt.Errorf("payroll: run shortfalls: %w", err)
	}
	names := map[uuid.UUID]string{}
	for _, l := range lines {
		eid := emp[l.PayslipID]
		if _, ok := names[eid]; !ok {
			names[eid], _ = s.EmployeeLabel(ctx, tenantID, eid)
		}
		kind := "not_deducted"
		if recoveryCodes[l.Code] {
			kind = "deferred"
			total = total.Add(l.CashAmount)
		}
		out = append(out, RunShortfall{EmployeeID: eid, EmployeeName: names[eid], Kind: kind, Code: l.Code,
			Label: l.Label, Amount: l.CashAmount.StringFixed(2)})
	}
	return out, total, nil
}

// GetRunStatus summarises a run's payslips by approval and payment state.
func (s *Service) GetRunStatus(ctx context.Context, tenantID uuid.UUID, period time.Time, outletID uuid.UUID) (RunStatus, error) {
	q := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.PaymentPeriod(period),
		payslip.DeleteStatus(false), payslip.PayrollStatus("complete"))
	if outletID != uuid.Nil {
		q = q.Where(payslip.OutletID(outletID))
	}
	rows, err := q.Select(payslip.FieldID, payslip.FieldEmployeeID, payslip.FieldApprovalStatus, payslip.FieldPublished, payslip.FieldBatchRef).All(ctx)
	if err != nil {
		return RunStatus{}, fmt.Errorf("payroll: run status: %w", err)
	}
	st := RunStatus{Period: period.Format("2006-01"), Payslips: len(rows)}
	short, deferred, err := s.runShortfalls(ctx, tenantID, rows)
	if err != nil {
		return RunStatus{}, err
	}
	st.Shortfalls, st.DeferredTotal = short, deferred.StringFixed(2)
	for _, r := range rows {
		switch {
		case r.Published:
			st.Paid++
		case posted(r):
			st.Posted++
		case r.ApprovalStatus == "approved":
			st.Approved++
		case r.ApprovalStatus == "pending":
			st.Pending++
		case r.ApprovalStatus == "rejected":
			st.Rejected++
		default:
			st.Draft++
		}
	}
	if s.approvals != nil {
		if req, err := s.approvals.FindRequestForObject(ctx, tenantID, ModulePayroll, RunApprovalObjectID(tenantID, period, outletID)); err == nil && req != nil {
			st.ApprovalRequestID, st.RequestStatus = &req.ID, string(req.Status)
		}
	}
	// Payslips can still be marked as waiting after a run withdrew their request and did not finish.
	st.CanSubmit = st.Draft+st.Rejected > 0 || (st.Pending > 0 && st.RequestStatus == string(approvalrequest.StatusCancelled))
	// Disburse posts newly approved payslips, or retries a posted batch that is not fully paid.
	st.CanDisburse = st.Approved > 0 || st.Posted > 0
	// Only a posted batch with nothing paid yet can be reversed.
	st.CanReverse = st.Posted > 0 && st.Paid == 0
	st.CanDelete = st.Payslips > 0 && st.Posted == 0 && st.Paid == 0
	return st, nil
}
