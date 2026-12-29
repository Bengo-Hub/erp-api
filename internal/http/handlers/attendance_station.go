package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	sharedratelimit "github.com/Bengo-Hub/shared-ratelimit"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

// registerStationRoutes mounts the management of clock-in stations: shared tablets staff clock in
// on with a PIN (HR, under /hrm/attendance).
func (h *AttendanceHandler) registerStationRoutes(ar chi.Router) {
	ar.Post("/stations", h.CreateStation)
	ar.Post("/stations/{id}/link", h.RelinkStation)
	ar.Delete("/stations/pins/{employeeID}", h.ResetClockPIN)
}

// RegisterPublicStationRoutes mounts what the station itself calls, under /api/v1/clock-station.
// There is no login: the station's token (Authorization: Station <token>) says which station it is.
func (h *AttendanceHandler) RegisterPublicStationRoutes(r chi.Router) {
	r.Get("/", h.StationView)
	r.Post("/clock", h.StationClock)
}

type stationBody struct {
	Name     string `json:"name"`
	OutletID string `json:"outlet_id"`
}

// stationAnswer is a station with its token. The token is readable only in this answer.
func (h *AttendanceHandler) stationAnswer(w http.ResponseWriter, r *http.Request, status int, dev *ent.AttendanceDevice, token string) {
	view, err := h.svc.GetDevice(r.Context(), dev.TenantID, dev.ID)
	if err != nil {
		h.deviceError(w, err)
		return
	}
	writeJSON(w, status, map[string]any{"station": view, "token": token})
}

// CreateStation registers a clock-in station and returns its token once.
// POST /hrm/attendance/stations {name, outlet_id}
func (h *AttendanceHandler) CreateStation(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	var b stationBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	var outlet *uuid.UUID
	if b.OutletID != "" {
		id, err := uuid.Parse(b.OutletID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid outlet_id")
			return
		}
		outlet = &id
	}
	dev, token, err := h.svc.CreateStation(r.Context(), scope.TenantID, b.Name, outlet)
	if err != nil {
		writeServiceError(w, h.log, err, "create the clock-in station")
		return
	}
	h.stationAnswer(w, r, http.StatusCreated, dev, token)
}

// RelinkStation gives a station a new token; the device with the old one stops working.
// POST /hrm/attendance/stations/{id}/link
func (h *AttendanceHandler) RelinkStation(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	dev, token, err := h.svc.RelinkStation(r.Context(), scope.TenantID, id)
	if errors.Is(err, attendance.ErrDeviceNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "station not found")
		return
	}
	if err != nil {
		writeServiceError(w, h.log, err, "link the clock-in station")
		return
	}
	h.stationAnswer(w, r, http.StatusOK, dev, token)
}

// ResetClockPIN forgets an employee's station PIN; they choose a new one at their next clock-in.
// DELETE /hrm/attendance/stations/pins/{employeeID}
func (h *AttendanceHandler) ResetClockPIN(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permAttendanceManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "employeeID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid employee id")
		return
	}
	if err := h.svc.ResetClockPIN(r.Context(), scope.TenantID, id); err != nil {
		h.clockError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// station resolves the calling station or answers 401. A company whose plan no longer has ERP is
// answered 403, so the tablet can say so.
func (h *AttendanceHandler) station(w http.ResponseWriter, r *http.Request) (*ent.AttendanceDevice, bool) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Station") {
		token = ""
	}
	dev, err := h.svc.StationByToken(r.Context(), token)
	if errors.Is(err, attendance.ErrUnknownStation) {
		writeError(w, http.StatusUnauthorized, "unknown_station", "This station is not registered, was switched off, or was linked to another device.")
		return nil, false
	}
	if err != nil {
		h.log.Error("station lookup failed", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "could not check this station")
		return nil, false
	}
	if h.entitled != nil && !h.entitled(r.Context(), dev.TenantID) {
		writeError(w, http.StatusForbidden, "feature_not_in_plan", "Attendance is not part of this company's plan.")
		return nil, false
	}
	return dev, true
}

