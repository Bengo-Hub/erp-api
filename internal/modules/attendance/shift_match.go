package attendance

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
)

const (
	// ShiftForced is a shift HR named when they clocked somebody in.
	ShiftForced = "forced"
	// ShiftFromClockIn is a shift taken from the time somebody came in, because nothing was planned for
	// them that day or they came for another shift than the planned one.
	ShiftFromClockIn = "clock_in"
)

// matchWindow is how long before its start a shift can take somebody who comes in.
const matchWindow = 4 * time.Hour

// shiftsOf lists the work shifts of an outlet: its own, then those of every outlet. Without an outlet
// it lists them all.
func (c *shiftCatalog) shiftsOf(outlet *uuid.UUID) []*ent.WorkShift {
	if outlet == nil {
		return c.list
	}
	var own, shared []*ent.WorkShift
	for _, sh := range c.list {
		switch {
		case sh.OutletID == nil:
			shared = append(shared, sh)
		case *sh.OutletID == *outlet:
			own = append(own, sh)
		}
	}
	return append(own, shared...)
}

// identify names hours that were planned without a work shift, as a roster does: it keeps times only.
// The hours of one shift are that shift. Hours from the start of one to the end of another are a
// straight day: it gets both names and no shift of its own.
func (c *shiftCatalog) identify(ds DayShift, day time.Time, outlet *uuid.UUID, st Settings) DayShift {
	if ds.ShiftID != nil || ds.Off || ds.Start == "" || ds.End == "" {
		return ds
	}
	first, last := "", ""
	for _, sh := range c.shiftsOf(outlet) {
		of := c.day(sh.ID, day, st)
		if of.Start == ds.Start && of.End == ds.End {
			ds.ShiftID, ds.Name, ds.Grace = of.ShiftID, of.Name, of.Grace
			return ds
		}
		if of.Start == ds.Start && first == "" {
			first = of.Name
		}
		if of.End == ds.End && last == "" {
			last = of.Name
		}
	}
	if first != "" && last != "" {
		ds.Name = first + " and " + last
	}
	return ds
}

// workedShift is the shift somebody works who came in at a time. The plan holds for everybody who
// comes late: three hours late for the morning is not on time for the evening. It also holds when it was
// made for that very day. Somebody without a plan gets the shift that starts closest to when they came,
// and so does somebody who comes before the planned start and closer to the start of another shift.
func workedShift(in evalInput) DayShift {
	plan := in.Shift
	if !in.Settings.MatchShift || in.CheckIn == nil || in.Loc == nil || plan.shifts == nil || plan.Source == ShiftForced {
		return plan
	}
	at := *in.CheckIn
	best, closest := plan, time.Duration(-1)
	if !plan.Off && plan.Start != "" {
		start, end, ok := shiftWindow(in.WorkDate, plan.Start, plan.End, in.Loc)
		if !ok || plan.Source == ShiftFromOverride || (!at.Before(start) && at.Before(end)) {
			return plan
		}
		if at.Before(start) {
			closest = start.Sub(at)
		}
	}
	for _, sh := range plan.shifts.shiftsOf(in.Outlet) {
		of := plan.shifts.day(sh.ID, in.WorkDate, in.Settings)
		start, end, ok := shiftWindow(in.WorkDate, of.Start, of.End, in.Loc)
		if !ok || at.Before(start.Add(-matchWindow)) || !at.Before(end) {
			continue
		}
		if gap := start.Sub(at).Abs(); closest < 0 || gap < closest {
			best, closest = of, gap
			best.Source, best.Off, best.shifts = ShiftFromClockIn, false, plan.shifts
		}
	}
	return best
}

// chosenShift is the shift a record keeps when it is worked out again: the one HR named, or the one it
// got while nothing was planned. A shift taken from the clock-in is found again from the time.
func chosenShift(r *ent.AttendanceRecord) (id *uuid.UUID, explicit bool) {
	if r == nil || r.Metadata["shift_source"] == ShiftFromClockIn {
		return nil, false
	}
	return r.WorkShiftID, r.Metadata["shift_source"] == ShiftForced
}

// lookBack and lookAhead bound what ShiftNow reads: the last clock-in of somebody without a plan, and
// the next change of the plan.
const (
	lookBack  = 14
	lookAhead = 14
)

// CurrentShift is the shift somebody works now, for their staff page.
type CurrentShift struct {
	DayShift
	// Date is the day the shift is of: today, or the last clock-in of somebody nothing is planned for.
	Date string `json:"date"`
	// Planned is today's plan when they came in for another shift.
	Planned *DayShift  `json:"planned,omitempty"`
	Next    *NextShift `json:"next,omitempty"`
}

// NextShift is the first day the plan changes.
type NextShift struct {
	DayShift
	Date string `json:"date"`
}

// ShiftNow is the shift of a person at a moment: the one they clocked in for today, else the one
// planned for today, else the one they last clocked in for. It follows the roster by itself, so
// nobody keeps it up to date.
func (s *Service) ShiftNow(ctx context.Context, tenantID, employeeID uuid.UUID, now time.Time) (*CurrentShift, error) {
	emp, err := s.loadEmployee(ctx, tenantID, employeeID)
	if err != nil {
		return nil, err
	}
	dc, err := s.resolveDay(ctx, tenantID, emp, nil, time.Time{}, now, nil, false)
	if err != nil {
		return nil, err
	}
	last, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID),
		attendancerecord.EmployeeID(employeeID), attendancerecord.CheckInNotNil(),
		attendancerecord.DateGTE(dc.WorkDate.AddDate(0, 0, -lookBack)), attendancerecord.DateLTE(dc.WorkDate),
	).Order(ent.Desc(attendancerecord.FieldDate)).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("attendance: last clock-in: %w", err)
	}
	plan := dc.Shift
	out := &CurrentShift{DayShift: plan, Date: dc.WorkDate.Format(time.DateOnly)}
	if last != nil && (plan.Source == ShiftFromNone || dateOnly(last.Date).Equal(dc.WorkDate)) {
		id, explicit := chosenShift(last)
		of, err := s.resolveDay(ctx, tenantID, emp, last.OutletID, last.Date, *last.CheckIn, id, explicit)
		if err != nil {
			return nil, err
		}
		worked := workedShift(of.input(last.CheckIn, last.CheckOut))
		out.DayShift, out.Date = worked, of.WorkDate.Format(time.DateOnly)
		if worked.Source == ShiftFromClockIn && plan.Source != ShiftFromNone {
			out.Planned = &plan
		}
	}
	if plan.Source == ShiftFromNone {
		return out, nil
	}

	keys := make([]empDay, lookAhead)
	for i := range keys {
		keys[i] = empDay{employeeID, dc.WorkDate.AddDate(0, 0, i+1)}
	}
	days, err := s.resolveShifts(ctx, tenantID, keys, dc.Settings)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if d := days[k]; d.Source != ShiftFromNone && (d.Off != plan.Off || d.Start != plan.Start || d.End != plan.End) {
			out.Next = &NextShift{DayShift: d, Date: k.Day.Format(time.DateOnly)}
			break
		}
	}
	return out, nil
}
