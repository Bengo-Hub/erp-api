package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/lookups"
	"github.com/Bengo-Hub/erp-api/internal/platform/media"
)

// Payroll RBAC permission codes.
const (
	permPayrollView     = "hrm.payroll.view"
	permPayrollManage   = "hrm.payroll.manage"
	permPayrollProcess  = "hrm.payroll.process"
	permPayrollDisburse = "hrm.payroll.disburse" // segregation of duties: paying out is distinct from processing
)

// PayrollHandler serves /api/v1/hrm/payroll/* (runs, preview, process, payslips,
// advances, loss-damages, claims) and the disburse command. Reuses the payroll
// engine service + Disburser.
type PayrollHandler struct {
	log       *zap.Logger
	svc       *payroll.Service
	disburser *payroll.Disburser
	media     *media.Store
	lookups   *lookups.Client
	jobs      *payroll.JobRunner
	people    events.Directory
}

// WithPeople lets the approver setting tell whether a notice reaches the approver.
func (h *PayrollHandler) WithPeople(d events.Directory) *PayrollHandler { h.people = d; return h }

// WithJobs runs "process" as a background job with streamed progress. Optional: without it the
// run happens inside the request, as before.
func (h *PayrollHandler) WithJobs(j *payroll.JobRunner) *PayrollHandler { h.jobs = j; return h }

func NewPayrollHandler(log *zap.Logger, svc *payroll.Service, disburser *payroll.Disburser) *PayrollHandler {
	return &PayrollHandler{log: log.Named("hrm.payroll"), svc: svc, disburser: disburser}
}

// WithMedia wires the media store so claim attachments can be uploaded. Optional.
func (h *PayrollHandler) WithMedia(m *media.Store) *PayrollHandler { h.media = m; return h }

// WithLookups wires the cross-service cost-allocation lookup client (projects/cost-centers).
// Optional — when nil the lookup endpoints fall back to ERP-derived distinct values.
func (h *PayrollHandler) WithLookups(l *lookups.Client) *PayrollHandler { h.lookups = l; return h }

func (h *PayrollHandler) RegisterRoutes(r chi.Router) {
	h.registerExternalClaimRoutes(r)
	r.Route("/hrm/payroll", func(pr chi.Router) {
		// Runs / payslips collection (erp-ui calls /hrm/payroll/payroll/...).
		pr.Get("/employees/{id}/pay-summary", h.EmployeePaySummary) // payroll_pay_summary.go
		h.registerPieceWorkRoutes(pr)                               // piece rates + output (payroll_piece_work.go)
		pr.Get("/payroll", h.ListPayslips)
		pr.Post("/payroll", h.Command) // command dispatcher (disburse/...)
		pr.Get("/payroll/employees", h.PayrollEmployees)
		pr.Get("/payroll/{id}", h.GetPayslip)
		pr.Delete("/payroll/{id}", h.DeletePayslip)

		// Calculation / processing.
		pr.Post("/calculation-preview", h.Preview)
		pr.Post("/process-with-formulas", h.Process)
		pr.Get("/task_status", h.TaskStatus)
		pr.Get("/run-status", h.RunStatus)
		pr.Get("/run-coverage", h.RunCoverage)
		pr.Get("/months", h.PayrollMonths)
		pr.Get("/approver", h.PayrollApprover) // payroll_approver.go
		pr.Put("/approver", h.SetPayrollApprover)
		// Background runs: history, state and a progress stream (Server-Sent Events).
		h.registerRunRoutes(pr)

		// Choices read from projects-api (with the caller's token) and treasury (as a service).
		pr.Get("/lookups/projects", h.LookupProjects)
		pr.Get("/lookups/cost-centers", h.LookupCostCenters)
		pr.Get("/lookups/loan-accounts", h.LookupLoanAccounts)

		// Advances.
		pr.Get("/advances", h.ListAdvances)
		pr.Post("/advances", h.CreateAdvance)
		pr.Put("/advances/{id}", h.UpdateAdvance)
		pr.Post("/advances/{id}/approve", h.ApproveAdvance)
		pr.Post("/advances/{id}/disapprove", h.DisapproveAdvance)
		pr.Delete("/advances/{id}", h.DeleteAdvance)

		// Loss & damages.
		pr.Get("/losses-damages", h.ListLossDamages)
		pr.Post("/losses-damages", h.CreateLossDamage)
		pr.Put("/losses-damages/{id}", h.UpdateLossDamage)
		pr.Post("/losses-damages/{id}/approve", h.ApproveLossDamage)
		pr.Post("/losses-damages/{id}/disapprove", h.DisapproveLossDamage)
		pr.Delete("/losses-damages/{id}", h.DeleteLossDamage)

		// Claims.
		pr.Get("/claims", h.ListClaims)
		pr.Get("/claims/{id}", h.GetClaim)
		pr.Post("/claims", h.CreateClaim)
		pr.Put("/claims/{id}", h.UpdateClaim)
		pr.Post("/claims/{id}/approve", h.ApproveClaim)
		// Labour cost by project for a payroll month (the payroll event's allocation rules).
		pr.Get("/labour-cost", h.LabourCost)
		// Lateness and absence deductions, reviewed before the run applies them.
		h.registerAttendanceDeductionRoutes(pr)
		pr.Delete("/claims/{id}", h.DeleteClaim)
		// Attachment upload (media store) + conditional line tables.
		pr.Post("/claims/{id}/attachment", h.UploadClaimAttachment)
		pr.Get("/claims/{id}/items", h.ListClaimItems)
		pr.Post("/claims/{id}/items", h.CreateClaimItem)
		pr.Delete("/claims/{id}/items/{itemId}", h.DeleteClaimItem)
		pr.Get("/claims/{id}/mileage-routes", h.ListMileageRoutes)
		pr.Post("/claims/{id}/mileage-routes", h.CreateMileageRoute)
		pr.Delete("/claims/{id}/mileage-routes/{routeId}", h.DeleteMileageRoute)

		// Casual / subcontracted labour register.
		// Casual payments (unified: casual-employee wages + informal-worker reimbursements).
		// Legacy /casual-labor paths kept as aliases for the existing UI.
		pr.Get("/casual-payments", h.ListCasualPayments)
		pr.Post("/casual-payments", h.CreateCasualPayment)
		pr.Put("/casual-payments/{id}", h.UpdateCasualPayment)
		pr.Post("/casual-payments/{id}/approve", h.ApproveCasualPayment)
		pr.Delete("/casual-payments/{id}", h.DeleteCasualPayment)
		pr.Get("/casual-labor", h.ListCasualPayments)
		pr.Post("/casual-labor", h.CreateCasualPayment)
		pr.Put("/casual-labor/{id}", h.UpdateCasualPayment)
		pr.Post("/casual-labor/{id}/approve", h.ApproveCasualPayment)
		pr.Delete("/casual-labor/{id}", h.DeleteCasualPayment)
	})
}

// parsePeriod resolves a payroll period (first-of-month, UTC) from a "YYYY-MM",
// "YYYY-MM-DD" or RFC3339 string. Returns zero time on empty.
func parsePeriod(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse("2006-01", s); err == nil {
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), true
	}
	if t, err := parseDate(s); err == nil {
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), true
	}
	return time.Time{}, false
}

