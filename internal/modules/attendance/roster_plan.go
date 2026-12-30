package attendance

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/ent/shiftassignment"
	"github.com/Bengo-Hub/erp-api/internal/ent/shiftroster"
	"github.com/Bengo-Hub/erp-api/internal/ent/shiftrosterslot"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// A roster is one repeating plan: its people, and the hours of each of them on every day of the
// cycle. It is read and saved as a whole. Behind it a person has one slot per day of the cycle and
// an assignment, which says from when until when they follow the roster.

const (
	// maxCycleDays is the longest cycle: twelve weeks.
	maxCycleDays = 84
	// maxRosterPeople bounds one roster.
	maxRosterPeople = 1000
	slotBatch       = 1000
)

// RosterSummary is a roster in the list, with the number of people who follow it.
type RosterSummary struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CycleDays int       `json:"cycle_days"`
	StartDate string    `json:"start_date"`
	People    int       `json:"people"`
}

// RosterPlan is a roster with everybody on it.
type RosterPlan struct {
	ID        uuid.UUID      `json:"id"`
	Name      string         `json:"name"`
	CycleDays int            `json:"cycle_days"`
	StartDate string         `json:"start_date"`
	People    []RosterPerson `json:"people"`
}

// RosterPerson is one person's row of the plan. A day that is missing follows their standard shift.
type RosterPerson struct {
	EmployeeID uuid.UUID   `json:"employee_id"`
	Name       string      `json:"name,omitempty"`
	Days       []RosterDay `json:"days"`
}

// RosterDay is what one person does on one day of the cycle: hours, or a day off.
type RosterDay struct {
	CycleDay  int    `json:"cycle_day"` // from 1
	StartTime string `json:"start_time,omitempty"`
	EndTime   string `json:"end_time,omitempty"`
	IsOff     bool   `json:"is_off_day"`
}

// validate checks and tidies a plan before it is saved.
func (p *RosterPlan) validate() (time.Time, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return time.Time{}, refuse.Because("Give the roster a name.")
	}
	if p.CycleDays < 1 || p.CycleDays > maxCycleDays {
		return time.Time{}, refuse.Because("A roster repeats after 1 to %d days.", maxCycleDays)
	}
	start, err := time.Parse(time.DateOnly, p.StartDate)
	if err != nil {
		return time.Time{}, refuse.Because("Choose the first day of the roster.")
	}
	if len(p.People) > maxRosterPeople {
		return time.Time{}, refuse.Because("A roster holds at most %d people.", maxRosterPeople)
	}
	seen := map[uuid.UUID]bool{}
	for i := range p.People {
		person := &p.People[i]
		if seen[person.EmployeeID] {
			return time.Time{}, refuse.Because("Somebody is on the roster twice.")
		}
		seen[person.EmployeeID] = true
		days := map[int]bool{}
		for j := range person.Days {
			d := &person.Days[j]
			if d.CycleDay < 1 || d.CycleDay > p.CycleDays || days[d.CycleDay] {
				return time.Time{}, refuse.Because("Day %d does not fit a roster of %d days.", d.CycleDay, p.CycleDays)
			}
			days[d.CycleDay] = true
			if d.IsOff {
				d.StartTime, d.EndTime = "", ""
				continue
			}
			for _, at := range []string{d.StartTime, d.EndTime} {
				if _, err := time.Parse("15:04", at); err != nil {
					return time.Time{}, refuse.Because("Day %d needs a start and an end time, or a day off.", d.CycleDay)
				}
			}
		}
	}
	return start, nil
}

// followedFrom is the condition for assignments that still count on or after a day.
func followedFrom(day time.Time) predicate.ShiftAssignment {
	return shiftassignment.And(shiftassignment.IsActive(true),
		shiftassignment.Or(shiftassignment.EndDateIsNil(), shiftassignment.EndDateGTE(day)))
}

