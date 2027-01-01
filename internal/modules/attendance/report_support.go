package attendance

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
)

// Helpers the reports module uses, so attendance rules (who is expected to work, how a door
// event is described) live in one place.

// AccessReason is the access log label for a door event.
func AccessReason(e *ent.AccessEvent) string { return accessReason(e) }

// ExpectedToWork returns the active employees planned to work on day (shift, roster and
// override aware, public holidays excluded), optionally narrowed to empIDs.
func (s *Service) ExpectedToWork(ctx context.Context, tenantID uuid.UUID, day time.Time, empIDs []uuid.UUID) ([]uuid.UUID, error) {
	exp, err := s.ExpectedOn(ctx, tenantID, day, empIDs)
	if err != nil {
		return nil, err
	}
	return slices.Collect(maps.Keys(exp.Due)), nil
}

// Expectation is who should be at work on a day.
type Expectation struct {
	// Due holds, for each person expected, the instant after which a missing clock-in counts as absent
	// rather than "not in yet": the shift start plus grace in the company zone. A zero time means the
	// shift has no start time (count as due at once).
	Due map[uuid.UUID]time.Time
	// OnHoliday have a shift on a public holiday. They are not missed, but coming in is no surprise.
	OnHoliday []uuid.UUID
	// Holiday names a public holiday that applies to everybody.
	Holiday string
}

// ExpectedOn is ExpectedToWork with the time each person is due, and the public holiday.
func (s *Service) ExpectedOn(ctx context.Context, tenantID uuid.UUID, day time.Time, empIDs []uuid.UUID) (*Expectation, error) {
	st, err := s.GetSettings(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	kept, err := s.hoursKept(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	q := currentStaff(s.orm.Employee.Query(), tenantID, nil).Where(kept)
	if len(empIDs) > 0 {
		q = q.Where(employee.IDIn(empIDs...))
	}
	ids, err := q.IDs(ctx)
	if err != nil {
		return nil, err
	}
	d := dateOnly(day)
	plan, err := s.expectedToWork(ctx, tenantID, ids, d, st)
	if err != nil {
		return nil, err
	}
	loc := s.TenantZone(ctx, tenantID)
	out := &Expectation{Due: make(map[uuid.UUID]time.Time, len(plan.expected)), OnHoliday: plan.onHoliday, Holiday: plan.holiday}
	for _, id := range plan.expected {
		var due time.Time
		if ds := plan.shifts[empDay{id, d}]; ds.Start != "" {
			if at, ok := clockOn(d, ds.Start, loc); ok {
				due = at.Add(time.Duration(ds.Grace) * time.Minute)
			}
		}
		out.Due[id] = due
	}
	return out, nil
}

// TenantZone is the tenant's company zone (Africa/Nairobi when unset).
func (s *Service) TenantZone(ctx context.Context, tenantID uuid.UUID) *time.Location {
	zone, _ := CompanyZone(ctx, s.orm, tenantID)
	return zone
}
