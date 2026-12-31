package employees

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeprojectallocation"
	"github.com/Bengo-Hub/erp-api/internal/platform/tenantref"
)

// AllocationInput is the create/update payload for an employee↔project allocation. On update nil keeps a
// value; uuid.Nil, a fixed amount of zero (the share counts again) and a zero date take it off.
type AllocationInput struct {
	EmployeeID        uuid.UUID
	ProjectID         uuid.UUID
	ProjectName       string
	CostCenterID      *uuid.UUID
	AllocationPercent decimal.Decimal
	FixedAmount       *float64
	StartDate         *time.Time
	EndDate           *time.Time
}

// fill writes the parts of an allocation that can also be taken off again.
func (in AllocationInput) fill(m *ent.EmployeeProjectAllocationMutation) {
	change(in.CostCenterID, m.SetCostCenterID, m.ClearCostCenterID)
	change(in.FixedAmount, m.SetFixedAmount, m.ClearFixedAmount)
	change(in.StartDate, m.SetStartDate, m.ClearStartDate)
	change(in.EndDate, m.SetEndDate, m.ClearEndDate)
}

func change[T comparable](v *T, set func(T), clear func()) {
	var zero T
	switch {
	case v == nil:
	case *v == zero:
		clear()
	default:
		set(*v)
	}
}

// ListAllocations returns project allocations, optionally filtered by employee or project.
func (s *Service) ListAllocations(ctx context.Context, tenantID uuid.UUID, employeeID, projectID *uuid.UUID) ([]*ent.EmployeeProjectAllocation, error) {
	q := s.orm.EmployeeProjectAllocation.Query().Where(employeeprojectallocation.TenantID(tenantID))
	if employeeID != nil {
		q = q.Where(employeeprojectallocation.EmployeeID(*employeeID))
	}
	if projectID != nil {
		q = q.Where(employeeprojectallocation.ProjectID(*projectID))
	}
	return q.Order(ent.Desc(employeeprojectallocation.FieldCreatedAt)).All(ctx)
}

// CreateAllocation adds an employee↔project allocation.
func (s *Service) CreateAllocation(ctx context.Context, tenantID uuid.UUID, in AllocationInput) (*ent.EmployeeProjectAllocation, error) {
	if in.EmployeeID == uuid.Nil || in.ProjectID == uuid.Nil {
		return nil, fmt.Errorf("employee_id and project_id are required")
	}
	if err := tenantref.Employee(ctx, s.orm, tenantID, "employee", &in.EmployeeID); err != nil {
		return nil, err
	}
	c := s.orm.EmployeeProjectAllocation.Create().
		SetTenantID(tenantID).
		SetEmployeeID(in.EmployeeID).
		SetProjectID(in.ProjectID).
		SetAllocationPercent(in.AllocationPercent)
	in.fill(c.Mutation())
	if in.ProjectName != "" {
		c = c.SetProjectName(in.ProjectName)
	}
	return c.Save(ctx)
}

// UpdateAllocation edits an allocation.
func (s *Service) UpdateAllocation(ctx context.Context, tenantID, id uuid.UUID, in AllocationInput) (*ent.EmployeeProjectAllocation, error) {
	u := s.orm.EmployeeProjectAllocation.UpdateOneID(id).Where(employeeprojectallocation.TenantID(tenantID))
	if !in.AllocationPercent.IsZero() {
		u = u.SetAllocationPercent(in.AllocationPercent)
	}
	if in.ProjectName != "" {
		u = u.SetProjectName(in.ProjectName)
	}
	in.fill(u.Mutation())
	return u.Save(ctx)
}

// DeleteAllocation removes an allocation.
func (s *Service) DeleteAllocation(ctx context.Context, tenantID, id uuid.UUID) error {
	_, err := s.orm.EmployeeProjectAllocation.Delete().
		Where(employeeprojectallocation.ID(id), employeeprojectallocation.TenantID(tenantID)).Exec(ctx)
	return err
}
