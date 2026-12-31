package handlers

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
)

// PayEmailsHandler serves /api/v1/hrm/payroll/pay-emails: who can be sent their papers about pay, the
// sending, and what became of every e-mail. When they go by themselves and what they say is the setting
// /hrm/payroll-settings/pay-emails.
type PayEmailsHandler struct {
	log *zap.Logger
	orm *ent.Client
	svc *payemails.Service
}

func NewPayEmailsHandler(log *zap.Logger, orm *ent.Client, svc *payemails.Service) *PayEmailsHandler {
	return &PayEmailsHandler{log: log.Named("pay_emails"), orm: orm, svc: svc}
}

func (h *PayEmailsHandler) RegisterRoutes(r chi.Router) {
	r.Get("/hrm/payroll/pay-emails", h.History)
	r.Post("/hrm/payroll/pay-emails", h.Send)
	r.Get("/hrm/payroll/pay-emails/recipients", h.Recipients)
	r.Post("/hrm/payroll/pay-emails/preview", h.Preview)
	r.Post("/hrm/payroll/pay-emails/send-now", h.SendNow)
	r.Post("/hrm/payroll/pay-emails/handed-over", h.HandOver)
	r.Put("/hrm/payroll/pay-emails/address", h.SetAddress)
	r.Post("/hrm/payroll/pay-emails/{id}/cancel", h.Cancel)
	r.Post("/hrm/payroll/pay-emails/{id}/resend", h.Resend)
}

func (h *PayEmailsHandler) viewer(w http.ResponseWriter, r *http.Request) (RequestScope, bool) {
	scope, ok := scopeFromRequest(w, r)
	return scope, ok && requirePermission(w, scope, permPayrollView)
}

func (h *PayEmailsHandler) manager(w http.ResponseWriter, r *http.Request) (RequestScope, bool) {
	scope, ok := scopeFromRequest(w, r)
	return scope, ok && requirePermission(w, scope, permPayrollManage)
}

// kindParam reads ?kind=, blank for all.
func kindParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	kind := r.URL.Query().Get("kind")
	if kind != "" && !slices.Contains(payemails.Kinds, kind) {
		writeError(w, http.StatusBadRequest, "bad_request", "kind must be one of "+strings.Join(payemails.Kinds, ", "))
		return "", false
	}
	return kind, true
}

// History is a page of the e-mails: ?payment_period, kind, status, trigger, from, to (dates of the
// company), search, and the filters every list of people has.
func (h *PayEmailsHandler) History(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	kind, ok := kindParam(w, r)
	if !ok {
		return
	}
	q, page := r.URL.Query(), pagination.Parse(r)
	who := peopleFilter(r, scope)
	who.Search = "" // the history has names of its own, for people without a staff record too
	f := payemails.HistoryFilter{Kind: kind, Status: q.Get("status"), Trigger: q.Get("trigger"), Search: strings.TrimSpace(q.Get("search")),
		People: who, Limit: page.Limit, Offset: page.Offset}
	if m, ok := parsePeriod(q.Get("payment_period")); ok {
		f.Month = &m
	}
	zone, err := attendance.CompanyZone(r.Context(), h.orm, scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "read the company's time zone")
		return
	}
	for name, at := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if q.Get(name) == "" {
			continue
		}
		day, err := time.ParseInLocation("2006-01-02", q.Get(name), zone)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", name+" must be a date like 2026-12-31")
			return
		}
		if name == "to" {
			day = day.AddDate(0, 0, 1)
		}
		*at = &day
	}
	rows, total, counts, err := h.svc.History(r.Context(), scope.TenantID, f)
	if err != nil {
		writeServiceError(w, h.log, err, "load the sent e-mails")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		pagination.Response[payemails.Entry]
		Counts map[string]int `json:"counts"`
	}{pagination.NewResponse(rows, total, page), counts})
}

// Recipients lists everybody who was paid in ?payment_period, with the last e-mail about it.
func (h *PayEmailsHandler) Recipients(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	kind, ok := kindParam(w, r)
	if !ok {
		return
	}
	month, ok := parsePeriod(r.URL.Query().Get("payment_period"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "payment_period is required")
		return
	}
	rows, err := h.svc.Recipients(r.Context(), scope.TenantID, month, kind, peopleFilter(r, scope))
	if err != nil {
		writeServiceError(w, h.log, err, "load the people paid in this month")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows, "total": len(rows), "payment_period": month.Format("2006-01")})
}

type payEmailOrder struct {
	Items   []payemails.Ref `json:"items"`
	Subject string          `json:"subject"`
	Message string          `json:"message"`
	SendAt  *time.Time      `json:"send_at"`
	Again   bool            `json:"again"`
}

