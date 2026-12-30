package payrollsettings

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebenefit"
)

// Company-wide components. A company can apply an earning, a deduction or a benefit to everyone on its
// payroll (a staff welfare contribution) instead of giving it to each person. A person's own
// assignment of the same component replaces the company's rule in its months, and one that is
// switched off leaves the person out. Joiners get the component by themselves, because nothing is
// copied to the employees.

// Who gets a component.
const (
	AppliesToChosen   = "chosen"   // the people it is given to on their own page
	AppliesToEveryone = "everyone" // everyone on the payroll, except who is left out
)

// Everyone reports whether the component goes to everyone on the payroll.
func (rc ResolvedComponent) Everyone() bool {
	return rc.AppliesTo == AppliesToEveryone && Assignable(rc) && rc.hasTerms()
}

// InForce reports whether the component applies in a month. No date means no limit on that side.
func (rc ResolvedComponent) InForce(month time.Time) bool {
	first := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1)
	if rc.EffectiveFrom != nil && rc.EffectiveFrom.After(last) {
		return false
	}
	return rc.EffectiveTo == nil || !rc.EffectiveTo.Before(first)
}

// CompanyWide lists the components that go to everyone in a month. A company without one costs a
// single read of its choices.
func (s *Service) CompanyWide(ctx context.Context, tenantID uuid.UUID, month time.Time) ([]ResolvedComponent, error) {
	choices, err := s.componentChoices(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	some := false
	for _, ch := range choices {
		some = some || ch.AppliesTo == AppliesToEveryone
	}
	if !some {
		return nil, nil
	}
	all, err := s.ResolveComponents(ctx, tenantID, "")
	if err != nil {
		return nil, err
	}
	var out []ResolvedComponent
	for _, rc := range all {
		if rc.Everyone() && rc.InForce(month) {
			out = append(out, rc)
		}
	}
	return out, nil
}

// PeopleCount is how many people have a row of their own for a component.
type PeopleCount struct {
	Given   int // with the component, or with other values than the company's rule
	LeftOut int // switched off for them
}

// PeopleCounts counts, per component, the people with a row of their own that has not ended before
// the month.
func (s *Service) PeopleCounts(ctx context.Context, tenantID uuid.UUID, month time.Time) (map[uuid.UUID]PeopleCount, error) {
	first := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	var rows []struct {
		ComponentID uuid.UUID `json:"component_id"`
		IsActive    bool      `json:"is_active"`
		Count       int       `json:"count"`
	}
	err := s.orm.EmployeeBenefit.Query().
		Where(employeebenefit.TenantID(tenantID), employeebenefit.ComponentIDNotNil(),
			employeebenefit.Or(employeebenefit.EndDateIsNil(), employeebenefit.EndDateGTE(first))).
		GroupBy(employeebenefit.FieldComponentID, employeebenefit.FieldIsActive).
		Aggregate(ent.Count()).Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]PeopleCount, len(rows))
	for _, r := range rows {
		c := out[r.ComponentID]
		if r.IsActive {
			c.Given = r.Count
		} else {
			c.LeftOut = r.Count
		}
		out[r.ComponentID] = c
	}
	return out, nil
}

// CompanyRow is the assignment a company-wide component stands for: no id, and no amount of its own,
// so the component's value applies.
func CompanyRow(tenantID, employeeID uuid.UUID, rc ResolvedComponent) *ent.EmployeeBenefit {
	id := rc.Component.ID
	return &ent.EmployeeBenefit{TenantID: tenantID, EmployeeID: employeeID, ComponentID: &id,
		NonCash: rc.Component.NonCash, IsActive: true, EffectiveDate: monthStart(rc.EffectiveFrom), EndDate: rc.EffectiveTo}
}

// Replaces reports whether a person's own assignment takes the place of the company's rule for its
// component in a month, by giving other values or by leaving the person out.
func Replaces(b *ent.EmployeeBenefit, month time.Time) bool {
	first := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	return monthsOverlap(&first, &first, b.EffectiveDate, b.EndDate)
}
