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
// clock-in already there stays. Ending the shift clocks out, unless a later clock-out exists.
func (s *Service) RecordTillShift(ctx context.Context, shift TillShift) (string, error) {
	emp := shift.Employee
	if emp.Deleted || emp.Terminated || attendanceMode(emp) == AttendanceModeNone {
		return TillIgnored, nil
	}
	st, err := s.GetSettings(ctx, emp.TenantID)
	if err != nil {
		return "", err
	}
	if !st.TillClock {
		return TillIgnored, nil
	}
	if shift.Ended {
		later, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(emp.TenantID), attendancerecord.EmployeeID(emp.ID),
			attendancerecord.CheckInLTE(shift.At), attendancerecord.CheckOutGTE(shift.At)).Exist(ctx)
		if err != nil {
			return "", fmt.Errorf("attendance: later clock-out: %w", err)
		}
		if later {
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
