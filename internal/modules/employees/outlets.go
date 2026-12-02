package employees

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent/authoutlet"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
)

// outletActive is the auth_outlets status of an outlet in use (archived and inactive are not).
const outletActive = "active"

// activeOutlets lists a company's active outlets (the auth-api outlet shadow), HQ first.
func (s *Service) activeOutlets(ctx context.Context, tenantID uuid.UUID) ([]uuid.UUID, []bool, error) {
	rows, err := s.orm.AuthOutlet.Query().
		Where(authoutlet.TenantID(tenantID), authoutlet.Status(outletActive)).
		Select(authoutlet.FieldID, authoutlet.FieldIsHq).All(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("employees: list outlets: %w", err)
	}
	ids, hq := make([]uuid.UUID, len(rows)), make([]bool, len(rows))
	for i, o := range rows {
		ids[i], hq[i] = o.ID, o.IsHq
	}
	return ids, hq, nil
}

// soleOutlet is the company's outlet when it has exactly one active outlet, else nil.
func (s *Service) soleOutlet(ctx context.Context, tenantID uuid.UUID) (*uuid.UUID, error) {
	ids, _, err := s.activeOutlets(ctx, tenantID)
	if err != nil || len(ids) != 1 {
		return nil, err
	}
	return &ids[0], nil
}

// DefaultOutlet is the outlet a new employee is linked to when nobody chose one: the company's
// only active outlet, else its one active HQ outlet. With several outlets and no single HQ it is
// nil and the outlet is an explicit choice.
func (s *Service) DefaultOutlet(ctx context.Context, tenantID uuid.UUID) (*uuid.UUID, error) {
	ids, hq, err := s.activeOutlets(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if len(ids) == 1 {
		return &ids[0], nil
	}
	var found *uuid.UUID
	for i := range ids {
		if hq[i] {
			if found != nil {
				return nil, nil // more than one HQ: no default
			}
			id := ids[i]
			found = &id
		}
	}
	return found, nil
}

// SoleOutletBackfill links the company's employees that have no outlet to its only active
// outlet. A company with no outlet or several outlets is left alone (existing links never
// change). With apply=false nothing is written and the count is what would be linked. Running it
// again links nothing new, so it is safe to repeat.
func (s *Service) SoleOutletBackfill(ctx context.Context, tenantID uuid.UUID, apply bool) (outlet *uuid.UUID, linked int, err error) {
	outlet, err = s.soleOutlet(ctx, tenantID)
	if err != nil || outlet == nil {
		return nil, 0, err
	}
	if !apply {
		n, err := s.orm.Employee.Query().Where(unlinkedEmployees(tenantID)...).Count(ctx)
		if err != nil {
			return outlet, 0, fmt.Errorf("employees: count unlinked: %w", err)
		}
		return outlet, n, nil
	}
	n, err := s.orm.Employee.Update().
		Where(unlinkedEmployees(tenantID)...).
		SetOutletID(*outlet).Save(ctx)
	if err != nil {
		return outlet, 0, fmt.Errorf("employees: link outlet: %w", err)
	}
	return outlet, n, nil
}

// unlinkedEmployees matches a company's current (not deleted) employees with no outlet.
func unlinkedEmployees(tenantID uuid.UUID) []predicate.Employee {
	return []predicate.Employee{employee.TenantID(tenantID), employee.OutletIDIsNil(), employee.Deleted(false)}
}
