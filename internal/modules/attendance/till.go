package attendance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
}

// Outcomes of a till shift.
const (
	TillRecorded = "recorded"
	TillIgnored  = "ignored" // turned off, not followed, or the day already says it
)

// RecordTillShift keeps attendance in step with the till. Starting a shift clocks in whoever has
// not clocked in yet that day, so somebody who walked past the station is not marked absent; a
// clock-in already there stays. Ending the shift clocks out, unless the person clocked out
// themselves another way or a later end is already known.
func (s *Service) RecordTillShift(ctx context.Context, shift TillShift) (string, error) {
	emp := shift.Employee
	st, err := s.GetSettings(ctx, emp.TenantID)
	if err != nil {
		return "", err
	}
	if !st.TillClock {
		return TillIgnored, nil
	}
	kept, err := s.hoursKept(ctx, emp.TenantID)
	if err != nil {
		return "", err
	}
	followed, err := currentStaff(s.orm.Employee.Query(), emp.TenantID, nil).Where(employee.ID(emp.ID), kept).Exist(ctx)
	if err != nil {
		return "", fmt.Errorf("attendance: person of the till shift: %w", err)
	}
	if !followed {
		return TillIgnored, nil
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
	extra := map[string]any{}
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
