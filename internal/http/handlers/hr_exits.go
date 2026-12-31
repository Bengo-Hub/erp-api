package handlers

import (
	"net/http"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/exits"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/platform/signatures"
)

// Exit permissions. The amounts of a final pay also need hrm.payroll.view.
const (
	permExitView   = "hrm.exit.view"
	permExitManage = "hrm.exit.manage"
)

// ExitsHandler serves /api/v1/hrm/exits: people leaving, their clearance, final pay and certificate.
type ExitsHandler struct {
	log *zap.Logger
	svc *exits.Service
	doc docRenderer
	who signers
}

func NewExitsHandler(log *zap.Logger, svc *exits.Service, tpl *doctemplates.Service, emp *employees.Service, branding *platformauth.BrandingClient) *ExitsHandler {
	return &ExitsHandler{log: log.Named("hrm.exits"), svc: svc, doc: docRenderer{emp: emp, tpl: tpl, branding: branding}}
}

// WithSignatures puts the name and signature of whoever issues it on a certificate of service.
func (h *ExitsHandler) WithSignatures(orm *ent.Client, s *signatures.Service) *ExitsHandler {
	h.who = signers{log: h.log, orm: orm, signatures: s}
	return h
}

func (h *ExitsHandler) RegisterRoutes(r chi.Router) {
	r.Route("/hrm/exits", func(er chi.Router) {
		er.Get("/", h.List)
		er.Post("/", h.Open)
		er.Get("/summary", h.Summary)

		// Self-service: no HR permission, always the caller's own record.
		er.Get("/me", h.MyExit)
		er.Post("/me", h.Resign)
		er.Delete("/me", h.WithdrawResignation)
		er.Get("/my-clearances", h.MyClearances)
		er.Put("/my-clearances/{id}", h.AnswerClearance)

		er.Put("/clearances/{id}", h.UpdateClearance)
		er.Delete("/clearances/{id}", h.RemoveClearance)
		er.Post("/clearances/{id}/charge", h.ChargeClearance)

		er.Get("/{id}", h.Get)
		er.Put("/{id}", h.Update)
		er.Post("/{id}/accept", h.Accept)
		er.Post("/{id}/cancel", h.Cancel)
		er.Post("/{id}/close", h.Close)
		er.Put("/{id}/interview", h.SaveInterview)
		er.Post("/{id}/clearances", h.AddClearance)
		er.Get("/{id}/final-pay", h.ProposeFinalPay)
		er.Post("/{id}/final-pay/preview", h.PreviewFinalPay)
		er.Post("/{id}/final-pay/confirm", h.ConfirmFinalPay)
		er.Post("/{id}/final-pay/reopen", h.ReopenFinalPay)
		er.Get("/{id}/certificate", h.Certificate)
	})
}

func (h *ExitsHandler) viewer(w http.ResponseWriter, r *http.Request) (RequestScope, bool) {
	scope, ok := scopeFromRequest(w, r)
	return scope, ok && requirePermission(w, scope, permExitView)
}

func (h *ExitsHandler) manager(w http.ResponseWriter, r *http.Request) (RequestScope, bool) {
	scope, ok := scopeFromRequest(w, r)
	return scope, ok && requirePermission(w, scope, permExitManage)
}

// payManager may see and confirm the amounts of a final pay.
func (h *ExitsHandler) payManager(w http.ResponseWriter, r *http.Request) (RequestScope, bool) {
	scope, ok := h.manager(w, r)
	return scope, ok && requirePermission(w, scope, permPayrollView)
}

// send writes one exit without the amounts for a caller who may not see payroll.
func (h *ExitsHandler) send(w http.ResponseWriter, scope RequestScope, status int, d *exits.Detail, err error, what string) {
	if err != nil {
		writeServiceError(w, h.log, err, what)
		return
	}
	if d.FinalPay != nil && !hasPermission(scope, permPayrollView) {
		d.FinalPay = nil
	}
	writeJSON(w, status, d)
}

func actingUser(scope RequestScope) *uuid.UUID {
	if scope.UserID == uuid.Nil {
		return nil
	}
	id := scope.UserID
	return &id
}

// List returns exits, filtered by ?status=, ?kind=, the last working day (?from=, ?to=) and the
// people filters.
func (h *ExitsHandler) List(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := exits.Filter{Status: q.Get("status"), Kind: q.Get("kind"), People: peopleFilter(r, scope)}
	f.From, f.To = dateRangeParams(r)
	p := pagination.Parse(r)
	rows, total, err := h.svc.List(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeServiceError(w, h.log, err, "list exits")
		return
	}
	writePaginated(w, rows, total, p)
}

