package handlers

import (
	"errors"
	"net/http"

	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/staffsync"
)

// WithStaffSync wires the sync of a company's outlets and staff logins.
func (h *EmployeesHandler) WithStaffSync(s *staffsync.Service) *EmployeesHandler {
	h.staffSync = s
	return h
}

// SyncStaff godoc
// @Summary Bring in staff from logins
// @Description Reads the company's outlets and staff logins from auth-api and creates or updates the employee records. Safe to repeat: a name or email HR changed is kept, and a removed employee is not brought back.
// @Tags employees
// @Produce json
// @Success 200 {object} staffsync.Result
// @Router /hrm/employees/sync-staff [post]
func (h *EmployeesHandler) SyncStaff(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	if h.staffSync == nil {
		writeError(w, http.StatusServiceUnavailable, "login_service_unavailable", staffsync.ErrNotConfigured.Error())
		return
	}
	res, err := h.staffSync.Company(r.Context(), scope.TenantID)
	if errors.Is(err, staffsync.ErrNotConfigured) {
		writeError(w, http.StatusServiceUnavailable, "login_service_unavailable", err.Error())
		return
	}
	if err != nil {
		h.log.Error("staff sync failed", zap.String("tenant_id", scope.TenantID.String()), zap.Error(err))
		writeError(w, http.StatusBadGateway, "login_service_unavailable", "The staff logins could not be read. Try again shortly.")
		return
	}
	writeJSON(w, http.StatusOK, res)
}
