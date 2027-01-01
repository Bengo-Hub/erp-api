package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

func (h *AttendanceHandler) registerRosterRoutes(ar chi.Router) {
	ar.Get("/rosters", h.ListRosters)
	ar.Post("/rosters", h.CreateRoster)
	ar.Get("/rosters/{id}", h.GetRoster)
	ar.Put("/rosters/{id}", h.UpdateRoster)
	ar.Delete("/rosters/{id}", h.DeleteRoster)
	inheritedSetting[attendance.ShiftPatterns]{log: h.log, what: "the shift patterns", system: h.svc.SystemTenant(),
		view: func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permAttendanceView) },
		manage: func(w http.ResponseWriter, s RequestScope) bool {
			return requirePermission(w, s, permAttendanceManage)
		},
		load: h.svc.ShiftPatterns, save: h.svc.SaveShiftPatterns, reset: h.svc.ResetShiftPatterns}.register(ar, "/shift-patterns")
	ar.Get("/overrides", h.ListOverrides)
	ar.Post("/overrides", h.CreateOverride)
	ar.Put("/overrides/{id}", h.UpdateOverride)
	ar.Patch("/overrides/{id}", h.UpdateOverride)
	ar.Delete("/overrides/{id}", h.DeleteOverride)

	ar.Get("/staff", h.ListStaff)
	ar.Get("/staff/{id}/shift", h.StaffShift)

	// Weekly shift planner (drawable per-cell roster).
	ar.Get("/shift-planner", h.ResolvePlanner)
	ar.Put("/shift-planner/cell", h.UpsertPlannerCell)
	ar.Delete("/shift-planner/cell", h.ClearPlannerCell)
}

// ---- Shift planner (per-cell) ----