// Summary counts the exits that wait for something.
func (h *ExitsHandler) Summary(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	c, err := h.svc.Summary(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "count exits")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *ExitsHandler) Get(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), scope.TenantID, id)
	h.send(w, scope, http.StatusOK, d, err, "load the exit")
}

type exitBody struct {
	EmployeeID     string `json:"employee_id"`
	Kind           string `json:"kind"`
	NoticeDate     string `json:"notice_date"`
	LastWorkingDay string `json:"last_working_day"`
	Reason         string `json:"reason"`
}

func (b exitBody) input(w http.ResponseWriter) (exits.Input, bool) {
	in := exits.Input{Kind: b.Kind, Reason: strings.TrimSpace(b.Reason)}
	last, ok := dayField(w, b.LastWorkingDay, "last_working_day")
	if !ok {
		return in, false
	}
	if last != nil {
		in.LastWorkingDay = *last
	}
	in.NoticeDate, ok = dayField(w, b.NoticeDate, "notice_date")
	return in, ok
}

// dayField reads an optional date (YYYY-MM-DD); a wrong one answers 400.
func dayField(w http.ResponseWriter, raw, name string) (*time.Time, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, true
	}
	t, err := parseDate(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", name+" must be YYYY-MM-DD")
		return nil, false
	}
	return &t, true
}

// Open starts an exit for a member of staff.
func (h *ExitsHandler) Open(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	var body exitBody
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	in, ok := body.input(w)
	if !ok {
		return
	}
	if in.EmployeeID, ok = bodyEmployeeID(w, body.EmployeeID); !ok {
		return
	}
	d, err := h.svc.Open(r.Context(), scope.TenantID, in, actingUser(scope))
	h.send(w, scope, http.StatusCreated, d, err, "start the exit")
}

func (h *ExitsHandler) Update(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body exitBody
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	in, ok := body.input(w)
	if !ok {
		return
	}
	d, err := h.svc.Update(r.Context(), scope.TenantID, id, in)
	h.send(w, scope, http.StatusOK, d, err, "change the exit")
}

// Accept agrees to a resignation, with another last working day when one is sent.
func (h *ExitsHandler) Accept(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body struct {
		LastWorkingDay string `json:"last_working_day"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	last, ok := dayField(w, body.LastWorkingDay, "last_working_day")
	if !ok {
		return
	}
	d, err := h.svc.Accept(r.Context(), scope.TenantID, id, last)
	h.send(w, scope, http.StatusOK, d, err, "accept the resignation")
}

func (h *ExitsHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	d, err := h.svc.Cancel(r.Context(), scope.TenantID, id, strings.TrimSpace(body.Reason))
	h.send(w, scope, http.StatusOK, d, err, "cancel the exit")
}

// Close marks the person as left now, once the last working day has passed.
func (h *ExitsHandler) Close(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Close(r.Context(), scope.TenantID, id)
	h.send(w, scope, http.StatusOK, d, err, "close the exit")
}

func (h *ExitsHandler) SaveInterview(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body schema.ExitInterview
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	d, err := h.svc.SaveInterview(r.Context(), scope.TenantID, id, body)
	h.send(w, scope, http.StatusOK, d, err, "save the interview")
}

// ---- Clearance ----

func (h *ExitsHandler) AddClearance(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body struct {
		Area  string `json:"area"`
		Title string `json:"title"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	d, err := h.svc.AddPoint(r.Context(), scope.TenantID, id, body.Area, body.Title)
	h.send(w, scope, http.StatusCreated, d, err, "add the clearance point")
}

type clearanceBody struct {
	Status *string `json:"status"`
	Note   *string `json:"note"`
	// ResponsibleID names an employee; "" takes the name off.
	ResponsibleID *string `json:"responsible_id"`
}

func (h *ExitsHandler) UpdateClearance(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body clearanceBody
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	in := exits.PointChange{Status: body.Status, Note: body.Note}
	if body.ResponsibleID != nil {
		who := uuid.Nil
		if raw := strings.TrimSpace(*body.ResponsibleID); raw != "" {
			var err error
			if who, err = uuid.Parse(raw); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid responsible_id")
				return
			}
		}
		in.ResponsibleID = &who
	}
	d, err := h.svc.UpdatePoint(r.Context(), scope.TenantID, id, in, actingUser(scope))
	h.send(w, scope, http.StatusOK, d, err, "change the clearance point")
}

func (h *ExitsHandler) RemoveClearance(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.svc.RemovePoint(r.Context(), scope.TenantID, id)
	h.send(w, scope, http.StatusOK, d, err, "remove the clearance point")
}

