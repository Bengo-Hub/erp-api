package orgsettings

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/department"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// Departments without a tenant are the platform's: every company can put people in them. What a
// company sets on one, its own cost centre and description, is kept in an override record, so no
// company changes the department of another. A cost centre on the shared row itself is never used:
// it can only be the cost centre of whichever company wrote it there.

// DepartmentOverridesKey is the AppSetting key holding a company's changes to shared departments.
const DepartmentOverridesKey = "departments.overrides"

var (
	// ErrDepartmentNotFound is returned for a department the company cannot use.
	ErrDepartmentNotFound = errors.New("department not found")
	// ErrSharedDepartment refuses renaming or deleting a shared department.
	ErrSharedDepartment = errors.New("every organisation uses this department, so its name and code stay as they are and it cannot be deleted; add your own department instead")
)

// DepartmentOverride is a company's change to a shared department.
type DepartmentOverride struct {
	CostCenterID *uuid.UUID `json:"cost_center_id,omitempty"`
	Description  string     `json:"description,omitempty"`
}

func (o DepartmentOverride) apply(d *ent.Department) *ent.Department {
	c := *d
	c.CostCenterID = o.CostCenterID
	if o.Description != "" {
		c.Metadata = mergeExtra(d.Metadata, map[string]string{ExtraDescription: o.Description}, departmentExtras)
	}
	return &c
}

// Departments lists the departments a company can use, its own and the shared ones as the company
// set them up, by title. With ids it lists only those.
func Departments(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, ids ...uuid.UUID) ([]*ent.Department, error) {
	q := orm.Department.Query().Where(department.Or(department.TenantID(tenantID), department.TenantIDIsNil()))
	if len(ids) > 0 {
		q = q.Where(department.IDIn(ids...))
	}
	rows, err := q.Order(ent.Asc(department.FieldTitle)).All(ctx)
	if err != nil {
		return nil, err
	}
	changes, err := inherited.Load[DepartmentOverride](ctx, orm, tenantID, DepartmentOverridesKey)
	if err != nil {
		return nil, fmt.Errorf("orgsettings: %w", err)
	}
	for i, d := range rows {
		if d.TenantID == nil {
			rows[i] = changes[d.ID.String()].apply(d)
		}
	}
	return rows, nil
}

// customiseDepartment keeps a company's cost centre and description for a shared department.
func (s *Service) customiseDepartment(ctx context.Context, tenantID uuid.UUID, d *ent.Department, in NamedInput) (*ent.Department, error) {
	if (in.Title != "" && inherited.NameKey(in.Title) != inherited.NameKey(d.Title)) ||
		(in.Code != "" && !strings.EqualFold(in.Code, d.Code)) {
		return nil, ErrSharedDepartment
	}
	changes, err := inherited.Load[DepartmentOverride](ctx, s.orm, tenantID, DepartmentOverridesKey)
	if err != nil {
		return nil, fmt.Errorf("orgsettings: %w", err)
	}
	o := changes[d.ID.String()]
	if in.CostCenterSet {
		o.CostCenterID = in.CostCenterID
	}
	if text, sent := in.Extra[ExtraDescription]; sent {
		o.Description = text
	}
	if o == (DepartmentOverride{}) {
		delete(changes, d.ID.String())
	} else {
		changes[d.ID.String()] = o
	}
	if err := inherited.Save(ctx, s.orm, tenantID, DepartmentOverridesKey, changes); err != nil {
		return nil, fmt.Errorf("orgsettings: %w", err)
	}
	return s.GetDepartment(ctx, tenantID, d.ID)
}
