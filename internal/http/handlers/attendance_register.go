package handlers

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

// registerRegisterRoutes mounts the month register (the attendance sheet) under /hrm/attendance.
func (h *AttendanceHandler) registerRegisterRoutes(ar chi.Router) {
	ar.Get("/register", h.GetRegister)
	ar.Put("/register", h.SaveRegister)
}

// GetRegister returns one month of attendance, a row per person.
// GET /hrm/attendance/register?month=YYYY-MM&outlet_id=
func (h *AttendanceHandler) GetRegister(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceView) {
		return
	}
	month := time.Now()
	if v := r.URL.Query().Get("month"); v != "" {
		m, err := time.Parse("2006-01", v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "month must be YYYY-MM")
			return
		}
		month = m
	}
	outlet := optionalUUIDParam(r, "outlet_id")
	if scope.OutletID != uuid.Nil {
		outlet = &scope.OutletID
	}
	out, err := h.svc.MonthRegister(r.Context(), scope.TenantID, month, outlet)
	if err != nil {
		writeServiceError(w, h.log, err, "load the register")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type registerBody struct {
	Marks []struct {
		EmployeeID string `json:"employee_id"`
		Date       string `json:"date"`
		Mark       string `json:"mark"`
	} `json:"marks"`
}

// SaveRegister writes marks for days nobody clocked: P present, A absent, O day off, empty to take
// a mark back. Days with a clock-in and the caller's own days are skipped and listed in the answer.
// PUT /hrm/attendance/register
func (h *AttendanceHandler) SaveRegister(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	var b registerBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	marks := make([]attendance.RegisterMark, 0, len(b.Marks))
	for _, m := range b.Marks {
		id, err := uuid.Parse(m.EmployeeID)
		d, derr := time.Parse(time.DateOnly, m.Date)
		if err != nil || derr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "every mark needs an employee_id and a date (YYYY-MM-DD)")
			return
		}
		marks = append(marks, attendance.RegisterMark{EmployeeID: id, Date: d, Mark: m.Mark})
	}
	by := attendance.RegisterAuthor{EmployeeID: ownEmployeeID(r, scope)}
	if scope.UserID != uuid.Nil {
		by.UserID = &scope.UserID
	}
	res, err := h.svc.SaveRegister(r.Context(), scope.TenantID, marks, by)
	if err != nil {
		writeServiceError(w, h.log, err, "save the register")
		return
	}
	writeJSON(w, http.StatusOK, res)
}
