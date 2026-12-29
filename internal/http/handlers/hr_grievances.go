package handlers

import (
	"context"
	"net/http"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/grievances"
)

// Grievance permissions. Raising one, following one's own and working on an assigned one need none.
const (
	permGrievanceView   = "hrm.grievance.view"
	permGrievanceManage = "hrm.grievance.manage"
)

// PermGrievanceManage is held by the people told about a new grievance.
const PermGrievanceManage = permGrievanceManage

// GrievancesHandler serves /api/v1/hrm/grievances. Who may read a grievance is decided in the
// grievances package; this handler only says who is asking.
type GrievancesHandler struct {
	log *zap.Logger
	svc *grievances.Service
}

func NewGrievancesHandler(log *zap.Logger, svc *grievances.Service) *GrievancesHandler {
	return &GrievancesHandler{log: log.Named("hrm.grievances"), svc: svc}
}

func (h *GrievancesHandler) RegisterRoutes(r chi.Router) {
	// Everybody who can raise a grievance needs the list of kinds and the answer time.
	inheritedSetting[grievances.Settings]{log: h.log, what: "the grievance settings", system: h.svc.SystemTenant(),
		view: func(http.ResponseWriter, RequestScope) bool { return true },
		manage: func(w http.ResponseWriter, s RequestScope) bool {
			return requirePermission(w, s, permGrievanceManage)
		},
		load: h.svc.Settings, save: h.svc.SaveSettings, reset: h.svc.ResetSettings}.register(r, "/hrm/grievances/settings")

	r.Route("/hrm/grievances", func(gr chi.Router) {
		gr.Get("/", h.List)
		gr.Get("/summary", h.Summary)
		gr.Get("/mine", h.Mine)
		gr.Post("/mine", h.Raise)
		gr.Get("/assigned", h.Assigned)
		gr.Get("/{id}", h.Get)
		gr.Post("/{id}/notes", h.Note)
		gr.Post("/{id}/assign", h.Assign)
		gr.Post("/{id}/resolve", h.Resolve)
		gr.Post("/{id}/close", h.Close)
		gr.Post("/{id}/appeal", h.Appeal)
		gr.Post("/{id}/withdraw", h.Withdraw)
		gr.Post("/{id}/disciplinary", h.OpenDisciplinary)
	})
}

// reader says who is asking. hr is what their permission allows for this request.
func reader(r *http.Request, scope RequestScope, hr bool) grievances.Reader {
	out := grievances.Reader{User: actingUser(scope), HR: hr}
	if resolveSelfEmployee != nil && scope.Claims != nil {
		if id, ok := resolveSelfEmployee(r.Context(), scope.TenantID, scope.Claims.Subject); ok {
			out.Employee = id
		}
	}
	return out
}

// List returns the grievances HR works on (?status=, "waiting" for those that need an answer, ?search=).
func (h *GrievancesHandler) List(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permGrievanceView) {
		return
	}
	p := pagination.Parse(r)
	f := grievances.Filter{Status: r.URL.Query().Get("status"), Search: r.URL.Query().Get("search")}
	rows, total, err := h.svc.List(r.Context(), scope.TenantID, reader(r, scope, true), f, p.Limit, p.Offset)
	if err != nil {
		writeServiceError(w, h.log, err, "list grievances")
		return
	}
	writePaginated(w, rows, total, p)
}

