package attendance

import (
	"context"
	"fmt"
	"sort"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

// hoursKept is the condition for the people whose hours the company keeps. They are on stations,
// rosters and the month sheet and can be marked absent. Directors and shareholders are left out
// unless the company applies the attendance rules to them or they also work here as staff; anyone
// HR set to "none" is always left out.
func (s *Service) hoursKept(ctx context.Context, tenantID uuid.UUID) (predicate.Employee, error) {
	officers, err := employees.OfficerPaySpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
	if err != nil {
		return nil, fmt.Errorf("attendance: rules for directors: %w", err)
	}
	staff := employees.UnderStaffRules(officers.Value.FollowAttendance)
	return func(sel *entsql.Selector) {
		staff(sel)
		sel.Where(entsql.ExprP(fmt.Sprintf("COALESCE(%s->>'attendance_mode', '') <> '%s'", sel.C(employee.FieldMetadata), AttendanceModeNone)))
	}, nil
}

// StaffMember is one person whose hours are kept, for lists to pick from.
type StaffMember struct {
	ID       uuid.UUID  `json:"id"`
	Name     string     `json:"name"`
	Number   string     `json:"employee_number,omitempty"`
	OutletID *uuid.UUID `json:"outlet_id,omitempty"`
}

// Staff lists the current people whose hours are kept, by name. With an outlet it lists that
// outlet's people and those without one, as the outlet's station does.
func (s *Service) Staff(ctx context.Context, tenantID uuid.UUID, outletID *uuid.UUID) ([]StaffMember, error) {
	kept, err := s.hoursKept(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := currentStaff(s.orm.Employee.Query(), tenantID, outletID).Where(kept).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: staff: %w", err)
	}
	out := make([]StaffMember, 0, len(rows))
	for _, e := range rows {
		m := StaffMember{ID: e.ID, Name: personName(e), OutletID: e.OutletID}
		if m.Name == "" {
			continue
		}
		if e.EmployeeNumber != nil {
			m.Number = *e.EmployeeNumber
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// currentStaff limits a query to people who work for the company today, at the outlet when given.
func currentStaff(q *ent.EmployeeQuery, tenantID uuid.UUID, outletID *uuid.UUID) *ent.EmployeeQuery {
	q = q.Where(employee.TenantID(tenantID), employee.Deleted(false), employee.Terminated(false))
	if outletID != nil {
		q = q.Where(employee.Or(employee.OutletIDIsNil(), employee.OutletID(*outletID)))
	}
	return q
}
