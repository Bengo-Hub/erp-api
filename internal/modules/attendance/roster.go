package attendance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffshiftoverride"
	"github.com/Bengo-Hub/erp-api/internal/ent/workshift"
)

// requireShift refuses a work shift that is not the tenant's; nil is no shift.
func (s *Service) requireShift(ctx context.Context, tenantID uuid.UUID, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	ok, err := s.orm.WorkShift.Query().Where(workshift.TenantID(tenantID), workshift.ID(*id)).Exist(ctx)
	if err != nil {
		return fmt.Errorf("attendance: load work shift: %w", err)
	}
	if !ok {
		return fmt.Errorf("work shift %w", ErrNotFound)
	}
	return nil
}

// ---- Staff shift overrides ----

// OverrideInput is the create payload for a date-specific shift override.
type OverrideInput struct {
	EmployeeID   uuid.UUID
	Date         time.Time
	OverrideType string
	WorkShiftID  *uuid.UUID
	StartTime    string
	EndTime      string
	Reason       string
	Status       string // manager-created -> approved; staff self-submission -> pending
	CreatedBy    *uuid.UUID
}

// validateOverride checks the override type and its times: a manual shift or half day needs a
// start and end time (HH:MM), unless a named work shift supplies them; off duty carries none.
func validateOverride(in *OverrideInput) error {
	in.StartTime, in.EndTime = strings.TrimSpace(in.StartTime), strings.TrimSpace(in.EndTime)
	switch in.OverrideType {
	case "off_duty":
		in.StartTime, in.EndTime, in.WorkShiftID = "", "", nil
		return nil
	case "manual_shift", "half_day":
	default:
		return errors.New("override type must be off duty, manual shift or half day")
	}
	if in.WorkShiftID == nil && (in.StartTime == "" || in.EndTime == "") {
		return errors.New("start and end times are required unless the override is off duty")
	}
	for _, t := range []string{in.StartTime, in.EndTime} {
		if t == "" {
			continue
		}
		if _, err := time.Parse("15:04", t); err != nil {
			if _, err2 := time.Parse("15:04:05", t); err2 != nil {
				return fmt.Errorf("invalid time %q (want HH:MM)", t)
			}
		}
	}
	return nil
}

// CreateOverride inserts a tenant-scoped staff shift override (unique per employee/date).
func (s *Service) CreateOverride(ctx context.Context, tenantID uuid.UUID, in OverrideInput) (*ent.StaffShiftOverride, error) {
	if err := validateOverride(&in); err != nil {
		return nil, err
	}
	if _, err := s.loadEmployee(ctx, tenantID, in.EmployeeID); err != nil {
		return nil, err
	}
	if err := s.requireShift(ctx, tenantID, in.WorkShiftID); err != nil {
		return nil, err
	}
	status := in.Status
	if status == "" {
		status = "approved"
	}
	b := s.orm.StaffShiftOverride.Create().
		SetTenantID(tenantID).SetEmployeeID(in.EmployeeID).SetDate(in.Date).
		SetOverrideType(staffshiftoverride.OverrideType(in.OverrideType)).
		SetStatus(staffshiftoverride.Status(status))
	if in.StartTime != "" {
		b = b.SetStartTime(in.StartTime)
	}
	if in.EndTime != "" {
		b = b.SetEndTime(in.EndTime)
	}
	if in.Reason != "" {
		b = b.SetReason(in.Reason)
	}
	if in.CreatedBy != nil {
		b = b.SetCreatedBy(*in.CreatedBy)
	}
	if in.WorkShiftID != nil {
		b = b.SetWorkShiftID(*in.WorkShiftID)
	}
	row, err := b.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: create override: %w", err)
	}
	return row, nil
}

// ---- Weekly shift planner (per-cell, drawable roster) ----
//
// The planner is a drawable employee×date grid. Each filled cell is persisted as a
// StaffShiftOverride keyed uniquely on (tenant, employee, date) — clicking a shift onto a
// cell upserts that row with override_type=manual_shift + work_shift_id; clearing deletes it.
// This reuses the existing override store (no new table) and gives a real resolved grid.

// PlannerCellInput sets one planner cell: a work shift, hours of its own (such as a straight day
// over two shifts), or a day off when it has neither.
type PlannerCellInput struct {
	EmployeeID  uuid.UUID
	Date        time.Time
	WorkShiftID *uuid.UUID
	StartTime   string
	EndTime     string
	CreatedBy   *uuid.UUID
}

// ResolvedCell is the planned shift of one person on one day.
type ResolvedCell struct {
	Employee    uuid.UUID  `json:"employee"`
	Date        string     `json:"date"`
	WorkShiftID *uuid.UUID `json:"work_shift_id,omitempty"`
	ShiftName   string     `json:"shift_name,omitempty"`
	StartTime   string     `json:"start_time,omitempty"`
	EndTime     string     `json:"end_time,omitempty"`
	IsOff       bool       `json:"is_off"`
	// Source is where the shift comes from: override (set in the planner), roster, employee (the
	// person's standard shift) or default.
	Source string `json:"source"`
}

