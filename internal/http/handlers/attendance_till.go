package handlers

import (
	"net/http"
	"strings"

	"github.com/Bengo-Hub/httpware/geo"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

// tillCheckBody is what pos-api knows about somebody starting or ending a shift on the till.
type tillCheckBody struct {
	AuthUserID string `json:"auth_user_id"`
	// OwnTill is true on a till that stays at the outlet.
	OwnTill  bool `json:"own_till"`
	Location *struct {
		Lat       float64 `json:"lat"`
		Lng       float64 `json:"lng"`
		AccuracyM float64 `json:"accuracy_m"`
	} `json:"location"`
}

// TillCheck godoc
// @Summary What a shift on the till means for attendance
// @Description For pos-api, before a shift starts or ends: whether it clocks the person in or out from where they are. follows is false when till shifts say nothing about them (switched off, no ERP in the plan, no employee record, hours not kept). counts is false with reason location_needed, outside or no_site. Changes nothing. S2S only (X-API-Key, X-Tenant-ID).
// @Tags attendance
// @Accept json
// @Produce json
// @Success 200 {object} attendance.TillAnswer
// @Router /hrm/attendance/till-check [post]
func (h *AttendanceHandler) TillCheck(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := serviceTenant(w, r)
	if !ok {
		return
	}
	var b tillCheckBody
	if !decodeJSONLimited(w, r, &b) {
		return
	}
	if h.entitled != nil && !h.entitled(r.Context(), tenantID) || resolveSelfEmployee == nil {
		writeJSON(w, http.StatusOK, attendance.TillAnswer{})
		return
	}
	empID, found := resolveSelfEmployee(r.Context(), tenantID, strings.ToLower(strings.TrimSpace(b.AuthUserID)))
	if !found {
		writeJSON(w, http.StatusOK, attendance.TillAnswer{})
		return
	}
	place := attendance.TillPlace{OwnTill: b.OwnTill}
	if b.Location != nil {
		place.Location, place.AccuracyM = &geo.Point{Lat: b.Location.Lat, Lng: b.Location.Lng}, b.Location.AccuracyM
	}
	answer, err := h.svc.TillCheck(r.Context(), tenantID, empID, place)
	if err != nil {
		writeServiceError(w, h.log, err, "till check")
		return
	}
	writeJSON(w, http.StatusOK, answer)
}