// ListRosters returns the company's rosters with the number of people who follow each today.
func (s *Service) ListRosters(ctx context.Context, tenantID uuid.UUID) ([]RosterSummary, error) {
	rows, err := s.orm.ShiftRoster.Query().Where(shiftroster.TenantID(tenantID)).Order(ent.Asc(shiftroster.FieldName)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: list rosters: %w", err)
	}
	var counts []struct {
		RosterID uuid.UUID `json:"roster_id"`
		Count    int       `json:"count"`
	}
	if err := s.orm.ShiftAssignment.Query().Where(shiftassignment.TenantID(tenantID), followedFrom(dateOnly(time.Now()))).
		GroupBy(shiftassignment.FieldRosterID).Aggregate(ent.Count()).Scan(ctx, &counts); err != nil {
		return nil, fmt.Errorf("attendance: count roster people: %w", err)
	}
	people := map[uuid.UUID]int{}
	for _, c := range counts {
		people[c.RosterID] = c.Count
	}
	out := make([]RosterSummary, len(rows))
	for i, r := range rows {
		out[i] = RosterSummary{ID: r.ID, Name: r.Name, CycleDays: r.CycleDays, StartDate: r.StartDate.Format(time.DateOnly), People: people[r.ID]}
	}
	return out, nil
}