// Planner is the shift planner of a date range: its people and their planned days.
type Planner struct {
	Staff []StaffMember  `json:"staff"`
	Cells []ResolvedCell `json:"data"`
}

// PlannerReason is the reason the weekly shift planner stores on the overrides it writes, so the
// overrides list can tell planner cells from one-off overrides.
const PlannerReason = "Set in shift planner"

// UpsertPlannerCell creates or replaces the cell of one person on one day.
func (s *Service) UpsertPlannerCell(ctx context.Context, tenantID uuid.UUID, in PlannerCellInput) (*ent.StaffShiftOverride, error) {
	cell := OverrideInput{
		EmployeeID: in.EmployeeID, Date: in.Date, OverrideType: "manual_shift",
		WorkShiftID: in.WorkShiftID, StartTime: in.StartTime, EndTime: in.EndTime,
		Reason: PlannerReason, Status: "approved", CreatedBy: in.CreatedBy,
	}
	if in.WorkShiftID == nil && in.StartTime == "" && in.EndTime == "" {
		cell.OverrideType = "off_duty"
	}
	if err := validateOverride(&cell); err != nil {
		return nil, err
	}
	if _, err := s.loadEmployee(ctx, tenantID, in.EmployeeID); err != nil {
		return nil, err
	}
	if err := s.requireShift(ctx, tenantID, in.WorkShiftID); err != nil {
		return nil, err
	}
	existing, err := s.orm.StaffShiftOverride.Query().Where(
		staffshiftoverride.TenantID(tenantID),
		staffshiftoverride.EmployeeID(in.EmployeeID),
		staffshiftoverride.Date(in.Date),
	).First(ctx)
	if ent.IsNotFound(err) {
		return s.CreateOverride(ctx, tenantID, cell)
	}
	if err != nil {
		return nil, fmt.Errorf("attendance: planner cell lookup: %w", err)
	}
	u := existing.Update().
		SetOverrideType(staffshiftoverride.OverrideType(cell.OverrideType)).
		SetStatus(staffshiftoverride.StatusApproved).
		SetReason(PlannerReason)
	if cell.WorkShiftID != nil {
		u = u.SetWorkShiftID(*cell.WorkShiftID)
	} else {
		u = u.ClearWorkShiftID()
	}
	if cell.StartTime != "" {
		u = u.SetStartTime(cell.StartTime)
	} else {
		u = u.ClearStartTime()
	}
	if cell.EndTime != "" {
		u = u.SetEndTime(cell.EndTime)
	} else {
		u = u.ClearEndTime()
	}
	row, err := u.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: update planner cell: %w", err)
	}
	return row, nil
}

// ClearPlannerCell deletes the cell for (employee, date), if any.
func (s *Service) ClearPlannerCell(ctx context.Context, tenantID, employeeID uuid.UUID, date time.Time) error {
	_, err := s.orm.StaffShiftOverride.Delete().Where(
		staffshiftoverride.TenantID(tenantID),
		staffshiftoverride.EmployeeID(employeeID),
		staffshiftoverride.Date(date),
	).Exec(ctx)
	if err != nil {
		return fmt.Errorf("attendance: clear planner cell: %w", err)
	}
	return nil
}

// maxPlannerDays bounds one planner request.
const maxPlannerDays = 62

// ResolvePlanner returns the staff of an outlet (or of the company) and the shift each is planned
// to work on every day of [from, to]: a change made in the planner, else the roster, else the
// person's standard shift, as the clock-in station and the absence check see it. Days without any
// planned shift have no cell.
func (s *Service) ResolvePlanner(ctx context.Context, tenantID uuid.UUID, from, to time.Time, outletID *uuid.UUID) (*Planner, error) {
	from, to = dateOnly(from), dateOnly(to)
	if last := from.AddDate(0, 0, maxPlannerDays-1); to.After(last) {
		to = last
	}
	staff, err := s.Staff(ctx, tenantID, outletID)
	if err != nil {
		return nil, err
	}
	st, err := s.GetSettings(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	keys := []empDay{}
	for _, p := range staff {
		for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
			keys = append(keys, empDay{p.ID, d})
		}
	}
	days, err := s.resolveShifts(ctx, tenantID, keys, st)
	if err != nil {
		return nil, err
	}
	shifts, err := s.orm.WorkShift.Query().Where(workshift.TenantID(tenantID)).Order(ent.Asc(workshift.FieldName)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: planner shifts: %w", err)
	}
	// Roster slots hold times only; a slot with the times of a work shift is shown as that shift.
	byTimes := map[[2]string]*ent.WorkShift{}
	for _, sh := range shifts {
		if sh.StartTime == nil || sh.EndTime == nil {
			continue
		}
		if at := [2]string{*sh.StartTime, *sh.EndTime}; byTimes[at] == nil {
			byTimes[at] = sh
		}
	}
	out := &Planner{Staff: staff, Cells: make([]ResolvedCell, 0, len(keys))}
	for _, k := range keys {
		ds := days[k]
		if ds.Source == "" || ds.Source == ShiftFromNone {
			continue
		}
		c := ResolvedCell{Employee: k.Emp, Date: k.Day.Format(time.DateOnly), Source: ds.Source, IsOff: ds.Off}
		if !ds.Off {
			c.WorkShiftID, c.ShiftName, c.StartTime, c.EndTime = ds.ShiftID, ds.Name, ds.Start, ds.End
			if sh := byTimes[[2]string{ds.Start, ds.End}]; c.WorkShiftID == nil && sh != nil {
				c.WorkShiftID, c.ShiftName = &sh.ID, sh.Name
			}
		}
		out.Cells = append(out.Cells, c)
	}
	return out, nil
}