// ---- Payslip views ----

type payslipView struct {
	ID              uuid.UUID `json:"id"`
	Employee        uuid.UUID `json:"employee"`
	EmployeeID      uuid.UUID `json:"employee_id"`
	EmployeeName    string    `json:"employee_name,omitempty"`
	EmployeeNumber  string    `json:"employee_number,omitempty"`
	PaymentPeriod   string    `json:"payment_period,omitempty"`
	Period          string    `json:"period,omitempty"`
	GrossPay        string    `json:"gross_pay"`
	BasicSalary     string    `json:"basic_salary"`
	TotalEarnings   string    `json:"total_earnings"`
	TotalDeductions string    `json:"total_deductions"`
	Paye            string    `json:"paye"`
	Nssf            string    `json:"nssf"`
	Shif            string    `json:"shif"`
	HousingLevy     string    `json:"housing_levy"`
	NetPay          string    `json:"net_pay"`
	Status          string    `json:"status,omitempty"`
	PaymentStatus   string    `json:"payment_status,omitempty"`
	Currency        string    `json:"currency"`
	BatchRef        string    `json:"batch_ref,omitempty"`
	CreatedAt       string    `json:"created_at,omitempty"`
	// Itemised lines (populated from payslip_line for new runs; empty for old payslips).
	Earnings   []payslipLineView `json:"earnings,omitempty"`
	Deductions []payslipLineView `json:"deductions,omitempty"`
	// These explain the pay and change nothing: total earnings less total deductions is net pay.
	Benefits    []payslipLineView `json:"benefits,omitempty"`     // not paid in cash
	Relief      []payslipLineView `json:"relief,omitempty"`       // already in the PAYE
	Employer    []payslipLineView `json:"employer,omitempty"`     // paid by the employer on top
	NotDeducted []payslipLineView `json:"not_deducted,omitempty"` // left for later, or still owed
}

type payslipLineView struct {
	Label  string `json:"label"`
	Name   string `json:"name"`
	Amount string `json:"amount"`
}

func payslipLines(items []payroll.AmountItem) []payslipLineView {
	out := make([]payslipLineView, len(items))
	for i, it := range items {
		out[i] = payslipLineView{Label: it.Label, Name: it.Label, Amount: it.Amount.StringFixed(2)}
	}
	return out
}

// payslipViews builds the views of the given payslips, with their lines and the people's names loaded
// together.
func (h *PayrollHandler) payslipViews(ctx context.Context, tenantID uuid.UUID, slips ...*ent.Payslip) ([]payslipView, error) {
	ids, who := make([]uuid.UUID, len(slips)), make([]uuid.UUID, len(slips))
	for i, ps := range slips {
		ids[i], who[i] = ps.ID, ps.EmployeeID
	}
	lines, err := h.svc.LinesOf(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	people := h.svc.EmployeeLabels(ctx, tenantID, who)
	out := make([]payslipView, len(slips))
	for i, ps := range slips {
		out[i] = newPayslipView(ps, lines[ps.ID], people[ps.EmployeeID])
	}
	return out, nil
}

func newPayslipView(ps *ent.Payslip, lines []*ent.PayslipLine, who payroll.PersonLabel) payslipView {
	// Single source of truth for the earnings/deductions/net figures (shared with the
	// PDF document adapter so the JSON view and the payslip PDF never drift). When the payslip
	// has itemised lines (new runs), they replace the lumped earnings/statutory rows.
	b := payroll.BuildPayslipBreakdownWithLines(ps, lines)
	v := payslipView{
		ID:              ps.ID,
		Employee:        ps.EmployeeID,
		EmployeeID:      ps.EmployeeID,
		GrossPay:        b.GrossPay.StringFixed(2),
		BasicSalary:     b.BasicSalary.StringFixed(2),
		TotalEarnings:   b.TotalEarnings.StringFixed(2),
		TotalDeductions: b.TotalDeductions.StringFixed(2),
		Paye:            b.PAYE.StringFixed(2),
		Nssf:            b.NSSF.StringFixed(2),
		Shif:            b.SHIF.StringFixed(2),
		HousingLevy:     b.HousingLevy.StringFixed(2),
		NetPay:          b.NetPay.StringFixed(2),
		Status:          ps.ApprovalStatus,
		Currency:        "KES",
		CreatedAt:       ps.CreatedAt.Format(time.RFC3339),
		EmployeeName:    who.Name,
		EmployeeNumber:  who.Number,
		Earnings:        payslipLines(b.Earnings),
		Deductions:      payslipLines(b.Deductions),
		Benefits:        payslipLines(b.Benefits),
		Relief:          payslipLines(b.Relief),
		Employer:        payslipLines(b.Employer),
		NotDeducted:     payslipLines(b.NotDeducted),
	}
	if ps.Published {
		v.PaymentStatus = "paid"
	} else {
		v.PaymentStatus = "pending"
	}
	if ps.PaymentPeriod != nil {
		v.PaymentPeriod = ps.PaymentPeriod.Format("2006-01")
		v.Period = v.PaymentPeriod
	}
	if ps.BatchRef != nil {
		v.BatchRef = *ps.BatchRef
	}
	return v
}

func (h *PayrollHandler) ListPayslips(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	everyone := hasPermission(scope, permPayrollView)
	who, ok := peopleOf(w, r, scope, everyone)
	if !ok {
		return
	}
	f := payroll.PayslipFilter{People: who, Status: r.URL.Query().Get("approval_status"),
		Released: !everyone || r.URL.Query().Get("mine") == "true"}
	if p, has := parsePeriod(r.URL.Query().Get("payment_period")); has {
		f.Period = &p
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.ListPayslips(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list payslips")
		return
	}
	out, err := h.payslipViews(r.Context(), scope.TenantID, rows...)
	if err != nil {
		writeServiceError(w, h.log, err, "list the payslips")
		return
	}
	writePaginated(w, out, total, p)
}

func (h *PayrollHandler) GetPayslip(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	ps, err := h.svc.GetPayslip(r.Context(), scope.TenantID, id)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "payslip not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch payslip")
		return
	}
	if !mayOpenPayslip(w, r, scope, ps) {
		return
	}
	out, err := h.payslipViews(r.Context(), scope.TenantID, ps)
	if err != nil {
		writeServiceError(w, h.log, err, "fetch the payslip")
		return
	}
	writeJSON(w, http.StatusOK, out[0])
}

// mayOpenPayslip opens any payslip for whoever sees payroll, and for everybody else their own once it
// is approved or paid.
func mayOpenPayslip(w http.ResponseWriter, r *http.Request, scope RequestScope, ps *ent.Payslip) bool {
	if hasPermission(scope, permPayrollView) {
		return true
	}
	if !payroll.IsReleased(ps) {
		writeError(w, http.StatusNotFound, "not_found", "payslip not found")
		return false
	}
	return mayOpenRecordOf(w, r, scope, false, ps.EmployeeID)
}