func (h *PayEmailsHandler) Send(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	var b payEmailOrder
	if !decodePayEmail(w, r, &b) {
		return
	}
	o := payemails.Order{Items: b.Items, Subject: b.Subject, Message: b.Message, Again: b.Again, By: scope.UserID}
	if b.SendAt != nil {
		o.At = b.SendAt.UTC()
	}
	res, err := h.svc.Send(r.Context(), scope.TenantID, o)
	if err != nil {
		writeServiceError(w, h.log, err, "send the e-mails")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// Preview shows how an e-mail reads, for one paper or for a made-up person of an employment type.
func (h *PayEmailsHandler) Preview(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.viewer(w, r)
	if !ok {
		return
	}
	var b struct {
		payemails.Ref
		EmploymentType string `json:"employment_type"`
		Subject        string `json:"subject"`
		Message        string `json:"message"`
	}
	if !decodePayEmail(w, r, &b) {
		return
	}
	out, err := h.svc.Preview(r.Context(), scope.TenantID, b.Ref, b.EmploymentType, b.Subject, b.Message)
	if err != nil {
		writeServiceError(w, h.log, err, "preview the e-mail")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// SendNow lets everything that waits for a month go at once.
func (h *PayEmailsHandler) SendNow(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	var b struct {
		PaymentPeriod string `json:"payment_period"`
	}
	if !decodePayEmail(w, r, &b) {
		return
	}
	month, ok := parsePeriod(b.PaymentPeriod)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "payment_period is required")
		return
	}
	n, err := h.svc.SendNow(r.Context(), scope.TenantID, month)
	if err != nil {
		writeServiceError(w, h.log, err, "send the waiting e-mails")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": n})
}

// HandOver marks papers as given to the people another way.
func (h *PayEmailsHandler) HandOver(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	var b struct {
		Items []payemails.Ref `json:"items"`
	}
	if !decodePayEmail(w, r, &b) {
		return
	}
	n, err := h.svc.HandOver(r.Context(), scope.TenantID, b.Items, scope.UserID)
	if err != nil {
		writeServiceError(w, h.log, err, "mark the papers as handed over")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"marked": n})
}

// SetAddress keeps the e-mail address of the person behind a paper.
func (h *PayEmailsHandler) SetAddress(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	var b struct {
		payemails.Ref
		Email string `json:"email"`
	}
	if !decodePayEmail(w, r, &b) {
		return
	}
	if err := h.svc.SetAddress(r.Context(), scope.TenantID, b.Ref, b.Email); err != nil {
		writeServiceError(w, h.log, err, "save the address")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"email": strings.TrimSpace(b.Email)})
}

func (h *PayEmailsHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.svc.Cancel(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "stop the e-mail")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": payemails.StatusCancelled})
}

func (h *PayEmailsHandler) Resend(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	res, err := h.svc.Resend(r.Context(), scope.TenantID, id, scope.UserID)
	if err != nil {
		writeServiceError(w, h.log, err, "send the e-mail again")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func decodePayEmail(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the request could not be read")
		return false
	}
	return true
}

// ---- The older routes, until the screens use the ones above ----

// EmailPayslips sends the approved payslips of a month: POST /hrm/payroll/email-payslips.
func (h *DocumentsHandler) EmailPayslips(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b struct {
		PaymentPeriod string     `json:"payment_period"`
		Month         string     `json:"month"`
		EmployeeIDs   []string   `json:"employee_ids"`
		Message       string     `json:"message"`
		SendTime      *time.Time `json:"send_time"`
	}
	if !decodePayEmail(w, r, &b) {
		return
	}
	month, ok := parsePeriod(b.PaymentPeriod)
	if !ok {
		month, ok = parsePeriod(b.Month)
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "a valid payroll month is required")
		return
	}
	slips, err := h.payroll.PayslipsOfMonth(r.Context(), scope.TenantID, month)
	if err != nil {
		writeServiceError(w, h.log, err, "load the payslips")
		return
	}
	if len(slips) == 0 {
		writeError(w, http.StatusConflict, "not_approved", "no approved payslips for "+month.Format("January 2006")+" yet; approve the run first")
		return
	}
	o := payemails.Order{Message: b.Message, Again: true, By: scope.UserID}
	if b.SendTime != nil {
		o.At = b.SendTime.UTC()
	}
	for _, p := range slips {
		if len(b.EmployeeIDs) == 0 || slices.Contains(b.EmployeeIDs, p.EmployeeID.String()) {
			o.Items = append(o.Items, payemails.Ref{Kind: payemails.KindPayslip, ID: p.ID})
		}
	}
	h.sendOrder(w, r, scope, o, map[string]any{"period": month.Format("2006-01")})
}

// EmailConsultantVouchers sends the chosen vouchers: POST /hrm/payroll/consultant-vouchers/email.
func (h *DocumentsHandler) EmailConsultantVouchers(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b struct {
		IDs     []uuid.UUID `json:"ids"`
		Message string      `json:"message"`
	}
	if !decodePayEmail(w, r, &b) {
		return
	}
	o := payemails.Order{Message: b.Message, Again: true, By: scope.UserID}
	for _, id := range b.IDs {
		o.Items = append(o.Items, payemails.Ref{Kind: payemails.KindVoucher, ID: id})
	}
	h.sendOrder(w, r, scope, o, map[string]any{})
}

func (h *DocumentsHandler) sendOrder(w http.ResponseWriter, r *http.Request, scope RequestScope, o payemails.Order, answer map[string]any) {
	if h.mail == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "email delivery is not configured")
		return
	}
	res, err := h.mail.Send(r.Context(), scope.TenantID, o)
	if err != nil {
		writeServiceError(w, h.log, err, "send the e-mails")
		return
	}
	answer["status"], answer["queued"], answer["skipped"], answer["left"] = "queued", res.Scheduled, len(res.Left), res.Left
	writeJSON(w, http.StatusOK, answer)
}