func (h *AttendanceHandler) ResolvePlanner(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	from, err := parseDate(r.URL.Query().Get("from"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid or missing 'from'")
		return
	}
	to, err := parseDate(r.URL.Query().Get("to"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid or missing 'to'")
		return
	}
	planner, err := h.svc.ResolvePlanner(r.Context(), scope.TenantID, from, to, optionalUUIDParam(r, "outlet_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to resolve planner")
		return
	}
	writeJSON(w, http.StatusOK, planner)
}

// ListStaff lists the people whose hours are kept, for the check-in and roster pickers.
func (h *AttendanceHandler) ListStaff(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	staff, err := h.svc.Staff(r.Context(), scope.TenantID, optionalUUIDParam(r, "outlet_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list staff")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": staff})
}

// StaffShift answers the shift one person works now and the next change of it. Everybody can open
// their own.
func (h *AttendanceHandler) StaffShift(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok || !mayOpenRecordOf(w, r, scope, hasPermission(scope, permEmployeeView) || hasPermission(scope, permAttendanceView), id) {
		return
	}
	shift, err := h.svc.ShiftNow(r.Context(), scope.TenantID, id, time.Now())
	if errors.Is(err, attendance.ErrEmployeeNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "employee not found")
		return
	}
	if err != nil {
		h.log.Error("current shift", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load the shift")
		return
	}
	writeJSON(w, http.StatusOK, shift)
}

type plannerCellBody struct {
	EmployeeID  string `json:"employee_id"`
	Date        string `json:"date"`
	WorkShiftID string `json:"work_shift_id"`
	StartTime   string `json:"start_time"`
	EndTime     string `json:"end_time"`
}

func (h *AttendanceHandler) UpsertPlannerCell(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	var b plannerCellBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	empID, err := uuid.Parse(b.EmployeeID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid employee_id")
		return
	}
	date, err := parseDate(b.Date)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid date")
		return
	}
	in := attendance.PlannerCellInput{
		EmployeeID: empID, Date: date,
		StartTime: b.StartTime, EndTime: b.EndTime,
	}
	if b.WorkShiftID != "" {
		sid, perr := uuid.Parse(b.WorkShiftID)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid work_shift_id")
			return
		}
		in.WorkShiftID = &sid
	}
	uid := scope.UserID
	in.CreatedBy = &uid
	row, err := h.svc.UpsertPlannerCell(r.Context(), scope.TenantID, in)
	if err != nil {
		writeAttendanceError(w, "upsert_failed", err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (h *AttendanceHandler) ClearPlannerCell(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	empID, err := uuid.Parse(r.URL.Query().Get("employee_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid employee_id")
		return
	}
	date, err := parseDate(r.URL.Query().Get("date"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid date")
		return
	}
	if err := h.svc.ClearPlannerCell(r.Context(), scope.TenantID, empID, date); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Rosters ----

func (h *AttendanceHandler) ListRosters(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	rows, err := h.svc.ListRosters(r.Context(), scope.TenantID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list rosters")
		return
	}
	writePagedSlice(w, rows, pagination.Parse(r))
}

// GetRoster answers one roster with its people and their days.
func (h *AttendanceHandler) GetRoster(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	plan, err := h.svc.Roster(r.Context(), scope.TenantID, id)
	h.writeRoster(w, http.StatusOK, plan, err, "load the roster")
}

func (h *AttendanceHandler) CreateRoster(w http.ResponseWriter, r *http.Request) {
	h.saveRoster(w, r, nil, http.StatusCreated)
}

// UpdateRoster replaces a roster, its people and their days.
func (h *AttendanceHandler) UpdateRoster(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	h.saveRoster(w, r, &id, http.StatusOK)
}

func (h *AttendanceHandler) saveRoster(w http.ResponseWriter, r *http.Request, id *uuid.UUID, status int) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	var plan attendance.RosterPlan
	if err := json.NewDecoder(r.Body).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	saved, err := h.svc.SaveRoster(r.Context(), scope.TenantID, id, plan)
	h.writeRoster(w, status, saved, err, "save the roster")
}

func (h *AttendanceHandler) writeRoster(w http.ResponseWriter, status int, plan *attendance.RosterPlan, err error, what string) {
	switch {
	case errors.Is(err, attendance.ErrNotFound), errors.Is(err, attendance.ErrEmployeeNotFound):
		writeAttendanceError(w, "not_found", err)
	case err != nil:
		writeServiceError(w, h.log, err, what)
	default:
		writeJSON(w, status, plan)
	}
}

func (h *AttendanceHandler) DeleteRoster(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteRoster(r.Context(), scope.TenantID, id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Overrides ----

func (h *AttendanceHandler) ListOverrides(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	f := attendance.ListFilter{People: peopleFilter(r, scope), Status: r.URL.Query().Get("status")}
	f.From, f.To = dateRangeParams(r)
	p := pagination.Parse(r)
	rows, total, err := h.svc.ListOverrides(r.Context(), scope.TenantID, f, p.Limit, p.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list overrides")
		return
	}
	writePaginated(w, h.svc.OverrideViews(r.Context(), scope.TenantID, rows), total, p)
}

type overrideBody struct {
	EmployeeID   string `json:"employee_id"`
	Date         string `json:"date"`
	OverrideType string `json:"override_type"`
	StartTime    string `json:"start_time"`
	EndTime      string `json:"end_time"`
	Reason       string `json:"reason"`
	Status       string `json:"status"`
}

// decodeOverride reads an override body, writing the 400 itself on failure.
func decodeOverride(w http.ResponseWriter, r *http.Request) (attendance.OverrideInput, bool) {
	var b overrideBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return attendance.OverrideInput{}, false
	}
	empID, err := uuid.Parse(b.EmployeeID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid employee_id")
		return attendance.OverrideInput{}, false
	}
	date, err := parseDate(b.Date)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid date")
		return attendance.OverrideInput{}, false
	}
	return attendance.OverrideInput{
		EmployeeID: empID, Date: date, OverrideType: b.OverrideType,
		StartTime: b.StartTime, EndTime: b.EndTime, Reason: b.Reason, Status: b.Status,
	}, true
}

func (h *AttendanceHandler) CreateOverride(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	in, ok := decodeOverride(w, r)
	if !ok {
		return
	}
	uid := scope.UserID
	in.CreatedBy = &uid
	row, err := h.svc.CreateOverride(r.Context(), scope.TenantID, in)
	if err != nil {
		writeAttendanceError(w, "create_failed", err)
		return
	}
	writeJSON(w, http.StatusCreated, row)
}

// UpdateOverride edits one of the tenant's shift overrides, planner rows included (PUT and
// PATCH take the full body).
func (h *AttendanceHandler) UpdateOverride(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	in, ok := decodeOverride(w, r)
	if !ok {
		return
	}
	row, err := h.svc.UpdateOverride(r.Context(), scope.TenantID, id, in)
	if err != nil {
		writeUpdateError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}

// DeleteOverride removes one of the tenant's shift overrides; for a planner row this clears
// the planner cell.
func (h *AttendanceHandler) DeleteOverride(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteOverride(r.Context(), scope.TenantID, id); err != nil {
		writeUpdateError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
