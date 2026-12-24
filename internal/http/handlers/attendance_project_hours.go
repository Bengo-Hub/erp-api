package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"

	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

// projectHoursTenant resolves the tenant of a project hours read: X-Tenant-ID for a service caller
// (X-API-Key), or the user's tenant with hrm.attendance.view.
func projectHoursTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	if claims, ok := authclient.ClaimsFromContext(r.Context()); ok && claims != nil && claims.TrustedService() {
		return resolveTenant(w, r)
	}
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return uuid.Nil, false
	}
	return scope.TenantID, true
}

// projectIDsParam reads ?project_ids=a,b (at most attendance.MaxProjectHoursBatch UUIDs).
func projectIDsParam(w http.ResponseWriter, r *http.Request) ([]uuid.UUID, bool) {
	var ids []uuid.UUID
	for _, raw := range strings.Split(r.URL.Query().Get("project_ids"), ",") {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "project_ids must be UUIDs")
			return nil, false
		}
		ids = append(ids, id)
	}
	if len(ids) > attendance.MaxProjectHoursBatch {
		writeError(w, http.StatusBadRequest, "bad_request", "at most 100 project_ids")
		return nil, false
	}
	return ids, true
}

// ProjectHours godoc
// @Summary Hours logged per project
// @Description Approved and submitted timesheet hours (regular plus overtime) per project, for project utilisation and earned value. ?project_ids=a,b (max 100) &from=&to= (YYYY-MM-DD, inclusive). projects-api calls it S2S with X-API-Key and X-Tenant-ID.
// @Tags attendance
// @Produce json
// @Success 200 {object} map[string][]attendance.ProjectHours
// @Router /hrm/attendance/timesheets/project-hours [get]
func (h *AttendanceHandler) ProjectHours(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := projectHoursTenant(w, r)
	if !ok {
		return
	}
	ids, ok := projectIDsParam(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	var from, to time.Time
	for key, dst := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(key); v != "" {
			d, err := time.Parse(time.DateOnly, v)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", key+" must be YYYY-MM-DD")
				return
			}
			*dst = d
		}
	}
	rows, err := h.svc.ProjectHours(r.Context(), tenantID, ids, from, to)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to sum project hours")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

// ProjectHoursMonthly godoc
// @Summary Approved hours per project per calendar month
// @Description Approved timesheet hours (regular plus overtime) per project and calendar month: approved_hours, billable_hours and unbilled_billable_hours (billable time no billing run has reserved). ?project_ids=a,b (max 100) &from=YYYY-MM&to=YYYY-MM (inclusive, at most 24 months). Every project asked comes back with every month of the range. projects-api calls it S2S with X-API-Key and X-Tenant-ID for retainer allowances, overage and rollover.
// @Tags attendance
// @Produce json
// @Success 200 {object} map[string][]attendance.ProjectMonths
// @Router /hrm/attendance/timesheets/project-hours/monthly [get]
func (h *AttendanceHandler) ProjectHoursMonthly(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := projectHoursTenant(w, r)
	if !ok {
		return
	}
	ids, ok := projectIDsParam(w, r)
	if !ok {
		return
	}
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "project_ids is required")
		return
	}
	q := r.URL.Query()
	from, ferr := time.Parse("2006-01", q.Get("from"))
	to, terr := time.Parse("2006-01", q.Get("to"))
	if ferr != nil || terr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "from and to must be months (YYYY-MM)")
		return
	}
	rows, err := h.svc.ProjectHoursMonthly(r.Context(), tenantID, ids, from, to)
	if errors.Is(err, attendance.ErrMonthRange) {
		writeError(w, http.StatusBadRequest, "bad_request", "to must not be before from, and the range may cover at most 24 months")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to sum monthly project hours")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}
