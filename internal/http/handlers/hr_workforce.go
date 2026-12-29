package handlers

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/workforce"
)

// Staffing plan and succession permissions.
const (
	permHeadcountView    = "hrm.headcount.view"
	permHeadcountManage  = "hrm.headcount.manage"
	permSuccessionView   = "hrm.succession.view"
	permSuccessionManage = "hrm.succession.manage"
)

// SalaryBudgets reads what treasury's approved budgets plan to spend on staff in a year.
type SalaryBudgets interface {
	SalaryBudget(ctx context.Context, tenantID, outletID uuid.UUID, year int) (decimal.Decimal, error)
}

// WorkforceHandler serves /api/v1/hrm/headcount and /api/v1/hrm/succession.
type WorkforceHandler struct {
	log     *zap.Logger
	svc     *workforce.Service
	budgets SalaryBudgets
}

func NewWorkforceHandler(log *zap.Logger, svc *workforce.Service, budgets SalaryBudgets) *WorkforceHandler {
	return &WorkforceHandler{log: log.Named("hrm.workforce"), svc: svc, budgets: budgets}
}

func (h *WorkforceHandler) RegisterRoutes(r chi.Router) {
	r.Route("/hrm/headcount", func(hr chi.Router) {
		hr.Get("/", h.Headcount)
		hr.Get("/budget", h.SalaryBudget)
		hr.Post("/", h.AddPosition)
		hr.Post("/copy", h.CopyYear)
		hr.Post("/status", h.SetStatus)
		hr.Put("/{id}", h.UpdatePosition)
		hr.Delete("/{id}", h.RemovePosition)
	})
	r.Route("/hrm/succession", func(sr chi.Router) {
		sr.Get("/", h.Succession)
		sr.Post("/", h.AddKeyJob)
		sr.Put("/{id}", h.UpdateKeyJob)
		sr.Delete("/{id}", h.RemoveKeyJob)
	})
}

// Headcount returns a year's plan against the people on staff today (?year=, default this year).
func (h *WorkforceHandler) Headcount(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountView) {
		return
	}
	plan, err := h.svc.Headcount(r.Context(), scope.TenantID, scope.OutletID, planYear(r))
	if err != nil {
		writeServiceError(w, h.log, err, "load the staffing plan")
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// SalaryBudget returns the salary budget of a year from treasury, "0" when none is approved. It is
// a request of its own, so the plan never waits for treasury.
func (h *WorkforceHandler) SalaryBudget(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountView) {
		return
	}
	budget, err := h.budgets.SalaryBudget(r.Context(), scope.TenantID, scope.OutletID, planYear(r))
	if err != nil {
		h.log.Warn("salary budget", zap.Error(err))
		writeError(w, http.StatusBadGateway, "budget_unavailable", "the salary budget cannot be read right now")
		return
	}
	writeJSON(w, http.StatusOK, map[string]decimal.Decimal{"budget": budget})
}

// planYear is ?year=, this year without one.
func planYear(r *http.Request) int {
	if year, err := strconv.Atoi(r.URL.Query().Get("year")); err == nil {
		return year
	}
	return time.Now().Year()
}

func (h *WorkforceHandler) AddPosition(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountManage) {
		return
	}
	var in workforce.PositionInput
	if !decodeJSONLimited(w, r, &in) {
		return
	}
	id, err := h.svc.AddPosition(r.Context(), scope.TenantID, in)
	if err != nil {
		writeServiceError(w, h.log, err, "add the line")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (h *WorkforceHandler) UpdatePosition(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountManage) {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var in workforce.PositionInput
	if !decodeJSONLimited(w, r, &in) {
		return
	}
	if err := h.svc.UpdatePosition(r.Context(), scope.TenantID, id, in); err != nil {
		writeServiceError(w, h.log, err, "change the line")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *WorkforceHandler) RemovePosition(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountManage) {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.svc.RemovePosition(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "remove the line")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SetStatus approves, freezes or returns lines of the plan to draft.
func (h *WorkforceHandler) SetStatus(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountManage) {
		return
	}
	var body struct {
		IDs    []uuid.UUID `json:"ids"`
		Status string      `json:"status"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	if err := h.svc.SetStatus(r.Context(), scope.TenantID, body.IDs, body.Status, actingUser(scope)); err != nil {
		writeServiceError(w, h.log, err, "change the plan")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *WorkforceHandler) CopyYear(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permHeadcountManage) {
		return
	}
	var body struct {
		From int `json:"from"`
		To   int `json:"to"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	n, err := h.svc.CopyYear(r.Context(), scope.TenantID, body.From, body.To)
	if err != nil {
		writeServiceError(w, h.log, err, "copy the plan")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"copied": n})
}

// Succession lists the key jobs, the most pressing first.
func (h *WorkforceHandler) Succession(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permSuccessionView) {
		return
	}
	rows, err := h.svc.Succession(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "load the succession plan")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

func (h *WorkforceHandler) AddKeyJob(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permSuccessionManage) {
		return
	}
	var in workforce.KeyJobInput
	if !decodeJSONLimited(w, r, &in) {
		return
	}
	k, err := h.svc.AddKeyJob(r.Context(), scope.TenantID, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the key job")
		return
	}
	writeJSON(w, http.StatusCreated, k)
}

func (h *WorkforceHandler) UpdateKeyJob(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permSuccessionManage) {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var in workforce.KeyJobInput
	if !decodeJSONLimited(w, r, &in) {
		return
	}
	k, err := h.svc.UpdateKeyJob(r.Context(), scope.TenantID, id, in)
	if err != nil {
		writeServiceError(w, h.log, err, "save the key job")
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func (h *WorkforceHandler) RemoveKeyJob(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permSuccessionManage) {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.svc.RemoveKeyJob(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "remove the key job")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