// ListOverrides returns one page of shift overrides, newest first, with the total.
func (s *Service) ListOverrides(ctx context.Context, tenantID uuid.UUID, f ListFilter, limit, offset int) ([]*ent.StaffShiftOverride, int, error) {
	q := s.orm.StaffShiftOverride.Query().Where(staffshiftoverride.TenantID(tenantID),
		f.People.On(tenantID, staffshiftoverride.FieldEmployeeID))
	if f.Status != "" {
		q = q.Where(staffshiftoverride.StatusEQ(staffshiftoverride.Status(f.Status)))
	}
	if f.From != nil {
		q = q.Where(staffshiftoverride.DateGTE(*f.From))
	}
	if f.To != nil {
		q = q.Where(staffshiftoverride.DateLT(f.To.AddDate(0, 0, 1)))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("attendance: count shift overrides: %w", err)
	}
	rows, err := q.Order(ent.Desc(staffshiftoverride.FieldDate), ent.Asc(staffshiftoverride.FieldID)).
		Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("attendance: list shift overrides: %w", err)
	}
	return rows, total, nil
}

// UpdateOverride edits a tenant-scoped override with the create validation. A row the weekly
// shift planner wrote keeps its work shift while it stays a manual shift, so the planner cell
// still shows that shift; turning it into off duty or a half day drops the shift. A blank status
// keeps the current one. The planner reads the same rows, so the edit shows there at once.
func (s *Service) UpdateOverride(ctx context.Context, tenantID, id uuid.UUID, in OverrideInput) (*ent.StaffShiftOverride, error) {
	existing, err := s.orm.StaffShiftOverride.Query().
		Where(staffshiftoverride.TenantID(tenantID), staffshiftoverride.ID(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, fmt.Errorf("shift override %w", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("attendance: load override: %w", err)
	}
	in.WorkShiftID = nil
	if in.OverrideType == "manual_shift" {
		in.WorkShiftID = existing.WorkShiftID
	}
	if err := validateOverride(&in); err != nil {
		return nil, err
	}
	if _, err := s.loadEmployee(ctx, tenantID, in.EmployeeID); err != nil {
		return nil, err
	}
	u := existing.Update().
		SetEmployeeID(in.EmployeeID).SetDate(in.Date).
		SetOverrideType(staffshiftoverride.OverrideType(in.OverrideType))
	if in.Status != "" {
		u = u.SetStatus(staffshiftoverride.Status(in.Status))
	}
	if in.WorkShiftID != nil {
		u = u.SetWorkShiftID(*in.WorkShiftID)
	} else {
		u = u.ClearWorkShiftID()
	}
	if in.StartTime != "" {
		u = u.SetStartTime(in.StartTime)
	} else {
		u = u.ClearStartTime()
	}
	if in.EndTime != "" {
		u = u.SetEndTime(in.EndTime)
	} else {
		u = u.ClearEndTime()
	}
	if r := strings.TrimSpace(in.Reason); r != "" {
		u = u.SetReason(r)
	} else {
		u = u.ClearReason()
	}
	row, err := u.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: update override: %w", err)
	}
	return row, nil
}

// DeleteOverride removes a tenant-scoped override. Planner cells are these same rows, so
// deleting one written by the weekly shift planner clears that cell.
func (s *Service) DeleteOverride(ctx context.Context, tenantID, id uuid.UUID) error {
	n, err := s.orm.StaffShiftOverride.Delete().
		Where(staffshiftoverride.TenantID(tenantID), staffshiftoverride.ID(id)).Exec(ctx)
	if err != nil {
		return fmt.Errorf("attendance: delete override: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("shift override %w", ErrNotFound)
	}
	return nil
}