func (h *PayrollHandler) DeletePayslip(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.SoftDeletePayslip(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "delete the payslip")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PayrollEmployees lists employees eligible for a payroll run (active, non-terminated).
// Returns the same employee rows the run would select, with basic salary when available.
func (h *PayrollHandler) PayrollEmployees(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	rp := payroll.RunParams{
		TenantID:        scope.TenantID,
		OutletID:        scope.OutletID,
		Period:          firstOfThisMonth(),
		RecoverAdvances: true,
	}
	if v := r.URL.Query().Get("department_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			rp.DepartmentID = id
		}
	}
	if v := r.URL.Query().Get("region_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			rp.RegionID = id
		}
	}
	if v := r.URL.Query().Get("project_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			rp.ProjectID = id
		}
	}
	employmentType, err := payroll.CheckEmploymentType(r.URL.Query().Get("employment_type"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rp.EmploymentType = employmentType
	if p, has := parsePeriod(r.URL.Query().Get("payment_period")); has {
		rp.Period = p
	}
	rep, err := h.svc.RunAll(r.Context(), rp)
	if err != nil {
		h.log.Warn("payroll employees", zap.Error(err))
		writeError(w, http.StatusBadRequest, "preview_failed", err.Error())
		return
	}
	out := make([]map[string]any, 0, len(rep.Lines))
	for _, line := range rep.Lines {
		out = append(out, map[string]any{
			"id":              line.EmployeeID,
			"employee":        line.EmployeeID,
			"employee_id":     line.EmployeeID,
			"employee_name":   line.EmployeeName,
			"employee_number": line.EmployeeNumber,
			"pay_type":        line.PayType,
			"employment_type": line.EmploymentType,
			"basic_salary":    line.Result.GrossPay.StringFixed(2),
			"gross_pay":       line.Result.GrossPay.StringFixed(2),
			"net_pay":         line.Result.NetPay.StringFixed(2),
		})
	}
	// Who belongs on the payroll but cannot be paid yet, with the reason.
	for _, i := range rep.LeftOut() {
		out = append(out, map[string]any{
			"id": i.EmployeeID, "employee": i.EmployeeID, "employee_id": i.EmployeeID, "employee_name": i.EmployeeName,
			"employee_number": i.EmployeeNumber, "left_out": i.Message,
		})
	}
	writePagedSlice(w, out, pagination.Parse(r))
}

func firstOfThisMonth() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// ---- Preview / process ----

type processBody struct {
	PaymentPeriod  string   `json:"payment_period"`
	FromDate       string   `json:"from_date"`
	ToDate         string   `json:"to_date"`
	EmploymentType string   `json:"employment_type"`
	OutletID       string   `json:"outlet_id"`
	DepartmentID   string   `json:"department_id"`
	RegionID       string   `json:"region_id"`
	ProjectID      string   `json:"project_id"`
	EmployeeIDs    []string `json:"employee_ids"`
	// RecoverAdvances takes the due salary advances off the pay. It is on unless the run says no.
	RecoverAdvances *bool `json:"recover_advances"`
}

// asParams records the run's filters on the job for display.
func (b processBody) asParams() map[string]any {
	out := map[string]any{"payment_period": b.PaymentPeriod}
	for k, v := range map[string]string{
		"from_date": b.FromDate, "to_date": b.ToDate, "employment_type": b.EmploymentType,
		"outlet_id": b.OutletID, "department_id": b.DepartmentID, "region_id": b.RegionID, "project_id": b.ProjectID,
	} {
		if v != "" {
			out[k] = v
		}
	}
	if len(b.EmployeeIDs) > 0 {
		out["employee_count"] = len(b.EmployeeIDs)
	}
	return out
}

func (b processBody) period() (time.Time, bool) {
	if p, ok := parsePeriod(b.PaymentPeriod); ok {
		return p, true
	}
	return parsePeriod(b.FromDate)
}

func (b processBody) employeeUUIDs() []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(b.EmployeeIDs))
	for _, s := range b.EmployeeIDs {
		if id, err := uuid.Parse(s); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func (h *PayrollHandler) runParams(scope RequestScope, b processBody, persist bool) (payroll.RunParams, error) {
	period, ok := b.period()
	if !ok {
		return payroll.RunParams{}, errors.New("payment_period or from_date is required")
	}
	employmentType, err := payroll.CheckEmploymentType(b.EmploymentType)
	if err != nil {
		return payroll.RunParams{}, err
	}
	rp := payroll.RunParams{
		TenantID:        scope.TenantID,
		OutletID:        scope.OutletID,
		Period:          period,
		EmployeeIDs:     b.employeeUUIDs(),
		EmploymentType:  employmentType,
		RecoverAdvances: b.RecoverAdvances == nil || *b.RecoverAdvances,
		CreatedBy:       scope.UserID,
		Persist:         persist,
	}
	if b.OutletID != "" {
		if oid, err := uuid.Parse(b.OutletID); err == nil {
			rp.OutletID = oid
		}
	}
	if did, err := uuid.Parse(b.DepartmentID); err == nil {
		rp.DepartmentID = did
	}
	if rid, err := uuid.Parse(b.RegionID); err == nil {
		rp.RegionID = rid
	}
	if pid, err := uuid.Parse(b.ProjectID); err == nil {
		rp.ProjectID = pid
	}
	return rp, nil
}

func (h *PayrollHandler) Preview(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollProcess) {
		return
	}
	var body processBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	rp, err := h.runParams(scope, body, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rep, err := h.svc.RunAll(r.Context(), rp)
	if err != nil {
		writeError(w, http.StatusBadRequest, "preview_failed", err.Error())
		return
	}
	rows := make([]map[string]any, 0, len(rep.Lines))
	for _, line := range rep.Lines {
		res := line.Result
		nssf := res.NSSFEmployeeTier1.Add(res.NSSFEmployeeTier2)
		rows = append(rows, map[string]any{
			"employee":        line.EmployeeID,
			"employee_id":     line.EmployeeID,
			"employee_name":   line.EmployeeName,
			"employee_number": line.EmployeeNumber,
			"pay_type":        line.PayType,
			"employment_type": line.EmploymentType,
			"withholding_tax": line.WithholdingTax.StringFixed(2),
			"loans":           line.Loans.StringFixed(2),
			"advances":        line.Advances.StringFixed(2),
			"losses_damages":  line.LossDamages.StringFixed(2),
			"staff_purchases": line.StaffPurchases.StringFixed(2),
			// Every earning, benefit, deduction, relief and employer part by name, as on the payslip.
			"items":            line.Items(),
			"gross_pay":        res.GrossPay.StringFixed(2),
			"paye":             res.PAYE.StringFixed(2),
			"nssf":             nssf.StringFixed(2),
			"shif":             res.SHIFOrNHIF.StringFixed(2),
			"housing_levy":     res.HousingLevy.StringFixed(2),
			"total_deductions": res.GrossPay.Sub(res.NetPay).StringFixed(2),
			"net_pay":          res.NetPay.StringFixed(2),
			// Assigned opt-in deductions taken, and what could not be taken because net pay ran out.
			"other_deductions":    line.OtherDeductions.StringFixed(2),
			"deduction_shortfall": res.DeductionShortfall.StringFixed(2),
			// Recoveries the Employment Act s.19 limits deferred to later months, the limit itself,
			// and whether the statutory and by-law deductions alone already pass it.
			"recovery_deferred": res.RecoveryDeferred.StringFixed(2),
			"deduction_cap":     res.DeductionCap.StringFixed(2),
			"cap_exceeded":      res.CapExceeded,
		})
	}
	// issues is what to look at before processing: people left out first, then what is missing.
	writeJSON(w, http.StatusOK, map[string]any{"results": rows, "data": rows, "issues": rep.Issues, "left_out": len(rep.LeftOut())})
}

func (h *PayrollHandler) Process(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollProcess) {
		return
	}
	var body processBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	rp, err := h.runParams(scope, body, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if h.jobs != nil {
		// Background run: answer at once with the job; progress streams from /runs/{id}/events.
		job, err := h.jobs.Start(r.Context(), rp, body.asParams())
		var busy *payroll.RunInProgressError
		if errors.As(err, &busy) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"code": "run_in_progress", "error": "A payroll run is already in progress", "task_id": job.ID, "job": job,
			})
			return
		}
		if err != nil {
			h.log.Error("queue payroll run failed", zapErr(err))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to start the payroll run")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"task_id": job.ID, "status": job.Status, "message": "payroll run started", "job": job,
		})
		return
	}
	rep, err := h.svc.RunAll(r.Context(), rp)
	if err != nil {
		writeError(w, http.StatusBadRequest, "process_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id": rp.Period.Format("2006-01"),
		"status":  "completed",
		"message": "payroll processed",
		"count":   len(rep.Lines),
		"issues":  rep.Issues,
	})
}

