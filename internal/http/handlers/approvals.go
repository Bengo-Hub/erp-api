package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/Bengo-Hub/pagination"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/approvals"
)

// Approvals RBAC permission codes.
const (
	permApprovalView   = "approvals.view"
	permApprovalManage = "approvals.manage" // workflow CRUD
	permApprovalDecide = "approvals.decide" // approve/reject/escalate
)

// ApprovalsHandler serves /api/v1/approvals/*.
type ApprovalsHandler struct {
	log *zap.Logger
	svc *approvals.Service
}

func NewApprovalsHandler(log *zap.Logger, svc *approvals.Service) *ApprovalsHandler {
	return &ApprovalsHandler{log: log.Named("approvals"), svc: svc}
}

func (h *ApprovalsHandler) RegisterRoutes(r chi.Router) {
	r.Route("/approvals", func(ar chi.Router) {
		ar.Get("/workflows", h.ListWorkflows)
		ar.Get("/workflows/{id}", h.GetWorkflow)
		// The approval-workflow BUILDER (create/activate/delete) is the premium `approval_workflows`
		// feature — ERP Growth tier and above. Reads and the approve/reject/escalate/cancel ACTIONS
		// below stay available on every tier (leave/expense approvals work on Starter too).
		ar.Group(func(pr chi.Router) {
			pr.Use(authclient.RequireFeatureCode("approval_workflows"))
			pr.Post("/workflows", h.CreateWorkflow)
			pr.Patch("/workflows/{id}/active", h.SetWorkflowActive)
			pr.Delete("/workflows/{id}", h.DeleteWorkflow)
		})

		ar.Get("/requests", h.ListRequests)
		ar.Get("/requests/{id}", h.GetRequest)
		ar.Post("/requests/{id}/approve", h.Approve)
		ar.Post("/requests/{id}/reject", h.Reject)
		ar.Post("/requests/{id}/escalate", h.Escalate)
		ar.Post("/requests/{id}/cancel", h.CancelRequest)
	})
}

// ---- Workflows ----

func (h *ApprovalsHandler) ListWorkflows(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalView) {
		return
	}
	rows, err := h.svc.ListWorkflows(r.Context(), scope.TenantID, r.URL.Query().Get("module"))
	if err != nil {
		h.log.Error("list workflows", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list workflows")
		return
	}
	writePagedSlice(w, rows, pagination.Parse(r))
}

type stepBody struct {
	Sequence           int     `json:"sequence"`
	Name               string  `json:"name"`
	ApproverType       string  `json:"approver_type"`
	ApproverRole       string  `json:"approver_role"`
	ApproverEmployeeID *string `json:"approver_employee_id"`
	IsOptional         bool    `json:"is_optional"`
}