// ChargeClearance raises a loss and damage record that payroll recovers from the last pay. It
// takes money off a person, so it needs payroll management too.
func (h *ExitsHandler) ChargeClearance(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body struct {
		Amount decimal.Decimal `json:"amount"`
		Note   string          `json:"note"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	d, err := h.svc.Charge(r.Context(), scope.TenantID, id, body.Amount.Round(2), body.Note, actingUser(scope))
	h.send(w, scope, http.StatusCreated, d, err, "raise the charge")
}

// ---- Final pay ----

// ProposeFinalPay works out unused leave, notice, severance and service pay for HR to check.
func (h *ExitsHandler) ProposeFinalPay(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.payManager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	p, err := h.svc.Propose(r.Context(), scope.TenantID, id)
	if err != nil {
		writeServiceError(w, h.log, err, "work out the final pay")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type finalPayBody struct {
	Lines      []finalpay.Line  `json:"lines"`
	LumpSumTax *decimal.Decimal `json:"lump_sum_tax"`
}

func (h *ExitsHandler) PreviewFinalPay(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.payManager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body finalPayBody
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	p, err := h.svc.PreviewPay(r.Context(), scope.TenantID, id, exits.PayInput{Lines: body.Lines, LumpSumTax: body.LumpSumTax})
	if err != nil {
		writeServiceError(w, h.log, err, "preview the final pay")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ConfirmFinalPay releases the final pay to the next payroll run.
func (h *ExitsHandler) ConfirmFinalPay(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.payManager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body finalPayBody
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	d, err := h.svc.Confirm(r.Context(), scope.TenantID, id, exits.PayInput{Lines: body.Lines, LumpSumTax: body.LumpSumTax}, actingUser(scope))
	h.send(w, scope, http.StatusOK, d, err, "confirm the final pay")
}

func (h *ExitsHandler) ReopenFinalPay(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.payManager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Reopen(r.Context(), scope.TenantID, id)
	h.send(w, scope, http.StatusOK, d, err, "reopen the final pay")
}

// Certificate downloads the certificate of service (?format=pdf, the default, or docx).
func (h *ExitsHandler) Certificate(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" {
		format = doctemplates.FormatPDF
	}
	if wordExportRefused(w, r, scope.TenantID, format) {
		return
	}
	c, err := h.svc.Certificate(r.Context(), scope.TenantID, id)
	if err != nil {
		writeServiceError(w, h.log, err, "prepare the certificate")
		return
	}
	by := h.who.signatory(r.Context(), scope.TenantID, h.doc.emp, scope.UserID, c.HandledBy)
	body, in, err := h.doc.certificate(r.Context(), scope.TenantID, c, by)
	if err != nil {
		writeServiceError(w, h.log, err, "prepare the certificate")
		return
	}
	file, mime, err := exportDocument(format, in, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "format must be pdf or docx")
		return
	}
	streamDownload(w, file, mime, safeFilename(in.DocumentTitle()+" "+in.EmployeeName, format))
}

// ---- Self-service ----

// MyExit returns the caller's own exit, or {"exit": null}.
func (h *ExitsHandler) MyExit(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Own(r.Context(), scope.TenantID, emp)
	if err != nil {
		writeServiceError(w, h.log, err, "load your exit")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"exit": d})
}

// Resign sends the caller's resignation to HR.
func (h *ExitsHandler) Resign(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	var body exitBody
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	in, ok := body.input(w)
	if !ok {
		return
	}
	in.EmployeeID = emp
	d, err := h.svc.Resign(r.Context(), scope.TenantID, in, actingUser(scope))
	if err != nil {
		writeServiceError(w, h.log, err, "send your resignation")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"exit": d})
}

func (h *ExitsHandler) WithdrawResignation(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	if err := h.svc.Withdraw(r.Context(), scope.TenantID, emp); err != nil {
		writeServiceError(w, h.log, err, "withdraw your resignation")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// MyClearances lists the clearance points of leavers that wait for the caller.
func (h *ExitsHandler) MyClearances(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	rows, err := h.svc.MyPoints(r.Context(), scope.TenantID, emp)
	if err != nil {
		writeServiceError(w, h.log, err, "load your clearance points")
		return
	}
	writePagedSlice(w, rows, pagination.Parse(r))
}

func (h *ExitsHandler) AnswerClearance(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	if err := h.svc.AnswerPoint(r.Context(), scope.TenantID, id, emp, body.Status, body.Note, actingUser(scope)); err != nil {
		writeServiceError(w, h.log, err, "save the clearance point")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
