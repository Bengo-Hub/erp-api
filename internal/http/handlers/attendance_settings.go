package handlers

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

// registerSettingsRoutes mounts the attendance settings (thresholds, geo mode, auto-absent, clock-in
// stations) under /hrm/attendance. A company inherits them from the platform until it changes them:
// /settings/policy reads, changes and resets them with the source of each field. /settings is only
// the values that apply, for pages that work with them.
func (h *AttendanceHandler) registerSettingsRoutes(ar chi.Router) {
	ar.Get("/settings", h.GetSettings)
	inheritedSetting[attendance.Settings]{log: h.log, what: "the attendance settings", system: h.svc.SystemTenant(),
		view: func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permAttendanceView) },
		manage: func(w http.ResponseWriter, s RequestScope) bool {
			return requirePermission(w, s, permAttendanceManage)
		},
		load: h.svc.LayeredSettings, save: h.svc.SaveSettings, reset: h.svc.ResetSettings}.register(ar, "/settings/policy")
	// erp-ui versions before 30 December 2026 save here.
	ar.Put("/settings", h.UpdateSettings)
}

// GetSettings returns the attendance settings that apply to the company.
func (h *AttendanceHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	st, err := h.svc.GetSettings(r.Context(), scope.TenantID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load attendance settings")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// UpdateSettings applies a partial update; keys left out keep their current value.
func (h *AttendanceHandler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	patch, ok := readPatch(w, r)
	if !ok {
		return
	}
	rec, err := h.svc.SaveSettings(r.Context(), scope.TenantID, patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_settings", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rec.Value)
}