// TaskStatus reports a run's progress (?task_id=<job id>) in the poller's envelope: state
// PENDING | PROGRESS | SUCCESS | FAILURE. A task id that is not a job (older synchronous runs
// returned the period) reports completed.
func (h *PayrollHandler) TaskStatus(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollProcess) {
		return
	}
	id, err := uuid.Parse(r.URL.Query().Get("task_id"))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"state": "SUCCESS", "status": "completed", "progress": 100})
		return
	}
	job, err := h.svc.GetRunJob(r.Context(), scope.TenantID, id)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "payroll run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read the payroll run")
		return
	}
	writeJSON(w, http.StatusOK, taskEnvelope(job))
}

func taskEnvelope(job payroll.RunJobView) map[string]any {
	state := map[string]string{"queued": "PENDING", "running": "PROGRESS", "completed": "SUCCESS", "failed": "FAILURE"}[job.Status]
	return map[string]any{"state": state, "status": job.Status, "progress": job.Percent, "job": job}
}

// ---- Command dispatcher (disburse) ----

type commandBody struct {
	Command       string `json:"command"`
	PaymentPeriod string `json:"payment_period"`
	FromDate      string `json:"from_date"`
	ToDate        string `json:"to_date"`
	OutletID      string `json:"outlet_id"`
}

func (h *PayrollHandler) Command(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	var body commandBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	switch body.Command {
	case "disburse":
		// Paying out is a segregation-of-duties step distinct from processing.
		if !requirePermission(w, scope, permPayrollDisburse) {
			return
		}
		h.disburse(w, r, scope, body)
	case "reverse":
		if !requirePermission(w, scope, permPayrollDisburse) {
			return
		}
		h.reverse(w, r, scope, body)
	case "submit_approval", "approve":
		// "approve" is the older name of this step. The run is decided in the approvals engine
		// (the tenant's payroll workflow, or any holder of the payroll manage permission).
		if !requirePermission(w, scope, permPayrollProcess) {
			return
		}
		h.submitApproval(w, r, scope, body)
	case "reject":
		if !requirePermission(w, scope, permPayrollManage) {
			return
		}
		h.rejectRun(w, r, scope, body)
	case "delete_run":
		if !isPlatformOwner(scope) {
			writeError(w, http.StatusForbidden, "forbidden", "only the platform owner can delete a payroll run")
			return
		}
		h.deleteRun(w, r, scope, body)
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "unknown command")
	}
}

// runTarget resolves the period and outlet a payroll command acts on.
func runTarget(w http.ResponseWriter, scope RequestScope, body commandBody) (time.Time, uuid.UUID, bool) {
	// payment_period is YYYY-MM or a date; from_date covers older clients that sent a range label.
	p, ok := parsePeriod(body.PaymentPeriod)
	if !ok {
		p, ok = parsePeriod(body.FromDate)
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "payment_period is required")
		return time.Time{}, uuid.Nil, false
	}
	outlet := scope.OutletID
	if body.OutletID != "" {
		if oid, err := uuid.Parse(body.OutletID); err == nil {
			outlet = oid
		}
	}
	return p, outlet, true
}

// submitApproval puts the processed run up for approval (the step between process and disburse).
func (h *PayrollHandler) submitApproval(w http.ResponseWriter, r *http.Request, scope RequestScope, body commandBody) {
	p, outlet, ok := runTarget(w, scope, body)
	if !ok {
		return
	}
	uid := scope.UserID
	ra, err := h.svc.SubmitRunForApproval(r.Context(), scope.TenantID, p, outlet, &uid)
	switch {
	case errors.Is(err, payroll.ErrNothingToApprove):
		writeError(w, http.StatusConflict, "nothing_to_approve", err.Error())
		return
	case err != nil:
		h.log.Error("submit payroll for approval", zap.Error(err))
		writeError(w, http.StatusBadRequest, "approval_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": ra.Status, "approval_status": ra.Status, "approval_request_id": ra.RequestID,
		"count": ra.Count, "payment_period": p.Format("2006-01"),
	})
}