type workflowBody struct {
	Module      string     `json:"module"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	IsActive    *bool      `json:"is_active"`
	Steps       []stepBody `json:"steps"`
}

func (h *ApprovalsHandler) CreateWorkflow(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalManage) {
		return
	}
	var body workflowBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	active := true
	if body.IsActive != nil {
		active = *body.IsActive
	}
	in := approvals.WorkflowInput{
		Module: body.Module, Name: body.Name, Description: body.Description, IsActive: active,
	}
	for _, st := range body.Steps {
		s := approvals.StepInput{
			Sequence: st.Sequence, Name: st.Name, ApproverType: st.ApproverType,
			ApproverRole: st.ApproverRole, IsOptional: st.IsOptional,
		}
		if st.ApproverEmployeeID != nil && *st.ApproverEmployeeID != "" {
			id, err := uuid.Parse(*st.ApproverEmployeeID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid approver_employee_id")
				return
			}
			s.ApproverEmployeeID = &id
		}
		in.Steps = append(in.Steps, s)
	}
	row, err := h.svc.CreateWorkflow(r.Context(), scope.TenantID, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, row)
}

func (h *ApprovalsHandler) GetWorkflow(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalView) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	row, err := h.svc.GetWorkflow(r.Context(), scope.TenantID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "workflow not found")
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (h *ApprovalsHandler) SetWorkflowActive(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var body struct {
		IsActive bool `json:"is_active"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	row, err := h.svc.SetWorkflowActive(r.Context(), scope.TenantID, id, body.IsActive)
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (h *ApprovalsHandler) DeleteWorkflow(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteWorkflow(r.Context(), scope.TenantID, id); err != nil {
		writeError(w, http.StatusBadRequest, "delete_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- Requests ----

// senderOf is what sending a request about an employee counts for. Somebody who may decide such
// requests approves it by sending it; nobody does so for themselves.
func senderOf(r *http.Request, scope RequestScope, employeeID uuid.UUID, decide string) approvals.Sender {
	switch {
	case scope.UserID == uuid.Nil || isOwnEmployee(r, scope, employeeID):
		return approvals.SenderWaits
	case hasPermission(scope, decide):
		return approvals.SenderDecides
	default:
		return approvals.SenderIfNamed
	}
}

// requestViewer is the caller, and whether they may see only what waits for them: somebody named as an
// approver needs no permission for that.
func requestViewer(scope RequestScope) (approvals.Viewer, bool) {
	return approvals.Viewer{User: scope.UserID, Decides: hasPermission(scope, permApprovalDecide)}, !hasPermission(scope, permApprovalView)
}

// ListRequests takes module, status and mine=true (what waits for the caller's decision).
func (h *ApprovalsHandler) ListRequests(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	who, onlyMine := requestViewer(scope)
	p, q := pagination.Parse(r), r.URL.Query()
	rows, total, err := h.svc.ListRequests(r.Context(), scope.TenantID, who, approvals.RequestFilter{
		Module: q.Get("module"), Status: q.Get("status"), Mine: onlyMine || q.Get("mine") == "true"}, p.Limit, p.Offset)
	if err != nil {
		writeServiceError(w, h.log, err, "list approval requests")
		return
	}
	writePaginated(w, rows, total, p)
}

func (h *ApprovalsHandler) GetRequest(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	who, onlyMine := requestViewer(scope)
	rows, _, err := h.svc.ListRequests(r.Context(), scope.TenantID, who, approvals.RequestFilter{ID: &id, Mine: onlyMine}, 1, 0)
	if err != nil {
		writeServiceError(w, h.log, err, "read the approval request")
		return
	}
	if len(rows) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "approval request not found")
		return
	}
	writeJSON(w, http.StatusOK, rows[0])
}

type decisionBody struct {
	Comment string `json:"comment"`
}

func (h *ApprovalsHandler) decide(w http.ResponseWriter, r *http.Request, approve, escalate bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	// The person a step names may decide it without the permission to decide everything.
	named, err := h.svc.WaitsFor(r.Context(), scope.TenantID, id, scope.UserID)
	if err != nil {
		writeServiceError(w, h.log, err, "check the approver")
		return
	}
	if !named && !requirePermission(w, scope, permApprovalDecide) {
		return
	}
	// Nobody approves (or escalates past) a request about themselves.
	if approve || escalate {
		if req, gerr := h.svc.GetRequest(r.Context(), scope.TenantID, id); gerr == nil &&
			req.RequesterEmployeeID != nil && isOwnEmployee(r, scope, *req.RequesterEmployeeID) {
			writeError(w, http.StatusForbidden, "own_request", ownRequestMessage)
			return
		}
	}
	var body decisionBody
	_ = json.NewDecoder(r.Body).Decode(&body)
	uid := scope.UserID
	// DecideAndApply also runs the module's hook (attendance corrections, overtime) once the
	// request finishes.
	dec, err := h.svc.DecideAndApply(r.Context(), scope.TenantID, approvals.DecisionInput{
		RequestID: id, Approve: approve, Escalate: escalate, Comment: body.Comment, ActedBy: &uid,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "decision_failed", err.Error())
		return
	}
	resp := map[string]any{"request": dec.Request, "finished": dec.Finished}
	if dec.ApplyErr != nil {
		h.log.Error("approval decided but its change was not applied", zap.Error(dec.ApplyErr))
		resp["apply_error"] = dec.ApplyErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *ApprovalsHandler) Approve(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, true, false)
}
func (h *ApprovalsHandler) Reject(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, false, false)
}
func (h *ApprovalsHandler) Escalate(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, true, true)
}

func (h *ApprovalsHandler) CancelRequest(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	row, err := h.svc.Cancel(r.Context(), scope.TenantID, id)
	if err != nil {
		writeError(w, http.StatusBadRequest, "cancel_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}