// Roster reads one roster with its people and their days.
func (s *Service) Roster(ctx context.Context, tenantID, id uuid.UUID) (*RosterPlan, error) {
	r, err := s.orm.ShiftRoster.Query().Where(shiftroster.TenantID(tenantID), shiftroster.ID(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, fmt.Errorf("roster %w", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("attendance: load roster: %w", err)
	}
	assigns, err := s.orm.ShiftAssignment.Query().
		Where(shiftassignment.TenantID(tenantID), shiftassignment.RosterID(id), followedFrom(dateOnly(time.Now()))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: load roster people: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(assigns))
	for _, a := range assigns {
		ids = append(ids, a.EmployeeID)
	}
	emps, err := currentStaff(s.orm.Employee.Query(), tenantID, nil).Where(employee.IDIn(ids...)).
		Order(ent.Asc(employee.FieldFirstName), ent.Asc(employee.FieldLastName)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: load roster names: %w", err)
	}
	slots, err := s.orm.ShiftRosterSlot.Query().
		Where(shiftrosterslot.TenantID(tenantID), shiftrosterslot.RosterID(id), shiftrosterslot.EmployeeIDIn(ids...), shiftrosterslot.CycleDayLTE(r.CycleDays)).
		Order(ent.Asc(shiftrosterslot.FieldCycleDay)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: load roster days: %w", err)
	}
	days := map[uuid.UUID][]RosterDay{}
	for _, sl := range slots {
		d := RosterDay{CycleDay: sl.CycleDay, IsOff: sl.IsOffDay}
		if !sl.IsOffDay && sl.StartTime != nil && sl.EndTime != nil {
			d.StartTime, d.EndTime = *sl.StartTime, *sl.EndTime
		}
		days[sl.EmployeeID] = append(days[sl.EmployeeID], d)
	}
	plan := &RosterPlan{ID: r.ID, Name: r.Name, CycleDays: r.CycleDays, StartDate: r.StartDate.Format(time.DateOnly), People: make([]RosterPerson, 0, len(emps))}
	for _, e := range emps {
		p := RosterPerson{EmployeeID: e.ID, Name: personName(e), Days: days[e.ID]}
		if p.Days == nil {
			p.Days = []RosterDay{}
		}
		plan.People = append(plan.People, p)
	}
	return plan, nil
}

// SaveRoster creates a roster (nil id) or replaces one, with its people and their days, all or
// nothing. A person follows one roster at a time: whoever is added leaves the roster they were on
// the day before they start here. Somebody taken off keeps their past days.
func (s *Service) SaveRoster(ctx context.Context, tenantID uuid.UUID, id *uuid.UUID, plan RosterPlan) (*RosterPlan, error) {
	start, err := plan.validate()
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(plan.People))
	for _, p := range plan.People {
		ids = append(ids, p.EmployeeID)
	}
	if n, err := currentStaff(s.orm.Employee.Query(), tenantID, nil).Where(employee.IDIn(ids...)).Count(ctx); err != nil {
		return nil, fmt.Errorf("attendance: check roster people: %w", err)
	} else if n != len(ids) {
		return nil, ErrEmployeeNotFound
	}
	var saved uuid.UUID
	err = s.inTx(ctx, func(tx *ent.Tx) error {
		if id == nil {
			r, err := tx.ShiftRoster.Create().SetTenantID(tenantID).SetName(plan.Name).SetCycleDays(plan.CycleDays).SetStartDate(start).Save(ctx)
			if err != nil {
				return fmt.Errorf("attendance: create roster: %w", err)
			}
			saved = r.ID
			return saveRosterPeople(ctx, tx, tenantID, r, start, plan)
		}
		saved = *id
		r, err := tx.ShiftRoster.Query().Where(shiftroster.TenantID(tenantID), shiftroster.ID(saved)).ForUpdate().Only(ctx)
		if ent.IsNotFound(err) {
			return fmt.Errorf("roster %w", ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("attendance: load roster: %w", err)
		}
		if err := tx.ShiftRoster.UpdateOneID(saved).SetName(plan.Name).SetCycleDays(plan.CycleDays).SetStartDate(start).Exec(ctx); err != nil {
			return fmt.Errorf("attendance: save roster: %w", err)
		}
		return saveRosterPeople(ctx, tx, tenantID, r, start, plan)
	})
	if err != nil {
		return nil, err
	}
	return s.Roster(ctx, tenantID, saved)
}

// saveRosterPeople brings the assignments and slots of a roster in line with the plan. r is the
// roster as it was before the save.
func saveRosterPeople(ctx context.Context, tx *ent.Tx, tenantID uuid.UUID, r *ent.ShiftRoster, start time.Time, plan RosterPlan) error {
	today := dateOnly(time.Now())
	was := dateOnly(r.StartDate)
	all, err := tx.ShiftAssignment.Query().Where(shiftassignment.TenantID(tenantID), shiftassignment.RosterID(r.ID)).All(ctx)
	if err != nil {
		return fmt.Errorf("attendance: load roster people: %w", err)
	}
	current := map[uuid.UUID]*ent.ShiftAssignment{}
	for _, a := range all {
		if a.IsActive && (a.EndDate == nil || !dateOnly(*a.EndDate).Before(today)) {
			current[a.EmployeeID] = a
		}
	}

	// Somebody new follows the roster from its first day; once others have been on it, from today.
	joins := start
	if len(all) > 0 && today.After(start) {
		joins = today
	}
	keep := map[uuid.UUID]bool{}
	var added []uuid.UUID
	for _, p := range plan.People {
		keep[p.EmployeeID] = true
		a := current[p.EmployeeID]
		if a == nil {
			added = append(added, p.EmployeeID)
			continue
		}
		if !start.Equal(was) && dateOnly(a.StartDate).Equal(was) {
			if err := tx.ShiftAssignment.UpdateOne(a).SetStartDate(start).Exec(ctx); err != nil {
				return fmt.Errorf("attendance: move roster start: %w", err)
			}
		}
	}
	if len(added) > 0 {
		if err := leaveOtherRosters(ctx, tx, tenantID, r.ID, added, joins); err != nil {
			return err
		}
		rows := make([]*ent.ShiftAssignmentCreate, len(added))
		for i, emp := range added {
			rows[i] = tx.ShiftAssignment.Create().SetTenantID(tenantID).SetEmployeeID(emp).SetRosterID(r.ID).SetStartDate(joins).SetIsActive(true)
		}
		if err := tx.ShiftAssignment.CreateBulk(rows...).Exec(ctx); err != nil {
			return fmt.Errorf("attendance: add roster people: %w", err)
		}
	}

	replaced := make([]uuid.UUID, 0, len(plan.People))
	for _, p := range plan.People {
		replaced = append(replaced, p.EmployeeID)
	}
	for emp, a := range current {
		if keep[emp] {
			continue
		}
		if dateOnly(a.StartDate).Before(today) {
			// The days already worked keep their plan.
			err = tx.ShiftAssignment.UpdateOne(a).SetEndDate(today.AddDate(0, 0, -1)).Exec(ctx)
		} else {
			replaced = append(replaced, emp)
			err = tx.ShiftAssignment.DeleteOne(a).Exec(ctx)
		}
		if err != nil {
			return fmt.Errorf("attendance: take somebody off the roster: %w", err)
		}
	}

	if _, err := tx.ShiftRosterSlot.Delete().
		Where(shiftrosterslot.TenantID(tenantID), shiftrosterslot.RosterID(r.ID), shiftrosterslot.EmployeeIDIn(replaced...)).Exec(ctx); err != nil {
		return fmt.Errorf("attendance: replace roster days: %w", err)
	}
	var slots []*ent.ShiftRosterSlotCreate
	for _, p := range plan.People {
		for _, d := range p.Days {
			b := tx.ShiftRosterSlot.Create().SetTenantID(tenantID).SetRosterID(r.ID).SetEmployeeID(p.EmployeeID).SetCycleDay(d.CycleDay).SetIsOffDay(d.IsOff)
			if !d.IsOff {
				b.SetStartTime(d.StartTime).SetEndTime(d.EndTime)
			}
			slots = append(slots, b)
		}
	}
	for len(slots) > 0 {
		n := min(slotBatch, len(slots))
		if err := tx.ShiftRosterSlot.CreateBulk(slots[:n]...).Exec(ctx); err != nil {
			return fmt.Errorf("attendance: save roster days: %w", err)
		}
		slots = slots[n:]
	}
	return nil
}

// leaveOtherRosters ends the time people spend on other rosters the day before from. A roster they
// are to join later stays as planned.
func leaveOtherRosters(ctx context.Context, tx *ent.Tx, tenantID, rosterID uuid.UUID, people []uuid.UUID, from time.Time) error {
	if _, err := tx.ShiftAssignment.Delete().Where(
		shiftassignment.TenantID(tenantID), shiftassignment.EmployeeIDIn(people...), shiftassignment.RosterIDNEQ(rosterID),
		shiftassignment.IsActive(true), shiftassignment.StartDate(from),
	).Exec(ctx); err != nil {
		return fmt.Errorf("attendance: leave the other roster: %w", err)
	}
	if err := tx.ShiftAssignment.Update().Where(
		shiftassignment.TenantID(tenantID), shiftassignment.EmployeeIDIn(people...), shiftassignment.RosterIDNEQ(rosterID),
		shiftassignment.IsActive(true), shiftassignment.StartDateLT(from),
		shiftassignment.Or(shiftassignment.EndDateIsNil(), shiftassignment.EndDateGTE(from)),
	).SetEndDate(from.AddDate(0, 0, -1)).Exec(ctx); err != nil {
		return fmt.Errorf("attendance: leave the other roster: %w", err)
	}
	return nil
}

// DeleteRoster removes a roster with its days and the time people spent on it.
func (s *Service) DeleteRoster(ctx context.Context, tenantID, id uuid.UUID) error {
	return s.inTx(ctx, func(tx *ent.Tx) error {
		n, err := tx.ShiftRoster.Delete().Where(shiftroster.TenantID(tenantID), shiftroster.ID(id)).Exec(ctx)
		if err != nil {
			return fmt.Errorf("attendance: delete roster: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("roster %w", ErrNotFound)
		}
		if _, err := tx.ShiftRosterSlot.Delete().Where(shiftrosterslot.TenantID(tenantID), shiftrosterslot.RosterID(id)).Exec(ctx); err != nil {
			return fmt.Errorf("attendance: delete roster days: %w", err)
		}
		if _, err := tx.ShiftAssignment.Delete().Where(shiftassignment.TenantID(tenantID), shiftassignment.RosterID(id)).Exec(ctx); err != nil {
			return fmt.Errorf("attendance: delete roster people: %w", err)
		}
		return nil
	})
}