func (h *GrievancesHandler) Summary(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permGrievanceView) {
		return
	}
	c, err := h.svc.Summary(r.Context(), scope.TenantID, reader(r, scope, true))
	if err != nil {
		writeServiceError(w, h.log, err, "count grievances")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// Mine lists the grievances the caller raised under their own name.
func (h *GrievancesHandler) Mine(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.Raised(r.Context(), scope.TenantID, emp, p.Limit, p.Offset)
	if err != nil {
		writeServiceError(w, h.log, err, "load your grievances")
		return
	}
	writePaginated(w, rows, total, p)
}

// Raise records a grievance of the caller. An anonymous one answers with its reference only.
func (h *GrievancesHandler) Raise(w http.ResponseWriter, r *http.Request) {
	scope, emp, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	var body struct {
		Category  string     `json:"category"`
		Subject   string     `json:"subject"`
		Details   string     `json:"details"`
		AboutID   *uuid.UUID `json:"about_employee_id"`
		Anonymous bool       `json:"anonymous"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	d, err := h.svc.Raise(r.Context(), scope.TenantID, emp, grievances.Input{Category: body.Category, Subject: body.Subject,
		Details: body.Details, About: body.AboutID, Anonymous: body.Anonymous}, actingUser(scope))
	if err != nil {
		writeServiceError(w, h.log, err, "send the grievance")
		return
	}
	if body.Anonymous {
		writeJSON(w, http.StatusCreated, map[string]any{"reference": d.Reference, "anonymous": true})
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// Assigned lists the grievances the caller was asked to look into.
func (h *GrievancesHandler) Assigned(w http.ResponseWriter, r *http.Request) {
	scope, _, ok := selfEmployee(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.Assigned(r.Context(), scope.TenantID, reader(r, scope, false), p.Limit, p.Offset)
	if err != nil {
		writeServiceError(w, h.log, err, "load the grievances you handle")
		return
	}
	writePaginated(w, rows, total, p)
}

func (h *GrievancesHandler) Get(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), scope.TenantID, id, reader(r, scope, hasPermission(scope, permGrievanceView)))
	if err != nil {
		writeServiceError(w, h.log, err, "load the grievance")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// step runs one change on a grievance and answers with it. body may be nil.
func (h *GrievancesHandler) step(w http.ResponseWriter, r *http.Request, body any, what string,
	run func(ctx context.Context, tenant, id uuid.UUID, who grievances.Reader) (*grievances.Detail, error)) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if body != nil && !decodeJSONLimited(w, r, body) {
		return
	}
	d, err := run(r.Context(), scope.TenantID, id, reader(r, scope, hasPermission(scope, permGrievanceManage)))
	if err != nil {
		writeServiceError(w, h.log, err, what)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// Note adds a note. "shared" lets the person who raised it read it; their own notes are replies.
func (h *GrievancesHandler) Note(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text   string `json:"text"`
		Shared bool   `json:"shared"`
	}
	h.step(w, r, &body, "add the note", func(ctx context.Context, tenant, id uuid.UUID, who grievances.Reader) (*grievances.Detail, error) {
		return h.svc.Note(ctx, tenant, id, who, body.Text, body.Shared)
	})
}

func (h *GrievancesHandler) Assign(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HandlerID uuid.UUID `json:"handler_employee_id"`
		DueDate   string    `json:"due_date"`
	}
	h.step(w, r, &body, "assign the grievance", func(ctx context.Context, tenant, id uuid.UUID, who grievances.Reader) (*grievances.Detail, error) {
		return h.svc.Assign(ctx, tenant, id, who, grievances.Assignment{Handler: body.HandlerID, Due: parseDatePtr(body.DueDate)})
	})
}

func (h *GrievancesHandler) Resolve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Outcome string `json:"outcome"`
	}
	h.step(w, r, &body, "save the answer", func(ctx context.Context, tenant, id uuid.UUID, who grievances.Reader) (*grievances.Detail, error) {
		return h.svc.Resolve(ctx, tenant, id, who, body.Outcome)
	})
}

func (h *GrievancesHandler) Close(w http.ResponseWriter, r *http.Request) {
	h.step(w, r, nil, "close the grievance", h.svc.Close)
}

func (h *GrievancesHandler) Appeal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	h.step(w, r, &body, "send the appeal", func(ctx context.Context, tenant, id uuid.UUID, who grievances.Reader) (*grievances.Detail, error) {
		return h.svc.Appeal(ctx, tenant, id, who, body.Reason)
	})
}

func (h *GrievancesHandler) Withdraw(w http.ResponseWriter, r *http.Request) {
	h.step(w, r, nil, "withdraw the grievance", h.svc.Withdraw)
}

func (h *GrievancesHandler) OpenDisciplinary(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Category     string `json:"category"`
		Description  string `json:"description"`
		IncidentDate string `json:"incident_date"`
	}
	h.step(w, r, &body, "open the disciplinary record", func(ctx context.Context, tenant, id uuid.UUID, who grievances.Reader) (*grievances.Detail, error) {
		return h.svc.OpenDisciplinary(ctx, tenant, id, who, grievances.Discipline{Category: body.Category,
			Description: body.Description, IncidentDate: parseDatePtr(body.IncidentDate)})
	})
}
