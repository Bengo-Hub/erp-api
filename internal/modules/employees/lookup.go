package employees

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
)

const (
	// maxLookup caps one lookup page; a picker shows the first matches and narrows as the user types.
	maxLookup = 50
	// maxLookupIDs is the most employees one lookup by id names, a full list page of another service.
	maxLookupIDs = 100
)

// LookupRow is the little a picker in another service needs: who the employee is, never their pay,
// ID or bank details. Callers keep the id; the record stays in erp.
type LookupRow struct {
	ID             uuid.UUID `json:"id"`
	EmployeeNumber string    `json:"employee_number,omitempty"`
	Name           string    `json:"name"`
	Email          string    `json:"email,omitempty"`
	// Left is set on a lookup by id for somebody who is no longer on staff.
	Left bool `json:"left,omitempty"`
}

// Lookup returns active employees (not deleted, not terminated) whose name, staff number or email
// contains q, by name, at most 50. An empty q lists the first employees by name.
func (s *Service) Lookup(ctx context.Context, tenantID uuid.UUID, q string, limit int) ([]LookupRow, error) {
	if limit <= 0 || limit > maxLookup {
		limit = maxLookup
	}
	query := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false), employee.Terminated(false))
	if q = strings.TrimSpace(q); q != "" {
		query = query.Where(employee.Or(
			employee.FirstNameContainsFold(q), employee.LastNameContainsFold(q),
			employee.EmployeeNumberContainsFold(q), employee.EmailContainsFold(q),
		))
	}
	return lookupRows(ctx, query.Limit(limit))
}

// LookupByID names the employees behind ids another service keeps, people who left included, so a
// record in their name stays readable. Unknown ids are left out.
func (s *Service) LookupByID(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) ([]LookupRow, error) {
	if len(ids) == 0 {
		return []LookupRow{}, nil
	}
	if len(ids) > maxLookupIDs {
		ids = ids[:maxLookupIDs]
	}
	return lookupRows(ctx, s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(ids...)))
}

func lookupRows(ctx context.Context, query *ent.EmployeeQuery) ([]LookupRow, error) {
	rows, err := query.Order(ent.Asc(employee.FieldFirstName), ent.Asc(employee.FieldLastName)).
		Select(employee.FieldID, employee.FieldEmployeeNumber, employee.FieldFirstName, employee.FieldLastName,
			employee.FieldEmail, employee.FieldTerminated, employee.FieldDeleted).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: lookup: %w", err)
	}
	out := make([]LookupRow, 0, len(rows))
	for _, e := range rows {
		row := LookupRow{ID: e.ID, Name: strings.TrimSpace(e.FirstName + " " + e.LastName), Email: e.Email,
			Left: e.Terminated || e.Deleted}
		if e.EmployeeNumber != nil {
			row.EmployeeNumber = *e.EmployeeNumber
		}
		if row.Name == "" {
			row.Name = row.EmployeeNumber
		}
		out = append(out, row)
	}
	return out, nil
}
