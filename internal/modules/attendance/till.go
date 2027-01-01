package attendance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/geo"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// TillShift is a shift somebody started or ended on the till with their own login (pos-api's
// pos.shift.opened and pos.shift.closed).
type TillShift struct {
	Employee *ent.Employee
	Ended    bool
	At       time.Time
	Outlet   string
	Place    TillPlace
}

// TillPlace is where the shift was started or ended, as far as the POS knows. The POS opens in any
// browser, so a shift alone does not show that somebody is at work.
type TillPlace struct {
	// OwnTill is true on a till that stays at the outlet: a manager marked that browser in the POS.
	OwnTill   bool
	Location  *geo.Point
	AccuracyM float64
}

// Why a shift started or ended on the till does not count for attendance.
const (
	TillNeedsLocation = "location_needed" // not on an own till and no location was given
	TillOutside       = "outside"         // outside every work site
	TillNoSite        = "no_site"         // not on an own till and the company has drawn no work site
)

// TillAnswer says what a shift started or ended on the till means for somebody's attendance.
type TillAnswer struct {
	// Follows is false when till shifts say nothing about this person: turned off for the company, or
	// their hours are not kept.
	Follows bool `json:"follows"`
	// Counts is true when the place is good enough for a clock-in or clock-out.
	Counts bool        `json:"counts"`
	Reason string      `json:"reason,omitempty"`
	State  string      `json:"state,omitempty"` // StationOut, StationIn or StationDone
	Fence  FenceResult `json:"fence"`
}

// Outcomes of a till shift.
const (
	TillRecorded = "recorded"
	TillIgnored  = "ignored" // turned off, not followed, or the day already says it
	TillAway     = "away"    // made somewhere else than at work
)

// tillFollows says whether till shifts clock this person in and out.
func (s *Service) tillFollows(ctx context.Context, emp *ent.Employee, st Settings) (bool, error) {
	if !st.TillClock {
		return false, nil
	}
	kept, err := s.hoursKept(ctx, emp.TenantID)
	if err != nil {
		return false, err
	}
	followed, err := currentStaff(s.orm.Employee.Query(), emp.TenantID, nil).Where(employee.ID(emp.ID), kept).Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("attendance: person of the till shift: %w", err)
	}
	return followed, nil
}

// atWork decides whether a till shift made at place counts. An own till always does. Any other
// browser has to be inside a work site, in both geo modes: starting a shift is not a request to
// clock in, so there is nothing for HR to review. Field staff clock in anywhere, and so does
// everybody in a company that switched the location check off.
func (s *Service) atWork(ctx context.Context, emp *ent.Employee, place TillPlace, st Settings) (counts bool, reason string, fence FenceResult, err error) {
	if place.OwnTill || st.GeoMode == GeoModeOff || attendanceMode(emp) == AttendanceModeField {
		return true, "", fence, nil
	}
	sites, err := s.sitesFor(ctx, emp.TenantID, emp.OutletID)
	if err != nil {
		return false, "", fence, fmt.Errorf("attendance: work sites: %w", err)
	}
	if len(sites) == 0 {
		return false, TillNoSite, fence, nil
	}
	if place.Location == nil || !geo.Valid(*place.Location) || (place.Location.Lat == 0 && place.Location.Lng == 0) {
		return false, TillNeedsLocation, fence, nil
	}
	fence = checkFence(*place.Location, sites, toleranceFor(place.AccuracyM, st.GeoToleranceM))
	if !fence.Inside {
		return false, TillOutside, fence, nil
	}
	return true, "", fence, nil
}

// TillCheck answers, before or while a shift starts or ends on the till, whether it clocks the
// person in or out. RecordTillShift decides by the same rules when the shift event arrives.
func (s *Service) TillCheck(ctx context.Context, tenantID, empID uuid.UUID, place TillPlace) (TillAnswer, error) {
	emp, err := s.loadEmployee(ctx, tenantID, empID)
	if err != nil {
		return TillAnswer{}, err
	}
	st, err := s.GetSettings(ctx, tenantID)
	if err != nil {
		return TillAnswer{}, err
	}
	follows, err := s.tillFollows(ctx, emp, st)
	if err != nil || !follows {
		return TillAnswer{}, err
	}
	a := TillAnswer{Follows: true}
	if a.Counts, a.Reason, a.Fence, err = s.atWork(ctx, emp, place, st); err != nil {
		return TillAnswer{}, err
	}
	zones, err := s.loadZones(ctx, tenantID)
	if err != nil {
		return TillAnswer{}, fmt.Errorf("attendance: zones: %w", err)
	}
	days, err := s.dayStates(ctx, tenantID, []*ent.Employee{emp}, time.Now(), st, zones)
	if err != nil {
		return TillAnswer{}, err
	}
	a.State = days[emp.ID].State
	return a, nil
}

// RecordTillShift keeps attendance in step with the till. Starting a shift clocks in whoever has
// not clocked in yet that day, so somebody who walked past the station is not marked absent; a
// clock-in already there stays. Ending the shift clocks out, unless the person clocked out
// themselves another way or a later end is already known. A shift started or ended away from work
// changes nothing (atWork).
func (s *Service) RecordTillShift(ctx context.Context, shift TillShift) (string, error) {
	emp := shift.Employee
	st, err := s.GetSettings(ctx, emp.TenantID)
	if err != nil {
		return "", err
	}
	follows, err := s.tillFollows(ctx, emp, st)
	if err != nil {
		return "", err
	}
	if !follows {
		return TillIgnored, nil
	}
	counts, _, fence, err := s.atWork(ctx, emp, shift.Place, st)
	if err != nil {
		return "", err
	}
	if !counts {
		return TillAway, nil
	}
	if shift.Ended {
		last, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(emp.TenantID), attendancerecord.EmployeeID(emp.ID),
			attendancerecord.CheckInLTE(shift.At)).Order(ent.Desc(attendancerecord.FieldCheckIn)).First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return "", fmt.Errorf("attendance: day of the till shift: %w", err)
		}
		if last != nil && last.CheckOut != nil &&
			(!last.CheckOut.Before(shift.At) || last.Metadata[metaOutSource] != string(attendancepunch.SourcePos)) {
			return TillIgnored, nil
		}
	}
	extra := map[string]any{"own_till": shift.Place.OwnTill}
	if p := shift.Place.Location; p != nil && !shift.Place.OwnTill {
		extra["geo"] = geoTag(*p, shift.Place.AccuracyM, fence, attendanceMode(emp) == AttendanceModeField)
	}
	if outlet := strings.TrimSpace(shift.Outlet); outlet != "" {
		extra["till"] = outlet
	}
	_, err = s.clockAt(ctx, emp, clockAtInput{Source: attendancepunch.SourcePos, Out: shift.Ended, At: shift.At.UTC(), Extra: extra}, st)
	var refused *refuse.Error
	if errors.Is(err, ErrClockedIn) || errors.Is(err, ErrNotClockedIn) || errors.As(err, &refused) {
		return TillIgnored, nil
	}
	if err != nil {
		return "", err
	}
	return TillRecorded, nil
}