// StationView godoc
// @Summary What a clock-in station shows
// @Description The station's staff by name with today's state (out, in, done), the planned hours and whether they have a PIN. Called by the tablet itself with Authorization: Station <token>.
// @Tags attendance
// @Produce json
// @Success 200 {object} attendance.StationView
// @Router /clock-station [get]
func (h *AttendanceHandler) StationView(w http.ResponseWriter, r *http.Request) {
	dev, ok := h.station(w, r)
	if !ok {
		return
	}
	h.svc.DeviceSeen(r.Context(), dev, sharedratelimit.ClientIP(r), "", "")
	view, err := h.svc.Station(r.Context(), dev)
	if err != nil {
		writeServiceError(w, h.log, err, "load the clock-in station")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

// StationClock godoc
// @Summary Clock in or out on a station
// @Description Multipart form: employee_id, action (in or out), pin, or new_pin for someone who has none yet, and photo (optional picture). A missing or unreadable photo never stops the clock-in; it is flagged for HR.
// @Tags attendance
// @Accept mpfd
// @Produce json
// @Success 200 {object} attendance.StationClockResult
// @Router /clock-station/clock [post]
func (h *AttendanceHandler) StationClock(w http.ResponseWriter, r *http.Request) {
	dev, ok := h.station(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBytes+(1<<20))
	if err := r.ParseMultipartForm(maxPhotoBytes); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid form or photo too large")
		return
	}
	empID, err := uuid.Parse(r.FormValue("employee_id"))
	action := r.FormValue("action")
	if err != nil || (action != "in" && action != "out") {
		writeError(w, http.StatusBadRequest, "bad_request", "employee_id and action (in or out) are required")
		return
	}
	in := attendance.StationClockInput{EmployeeID: empID, Out: action == "out", PIN: r.FormValue("pin"), NewPIN: r.FormValue("new_pin")}
	res, err := h.svc.StationClock(r.Context(), dev, in, func() string { return h.stationPhoto(r, dev, empID) })
	if err != nil {
		h.clockError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// stationPhoto stores the picture sent with a clock-in and returns its key, or "" without one.
func (h *AttendanceHandler) stationPhoto(r *http.Request, dev *ent.AttendanceDevice, empID uuid.UUID) string {
	file, header, err := r.FormFile("photo")
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	if h.media == nil || !h.media.Enabled() {
		return ""
	}
	key, err := h.media.SaveAttendancePhoto(r.Context(), dev.TenantID, empID, header.Filename, file)
	if err != nil {
		h.log.Warn("station photo not stored", zap.String("station", dev.SerialNumber), zap.Error(err))
		return ""
	}
	return key
}

// clockError answers a refused clock-in with a code the station acts on.
func (h *AttendanceHandler) clockError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, attendance.ErrPINNotSet):
		writeError(w, http.StatusConflict, "pin_not_set", "Choose a PIN first.")
	case errors.Is(err, attendance.ErrPINWrong):
		writeError(w, http.StatusForbidden, "pin_wrong", "That PIN is not right. Try again.")
	case errors.Is(err, attendance.ErrPINLocked):
		writeError(w, http.StatusTooManyRequests, "pin_locked", "Too many wrong PINs. Wait five minutes, or ask your manager to reset it.")
	case errors.Is(err, attendance.ErrClockedIn):
		writeError(w, http.StatusConflict, "already_clocked_in", "You already clocked in today.")
	case errors.Is(err, attendance.ErrNotClockedIn):
		writeError(w, http.StatusConflict, "not_clocked_in", "You have not clocked in today.")
	case errors.Is(err, attendance.ErrEmployeeNotFound):
		writeError(w, http.StatusNotFound, "not_found", "This person is not on the staff list.")
	default:
		writeServiceError(w, h.log, err, "record attendance")
	}
}