// rejectRun sends an unposted run back for correction.
func (h *PayrollHandler) rejectRun(w http.ResponseWriter, r *http.Request, scope RequestScope, body commandBody) {
	p, outlet, ok := runTarget(w, scope, body)
	if !ok {
		return
	}
	n, err := h.svc.RejectRun(r.Context(), scope.TenantID, p, outlet)
	if errors.Is(err, payroll.ErrRunPosted) {
		writeError(w, http.StatusConflict, "run_posted", err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "approval_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "rejected", "count": n, "payment_period": p.Format("2006-01")})
}

// RunStatus reports where a period's run is: approval, posting and payment, and which actions
// are open (GET /hrm/payroll/run-status?payment_period=YYYY-MM).
func (h *PayrollHandler) RunStatus(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	p, outlet, ok := runTarget(w, scope, commandBody{PaymentPeriod: r.URL.Query().Get("payment_period"), OutletID: r.URL.Query().Get("outlet_id")})
	if !ok {
		return
	}
	st, err := h.svc.GetRunStatus(r.Context(), scope.TenantID, p, outlet)
	if err != nil {
		h.log.Error("payroll run status", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load run status")
		return
	}
	st.CanDelete = st.CanDelete && isPlatformOwner(scope)
	writeJSON(w, http.StatusOK, st)
}

// RunCoverage compares the payslips of a month with what a run for everybody gives now
// (GET /hrm/payroll/run-coverage?payment_period=YYYY-MM&outlet_id=).
func (h *PayrollHandler) RunCoverage(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	p, outlet, ok := runTarget(w, scope, commandBody{PaymentPeriod: r.URL.Query().Get("payment_period"), OutletID: r.URL.Query().Get("outlet_id")})
	if !ok {
		return
	}
	c, err := h.svc.RunCoverage(r.Context(), scope.TenantID, p, outlet, time.Now())
	if err != nil {
		writeServiceError(w, h.log, err, "compare the payslips with the payroll")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// PayrollMonths lists the payroll months with their totals (GET /hrm/payroll/months). It takes the
// search and the people filters of the payslip list.
func (h *PayrollHandler) PayrollMonths(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	f := payroll.PayslipFilter{People: peopleFilter(r, scope)}
	if p, has := parsePeriod(r.URL.Query().Get("payment_period")); has {
		f.Period = &p
	}
	months, err := h.svc.PayrollMonths(r.Context(), scope.TenantID, f)
	if err != nil {
		writeServiceError(w, h.log, err, "list the payroll months")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": months, "total": len(months)})
}

// deleteRun removes a month's payslips and everything the run wrote, so it can be run fresh.
func (h *PayrollHandler) deleteRun(w http.ResponseWriter, r *http.Request, scope RequestScope, body commandBody) {
	p, outlet, ok := runTarget(w, scope, body)
	if !ok {
		return
	}
	gone, err := h.svc.DeleteRun(r.Context(), scope.TenantID, p, outlet, scope.UserID)
	if err != nil {
		writeServiceError(w, h.log, err, "delete the payroll run")
		return
	}
	h.log.Info("audit: payroll run deleted", zap.String("tenant_id", scope.TenantID.String()), zap.String("user_id", scope.UserID.String()),
		zap.String("month", p.Format("2006-01")), zap.String("outlet_id", outlet.String()), zap.Int("payslips", gone.Payslips))
	writeJSON(w, http.StatusOK, gone)
}

// reverse reverses a posted, unpaid payroll batch (emits erp.payroll.reversed for the treasury
// GL reversal).
func (h *PayrollHandler) reverse(w http.ResponseWriter, r *http.Request, scope RequestScope, body commandBody) {
	if h.disburser == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "disbursement not configured")
		return
	}
	p, outlet, ok := runTarget(w, scope, body)
	if !ok {
		return
	}
	res, err := h.disburser.Reverse(r.Context(), payroll.DisburseParams{TenantID: scope.TenantID, OutletID: outlet, Period: p})
	switch {
	case errors.Is(err, payroll.ErrNothingToReverse), errors.Is(err, payroll.ErrBatchPaid):
		writeError(w, http.StatusConflict, "cannot_reverse", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "reverse_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *PayrollHandler) disburse(w http.ResponseWriter, r *http.Request, scope RequestScope, body commandBody) {
	if h.disburser == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "disbursement not configured")
		return
	}
	p, outlet, ok := runTarget(w, scope, body)
	if !ok {
		return
	}
	res, err := h.disburser.Disburse(r.Context(), payroll.DisburseParams{TenantID: scope.TenantID, OutletID: outlet, Period: p})
	switch {
	case errors.Is(err, payroll.ErrRunNotApproved), errors.Is(err, payroll.ErrPostingInProgress):
		writeError(w, http.StatusConflict, "not_approved", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "disburse_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- Advances / loss-damages / claims ----

type recoverableBody struct {
	Employee         string  `json:"employee"`
	EmployeeID       string  `json:"employee_id"`
	Amount           string  `json:"amount"`
	Description      *string `json:"description"`
	Reason           *string `json:"reason"`
	Date             string  `json:"date"`
	IsActive         *bool   `json:"is_active"`
	NoOfInstallments int     `json:"no_of_installments"`
}

func (b recoverableBody) toInput() (payroll.RecoverableInput, error) {
	in := payroll.RecoverableInput{IsActive: b.IsActive, NoOfInstallments: b.NoOfInstallments}
	empStr := b.EmployeeID
	if empStr == "" {
		empStr = b.Employee
	}
	if empStr != "" {
		eid, err := uuid.Parse(empStr)
		if err != nil {
			return in, errBadEmployee
		}
		in.EmployeeID = eid
	}
	if b.Amount != "" {
		amt, err := decimal.NewFromString(b.Amount)
		if err != nil {
			return in, errBadAmount
		}
		in.Amount = amt
	}
	// The short reason is what the lists show; the longer notes are kept when no reason is given. A
	// text sent empty clears it, one not sent stays.
	in.Description = b.Reason
	if b.Description != nil && (b.Reason == nil || strings.TrimSpace(*b.Reason) == "") {
		in.Description = b.Description
	}
	if b.Date != "" {
		if d, err := parseDate(b.Date); err == nil {
			in.IssueDate = &d
		}
	}
	return in, nil
}

var errBadAmount = contractError{"invalid amount (must be a decimal string)"}

// recoverableStatus maps the approved/is_active flag pair to a tab status string.
func recoverableStatus(approved, isActive bool) string {
	switch {
	case approved && isActive:
		return "scheduled"
	case approved:
		return "approved"
	case isActive:
		return "pending"
	default:
		return "disapproved"
	}
}

func advanceView(a *ent.Advance, name string) map[string]any {
	v := map[string]any{
		"id":              a.ID,
		"employee":        a.EmployeeID,
		"employee_id":     a.EmployeeID,
		"employee_name":   name,
		"amount":          a.AmountIssued.StringFixed(2),
		"amount_repaid":   a.AmountRepaid.StringFixed(2),
		"approved":        a.Approved,
		"is_active":       a.IsActive,
		"status":          recoverableStatus(a.Approved, a.IsActive),
		"repay_option_id": a.RepayOptionID,
		"created_at":      a.CreatedAt.Format(time.RFC3339),
		"date":            a.CreatedAt.Format("2006-01-02"),
	}
	if a.IssueDate != nil {
		v["date"] = a.IssueDate.Format("2006-01-02")
	}
	if reason, _ := a.Metadata["reason"].(string); reason != "" {
		v["reason"] = reason
	}
	return v
}

// payrollList reads who a payroll list shows (see peopleOf), its status and its dates.
func payrollList(w http.ResponseWriter, r *http.Request) (RequestScope, payroll.ListFilter, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return scope, payroll.ListFilter{}, false
	}
	who, ok := peopleOf(w, r, scope, hasPermission(scope, permPayrollView))
	f := payroll.ListFilter{People: who, Status: r.URL.Query().Get("status")}
	f.From, f.To = dateRangeParams(r)
	return scope, f, ok
}

func (h *PayrollHandler) ListAdvances(w http.ResponseWriter, r *http.Request) {
	scope, f, ok := payrollList(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.ListAdvances(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list advances")
		return
	}
	writePaginated(w, h.advanceViews(r.Context(), scope.TenantID, rows...), total, p)
}

// advanceViews is advanceView for several rows, with the names and installment plans loaded together.
func (h *PayrollHandler) advanceViews(ctx context.Context, tenantID uuid.UUID, rows ...*ent.Advance) []map[string]any {
	ids := make([]uuid.UUID, len(rows))
	for i, a := range rows {
		ids[i] = a.EmployeeID
	}
	people := h.svc.EmployeeLabels(ctx, tenantID, ids)
	out := make([]map[string]any, len(rows))
	for i, a := range rows {
		out[i] = advanceView(a, people[a.EmployeeID].Name)
	}
	return h.withRepayPlans(ctx, tenantID, out...)
}

func (h *PayrollHandler) CreateAdvance(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	in, ok := h.decodeRecoverable(w, r)
	if !ok {
		return
	}
	in.ApprovedBy = approvedOnSave(r, scope, in.EmployeeID)
	a, err := h.svc.CreateAdvance(r.Context(), scope.TenantID, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the advance")
		return
	}
	writeJSON(w, http.StatusCreated, h.advanceViews(r.Context(), scope.TenantID, a)[0])
}

func (h *PayrollHandler) UpdateAdvance(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	in, ok := h.decodeRecoverable(w, r)
	if !ok {
		return
	}
	in.EditorEmployeeID = ownEmployeeID(r, scope)
	a, err := h.svc.UpdateAdvance(r.Context(), scope.TenantID, id, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the advance")
		return
	}
	writeJSON(w, http.StatusOK, h.advanceViews(r.Context(), scope.TenantID, a)[0])
}

func (h *PayrollHandler) DeleteAdvance(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteAdvance(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "delete the advance")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// withRepayPlans adds each advance or loss view's installment plan, loaded in one query:
// no_of_installments and the per-installment amount. A record without a plan is recovered
// in one installment of the full amount. A failed lookup leaves the views as they are.
func (h *PayrollHandler) withRepayPlans(ctx context.Context, tenantID uuid.UUID, views ...map[string]any) []map[string]any {
	var ids []uuid.UUID
	for _, v := range views {
		if id, ok := v["repay_option_id"].(*uuid.UUID); ok && id != nil {
			ids = append(ids, *id)
		}
	}
	plans, err := h.svc.RepayPlans(ctx, tenantID, ids)
	if err != nil {
		h.log.Warn("repay plans not loaded", zap.Error(err))
		return views
	}
	for _, v := range views {
		v["no_of_installments"], v["installment_amount"] = 1, v["amount"]
		if id, ok := v["repay_option_id"].(*uuid.UUID); ok && id != nil {
			if p := plans[*id]; p != nil && p.NoOfInstallments > 1 {
				v["no_of_installments"] = p.NoOfInstallments
				v["installment_amount"] = p.InstallmentAmount.StringFixed(2)
			}
		}
	}
	return views
}

func lossDamageView(l *ent.LossAndDamage, name string) map[string]any {
	v := map[string]any{
		"id":              l.ID,
		"employee":        l.EmployeeID,
		"employee_id":     l.EmployeeID,
		"employee_name":   name,
		"amount":          l.DamageAmount.StringFixed(2),
		"amount_repaid":   l.AmountRepaid.StringFixed(2),
		"approved":        l.Approved,
		"is_active":       l.IsActive,
		"status":          recoverableStatus(l.Approved, l.IsActive),
		"repay_option_id": l.RepayOptionID,
		"created_at":      l.CreatedAt.Format(time.RFC3339),
		"date":            l.CreatedAt.Format("2006-01-02"),
	}
	if l.Description != nil {
		v["reason"], v["description"] = *l.Description, *l.Description
	}
	if l.IssueDate != nil {
		v["date"] = l.IssueDate.Format("2006-01-02")
	}
	return v
}

func (h *PayrollHandler) ListLossDamages(w http.ResponseWriter, r *http.Request) {
	scope, f, ok := payrollList(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.ListLossDamages(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list loss-damages")
		return
	}
	writePaginated(w, h.lossDamageViews(r.Context(), scope.TenantID, rows...), total, p)
}

// lossDamageViews is advanceViews for losses and damages.
func (h *PayrollHandler) lossDamageViews(ctx context.Context, tenantID uuid.UUID, rows ...*ent.LossAndDamage) []map[string]any {
	ids := make([]uuid.UUID, len(rows))
	for i, l := range rows {
		ids[i] = l.EmployeeID
	}
	people := h.svc.EmployeeLabels(ctx, tenantID, ids)
	out := make([]map[string]any, len(rows))
	for i, l := range rows {
		out[i] = lossDamageView(l, people[l.EmployeeID].Name)
	}
	return h.withRepayPlans(ctx, tenantID, out...)
}

func (h *PayrollHandler) CreateLossDamage(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	in, ok := h.decodeRecoverable(w, r)
	if !ok {
		return
	}
	in.ApprovedBy = approvedOnSave(r, scope, in.EmployeeID)
	l, err := h.svc.CreateLossDamage(r.Context(), scope.TenantID, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the loss")
		return
	}
	writeJSON(w, http.StatusCreated, h.lossDamageViews(r.Context(), scope.TenantID, l)[0])
}

func (h *PayrollHandler) UpdateLossDamage(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	in, ok := h.decodeRecoverable(w, r)
	if !ok {
		return
	}
	in.EditorEmployeeID = ownEmployeeID(r, scope)
	l, err := h.svc.UpdateLossDamage(r.Context(), scope.TenantID, id, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the loss")
		return
	}
	writeJSON(w, http.StatusOK, h.lossDamageViews(r.Context(), scope.TenantID, l)[0])
}

func (h *PayrollHandler) DeleteLossDamage(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteLossDamage(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "delete the record")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *PayrollHandler) decodeRecoverable(w http.ResponseWriter, r *http.Request) (payroll.RecoverableInput, bool) {
	var body recoverableBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return payroll.RecoverableInput{}, false
	}
	in, err := body.toInput()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return payroll.RecoverableInput{}, false
	}
	return in, true
}

// ---- Claims ----

type claimBody struct {
	Employee   string `json:"employee"`
	EmployeeID string `json:"employee_id"`
	Amount     string `json:"amount"`
	ClaimType  string `json:"claim_type"`
	Category   string `json:"category"`
	Date       string `json:"date"`
	Taxable    *bool  `json:"taxable"`
	// "" takes the project or the cost centre off the claim.
	ProjectID    *string `json:"project_id"`
	CostCenterID *string `json:"cost_center_id"`
	// Description, days and daily rate are kept in the claim's metadata; "" or 0 clears them. The days
	// of a per diem say how much of it is free of tax.
	Description *string          `json:"description"`
	Days        *decimal.Decimal `json:"days"`
	DailyRate   *decimal.Decimal `json:"daily_rate"`
}

func (b claimBody) toInput() (payroll.ClaimInput, error) {
	in := payroll.ClaimInput{}
	empStr := b.EmployeeID
	if empStr == "" {
		empStr = b.Employee
	}
	if empStr != "" {
		eid, err := uuid.Parse(empStr)
		if err != nil {
			return in, errBadEmployee
		}
		in.EmployeeID = eid
	}
	if b.Amount != "" {
		amt, err := decimal.NewFromString(b.Amount)
		if err != nil {
			return in, errBadAmount
		}
		in.Amount = amt
	}
	in.Category = b.Category
	in.ClaimType = b.ClaimType
	if in.Category == "" {
		in.Category = b.ClaimType
	}
	in.Taxable = b.Taxable
	in.Description, in.Days, in.DailyRate = b.Description, b.Days, b.DailyRate
	in.ProjectID, in.CostCenterID = refChange(b.ProjectID), refChange(b.CostCenterID)
	if b.Date != "" {
		if d, err := parseDate(b.Date); err == nil {
			in.ApplicationDate = &d
		}
	}
	return in, nil
}

// refChange reads a reference a form may change: not sent or unreadable keeps it (nil), "" clears it
// (uuid.Nil).
func refChange(s *string) *uuid.UUID {
	if s == nil {
		return nil
	}
	if strings.TrimSpace(*s) == "" {
		return &uuid.UUID{}
	}
	id, err := uuid.Parse(*s)
	if err != nil {
		return nil
	}
	return &id
}

func (h *PayrollHandler) claimView(c *ent.ExpenseClaim, name string) map[string]any {
	v := map[string]any{
		"id":            c.ID,
		"employee":      c.EmployeeID,
		"employee_id":   c.EmployeeID,
		"employee_name": name,
		"amount":        c.Amount.StringFixed(2),
		"claim_type":    c.ClaimType,
		"category":      c.Category,
		"taxable":       c.Taxable,
		"approved":      c.Approved,
		"status":        claimStatus(c),
		"is_paid":       c.IsPaid,
		"created_at":    c.CreatedAt.Format(time.RFC3339),
	}
	if c.ProjectID != nil {
		v["project_id"] = c.ProjectID
	}
	if c.CostCenterID != nil {
		v["cost_center_id"] = c.CostCenterID
	}
	if c.ApplicationDate != nil {
		v["date"] = c.ApplicationDate.Format("2006-01-02")
	}
	if c.AttachmentURL != nil {
		// Receipts are private: a short-lived presigned link (an older external link is kept).
		v["attachment_url"] = h.media.URL(*c.AttachmentURL)
	}
	for _, k := range []string{"description", "days", "daily_rate"} {
		if val, ok := c.Metadata[k]; ok {
			v[k] = val
		}
	}
	// Claims raised by another service (POST /hrm/claims/external) say where they came from and
	// what the trip was, so HR can see a logistics per diem next to the trip it pays for.
	if src, _ := c.Metadata["source"].(string); src != "" {
		v["source"] = src
		trip := map[string]any{}
		for _, k := range []string{"days", "daily_rate", "distance_km", "started_at", "ended_at", "reference"} {
			if val, ok := c.Metadata[k]; ok {
				trip[k] = val
			}
		}
		if len(trip) > 0 {
			v["source_details"] = trip
		}
	}
	return v
}

func claimStatus(c *ent.ExpenseClaim) string {
	switch {
	case c.IsPaid:
		return "paid"
	case c.Approved:
		return "approved"
	default:
		return "pending"
	}
}

func (h *PayrollHandler) ListClaims(w http.ResponseWriter, r *http.Request) {
	scope, f, ok := payrollList(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.ListClaims(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list claims")
		return
	}
	ids := make([]uuid.UUID, len(rows))
	for i, c := range rows {
		ids[i] = c.EmployeeID
	}
	people := h.svc.EmployeeLabels(r.Context(), scope.TenantID, ids)
	out := make([]map[string]any, len(rows))
	for i, c := range rows {
		out[i] = h.claimView(c, people[c.EmployeeID].Name)
	}
	writePaginated(w, out, total, p)
}

func (h *PayrollHandler) GetClaim(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	c, err := h.svc.GetClaim(r.Context(), scope.TenantID, id)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "claim not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch claim")
		return
	}
	if !mayOpenRecordOf(w, r, scope, hasPermission(scope, permPayrollView), c.EmployeeID) {
		return
	}
	name, _ := h.svc.EmployeeLabel(r.Context(), scope.TenantID, c.EmployeeID)
	writeJSON(w, http.StatusOK, h.claimView(c, name))
}

// ---- Casual labour ----

type casualPaymentBody struct {
	SettlementMode      string `json:"settlement_mode"`
	EmployeeID          string `json:"employee_id"`
	WorkerName          string `json:"worker_name"`
	WorkerIDNumber      string `json:"worker_id_number"`
	WorkerPhone         string `json:"worker_phone"`
	EngagedByEmployeeID string `json:"engaged_by_employee_id"`
	ImprestAdvanceID    string `json:"imprest_advance_id"`
	WageType            string `json:"wage_type"`
	Quantity            string `json:"quantity"`
	Rate                string `json:"rate"`
	Amount              string `json:"amount"` // lump-sum convenience: maps to rate with quantity 1
	TaskDescription     string `json:"task_description"`
	WorkDate            string `json:"work_date"`
	PaymentDate         string `json:"payment_date"`
	PayrollMonth        string `json:"payroll_month"`
	ProjectID           string `json:"project_id"`
	CostCenterID        string `json:"cost_center_id"`
	PaymentOption       string `json:"payment_option"`
	// Repeat is "monthly" or blank. A form that does not send it leaves it as it is.
	Repeat      *string `json:"repeat"`
	RepeatUntil string  `json:"repeat_until"` // YYYY-MM
}

func casualUUIDPtr(s string) *uuid.UUID {
	if id, err := uuid.Parse(s); err == nil {
		return &id
	}
	return nil
}

func casualDatePtr(s string) *time.Time {
	if s == "" {
		return nil
	}
	if t, err := parseDate(s); err == nil {
		return &t
	}
	if t, ok := parsePeriod(s); ok {
		return &t
	}
	return nil
}

func (b casualPaymentBody) toInput() payroll.CasualPaymentInput {
	in := payroll.CasualPaymentInput{
		SettlementMode: b.SettlementMode, WageType: b.WageType,
		WorkerName: b.WorkerName, WorkerIDNumber: b.WorkerIDNumber, WorkerPhone: b.WorkerPhone,
		TaskDescription: b.TaskDescription, PaymentOption: b.PaymentOption,
		EmployeeID:          casualUUIDPtr(b.EmployeeID),
		EngagedByEmployeeID: casualUUIDPtr(b.EngagedByEmployeeID),
		ImprestAdvanceID:    casualUUIDPtr(b.ImprestAdvanceID),
		ProjectID:           casualUUIDPtr(b.ProjectID),
		CostCenterID:        casualUUIDPtr(b.CostCenterID),
		WorkDate:            casualDatePtr(b.WorkDate),
		PaymentDate:         casualDatePtr(b.PaymentDate),
		PayrollMonth:        casualDatePtr(b.PayrollMonth),
	}
	if b.Repeat != nil {
		in.Repeat = &payroll.Repeat{Every: *b.Repeat, Until: b.RepeatUntil}
	}
	in.Quantity, _ = decimal.NewFromString(b.Quantity)
	in.Rate, _ = decimal.NewFromString(b.Rate)
	// Lump-sum convenience: a flat amount with no rate → rate=amount, quantity 1.
	if in.Rate.IsZero() && b.Amount != "" {
		if amt, err := decimal.NewFromString(b.Amount); err == nil {
			in.Rate = amt
			in.Quantity = decimal.NewFromInt(1)
			if in.WageType == "" {
				in.WageType = "lump_sum"
			}
		}
	}
	return in
}

// casualPaymentViews shows payments with the names of the people on them and when they come back.
func (h *PayrollHandler) casualPaymentViews(ctx context.Context, tenantID uuid.UUID, rows ...*ent.CasualPayment) []map[string]any {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, c := range rows {
		for _, id := range []*uuid.UUID{c.EmployeeID, c.EngagedByEmployeeID} {
			if id != nil {
				ids = append(ids, *id)
			}
		}
	}
	names := h.svc.EmployeeLabels(ctx, tenantID, ids)
	month, err := h.svc.PayrollMonth(ctx, tenantID, time.Now())
	if err != nil {
		h.log.Warn("casual payments: the current month", zap.Error(err))
		month = firstOfThisMonth()
	}
	out := make([]map[string]any, len(rows))
	for i, c := range rows {
		out[i] = casualPaymentView(c, names, month)
	}
	return out
}

func casualPaymentView(c *ent.CasualPayment, names map[uuid.UUID]payroll.PersonLabel, month time.Time) map[string]any {
	repeat := payroll.RepeatOf(c)
	v := map[string]any{
		"id": c.ID, "settlement_mode": string(c.SettlementMode), "wage_type": string(c.WageType),
		"worker_name": c.WorkerName, "worker_phone": c.WorkerPhone, "worker_id_number": c.WorkerIDNumber,
		"quantity": c.Quantity.String(), "rate": c.Rate.StringFixed(2),
		"amount": c.Amount.StringFixed(2), "payment_option": c.PaymentOption,
		"task_description": c.TaskDescription, "status": string(c.Status),
		"created_at": c.CreatedAt.Format(time.RFC3339),
		"repeat":     repeat.Every, "repeat_until": repeat.Until,
		"repeat_next": payroll.NextCopy(c, month), "repeated_from": payroll.RepeatedFrom(c),
	}
	if c.PayrollMonth != nil {
		v["payroll_month"] = c.PayrollMonth.Format("2006-01-02")
	}
	if c.PaymentDate != nil {
		v["payment_date"] = c.PaymentDate.Format("2006-01-02")
	}
	if c.WorkDate != nil {
		v["work_date"] = c.WorkDate.Format("2006-01-02")
	}
	if c.ProjectID != nil {
		v["project_id"] = c.ProjectID
	}
	if c.CostCenterID != nil {
		v["cost_center_id"] = c.CostCenterID
	}
	if c.EngagedByEmployeeID != nil {
		v["engaged_by_employee_id"] = c.EngagedByEmployeeID
		v["engaged_by_name"] = names[*c.EngagedByEmployeeID].Name
	}
	if c.EmployeeID != nil {
		v["employee_id"] = c.EmployeeID
		if who, ok := names[*c.EmployeeID]; ok {
			v["employee_name"], v["employee_number"] = who.Name, who.Number
		}
	}
	if v["employee_name"] == nil && c.WorkerName != "" {
		v["employee_name"] = c.WorkerName
	}
	return v
}

func casualFilter(r *http.Request, scope RequestScope) payroll.CasualPaymentFilter {
	q := r.URL.Query()
	return payroll.CasualPaymentFilter{
		People:         peopleFilter(r, scope),
		ProjectID:      optionalUUIDParam(r, "project_id"),
		SettlementMode: q.Get("settlement_mode"),
		WageType:       q.Get("wage_type"),
		PayrollMonth:   casualDatePtr(q.Get("payroll_month")),
		Status:         q.Get("status"),
		Repeat:         q.Get("repeat"),
	}
}

func (h *PayrollHandler) ListCasualPayments(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	p := pagination.Parse(r)
	f := casualFilter(r, scope)
	rows, total, err := h.svc.ListCasualPayments(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list casual payments")
		return
	}
	totalIssued, err := h.svc.CasualTotalIssued(r.Context(), scope.TenantID, f)
	if err != nil {
		writeServiceError(w, h.log, err, "add up the payments")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": h.casualPaymentViews(r.Context(), scope.TenantID, rows...), "count": total, "total_issued": totalIssued.StringFixed(2),
		"limit": p.Limit, "offset": p.Offset,
	})
}

func (h *PayrollHandler) CreateCasualPayment(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var body casualPaymentBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	c, err := h.svc.CreateCasualPayment(r.Context(), scope.TenantID, body.toInput())
	if err != nil {
		writeServiceError(w, h.log, err, "save the payment")
		return
	}
	writeJSON(w, http.StatusCreated, h.casualPaymentViews(r.Context(), scope.TenantID, c)[0])
}

func (h *PayrollHandler) UpdateCasualPayment(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var body casualPaymentBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	c, err := h.svc.UpdateCasualPayment(r.Context(), scope.TenantID, id, body.toInput())
	if err != nil {
		writeServiceError(w, h.log, err, "save the payment")
		return
	}
	if c.Status != casualpayment.StatusPending {
		h.log.Info("payment details of an approved casual payment changed", zap.String("payment", c.ID.String()), zap.String("by", scope.UserID.String()))
	}
	writeJSON(w, http.StatusOK, h.casualPaymentViews(r.Context(), scope.TenantID, c)[0])
}

func (h *PayrollHandler) ApproveCasualPayment(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	c, err := h.svc.ApproveCasualPayment(r.Context(), scope.TenantID, id, scope.UserID)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "record not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to approve")
		return
	}
	writeJSON(w, http.StatusOK, h.casualPaymentViews(r.Context(), scope.TenantID, c)[0])
}

func (h *PayrollHandler) DeleteCasualPayment(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteCasualPayment(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "delete the payment")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// ApproveClaim approves a claim and emits erp.expense_claim.approved for treasury GL posting.
func (h *PayrollHandler) ApproveClaim(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	// A budget set to Stop blocks approval; an approver with approvals.decide may push it through
	// with ?override_budget=true (the same approver rule inventory applies to purchase orders).
	override := strings.EqualFold(r.URL.Query().Get("override_budget"), "true") && hasPermission(scope, permApprovalDecide)
	by := payroll.Decider{UserID: scope.UserID, EmployeeID: ownEmployeeID(r, scope)}
	c, err := h.svc.ApproveClaim(r.Context(), scope.TenantID, id, by, override)
	var over *payroll.OverBudgetError
	if errors.As(err, &over) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"code":    "over_budget",
			"error":   "over_budget",
			"message": "Approving this claim would exceed a budget set to stop. An approver can approve it over budget.",
			"budget":  over.Result,
		})
		return
	}
	if err != nil {
		writeServiceError(w, h.log, err, "approve the claim")
		return
	}
	name, _ := h.svc.EmployeeLabel(r.Context(), scope.TenantID, c.EmployeeID)
	writeJSON(w, http.StatusOK, h.claimView(c, name))
}

func (h *PayrollHandler) CreateClaim(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var body claimBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	in, err := body.toInput()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	c, err := h.svc.CreateClaim(r.Context(), scope.TenantID, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	name, _ := h.svc.EmployeeLabel(r.Context(), scope.TenantID, c.EmployeeID)
	writeJSON(w, http.StatusCreated, h.claimView(c, name))
}

func (h *PayrollHandler) UpdateClaim(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var body claimBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	in, err := body.toInput()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	c, err := h.svc.UpdateClaim(r.Context(), scope.TenantID, id, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the claim")
		return
	}
	name, _ := h.svc.EmployeeLabel(r.Context(), scope.TenantID, c.EmployeeID)
	writeJSON(w, http.StatusOK, h.claimView(c, name))
}

func (h *PayrollHandler) DeleteClaim(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteClaim(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "delete the claim")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
