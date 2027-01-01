package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/staffsync"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// WithStaffSync wires the sync of a company's outlets and staff logins.
func (h *EmployeesHandler) WithStaffSync(s *staffsync.Service) *EmployeesHandler {
	h.staffSync = s
	return h
}

// staffLogins checks that the caller may manage staff and that the login service is connected.
func (h *EmployeesHandler) staffLogins(w http.ResponseWriter, r *http.Request) (RequestScope, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return scope, false
	}
	if h.staffSync == nil {
		writeError(w, http.StatusServiceUnavailable, "login_service_unavailable", staffsync.ErrNotConfigured.Error())
		return scope, false
	}
	return scope, true
}

// staffLoginsFailed answers an error of the login service. A refusal and a missing record say what is wrong.
func (h *EmployeesHandler) staffLoginsFailed(w http.ResponseWriter, scope RequestScope, err error) {
	var no *refuse.Error
	switch {
	case errors.Is(err, staffsync.ErrNotConfigured):
		writeError(w, http.StatusServiceUnavailable, "login_service_unavailable", err.Error())
	case errors.As(err, &no), ent.IsNotFound(err):
		writeServiceError(w, h.log, err, "change the login")
	default:
		h.log.Error("staff logins failed", zap.String("tenant_id", scope.TenantID.String()), zap.Error(err))
		writeError(w, http.StatusBadGateway, "login_service_unavailable", "The staff logins could not be read. Try again shortly.")
	}
}

// SyncStaff godoc
// @Summary Bring in staff from logins
// @Description Reads the company's outlets and staff logins from auth-api and creates or updates the employee records. Safe to repeat: a name or email HR changed is kept, a removed employee is not brought back, and a login with the name of somebody on the staff list waits for HR. With user_ids only those logins come in, each as a new record.
// @Tags employees
// @Produce json
// @Success 200 {object} staffsync.Result
// @Router /hrm/employees/sync-staff [post]
func (h *EmployeesHandler) SyncStaff(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.staffLogins(w, r)
	if !ok {
		return
	}
	var body struct {
		UserIDs []uuid.UUID `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	res, err := h.staffSync.Company(r.Context(), scope.TenantID, body.UserIDs...)
	if err != nil {
		h.staffLoginsFailed(w, scope, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// StaffLogins lists the company's staff logins with the record each one belongs to, or the person it
// probably belongs to (GET /hrm/employees/logins).
func (h *EmployeesHandler) StaffLogins(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.staffLogins(w, r)
	if !ok {
		return
	}
	rows, err := h.staffSync.Logins(r.Context(), scope.TenantID)
	if err != nil {
		h.staffLoginsFailed(w, scope, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows, "total": len(rows)})
}

// LinkLogin gives a staff login to a person on the staff list, or takes it off them when user_id is null
// (PUT /hrm/employees/{id}/login).
func (h *EmployeesHandler) LinkLogin(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.staffLogins(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var body struct {
		UserID *uuid.UUID `json:"user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	var (
		e   *ent.Employee
		err error
	)
	if body.UserID == nil {
		e, err = h.svc.UnlinkLogin(r.Context(), scope.TenantID, id)
	} else {
		e, err = h.staffSync.Link(r.Context(), scope.TenantID, id, *body.UserID)
	}
	if err != nil {
		h.staffLoginsFailed(w, scope, err)
		return
	}
	h.log.Info("staff login changed", zap.String("tenant_id", scope.TenantID.String()), zap.String("employee_id", e.ID.String()), zap.Stringer("by", scope.UserID))
	writeJSON(w, http.StatusOK, map[string]any{"id": e.ID, "user_id": e.UserID})
}
