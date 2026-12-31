package employees

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// Person is who an employee is, for the lists of other HR modules (exits, grievances, succession).
type Person struct {
	ID             uuid.UUID  `json:"id"`
	Name           string     `json:"name"`
	EmployeeNumber string     `json:"employee_number,omitempty"`
	JobTitle       string     `json:"job_title,omitempty"`
	Department     string     `json:"department,omitempty"`
	Outlet         string     `json:"outlet,omitempty"`
	JobTitleID     *uuid.UUID `json:"-"`
	DepartmentID   *uuid.UUID `json:"-"`
	OutletID       *uuid.UUID `json:"-"`
	ManagerID      *uuid.UUID `json:"-"`
	UserID         *uuid.UUID `json:"-"` // auth-api user, for notifications
	DateJoined     *time.Time `json:"-"`
	Terminated     bool       `json:"-"`
}

// People loads the people behind a page of rows in one pass, by id. Ids of another company are
// left out.
func (s *Service) People(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]Person, error) {
	out := map[uuid.UUID]Person{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(ids...)).
		Select(employee.FieldID, employee.FieldFirstName, employee.FieldLastName, employee.FieldMetadata, employee.FieldEmployeeNumber,
			employee.FieldOutletID, employee.FieldUserID, employee.FieldTerminated).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: people: %w", err)
	}
	found := make([]uuid.UUID, 0, len(rows))
	outlets, depts, titles := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, e := range rows {
		p := Person{ID: e.ID, Name: people.FullName(e), OutletID: e.OutletID,
			UserID: e.UserID, Terminated: e.Terminated}
		if e.EmployeeNumber != nil {
			p.EmployeeNumber = *e.EmployeeNumber
		}
		if p.Name == "" {
			p.Name = p.EmployeeNumber
		}
		if e.OutletID != nil {
			outlets[*e.OutletID] = true
		}
		out[e.ID] = p
		found = append(found, e.ID)
	}
	if len(found) == 0 {
		return out, nil
	}
	hrs, err := s.orm.HRDetails.Query().Where(hrdetails.TenantID(tenantID), hrdetails.EmployeeIDIn(found...)).
		Order(ent.Asc(hrdetails.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: people: %w", err)
	}
	for _, h := range hrs {
		p := out[h.EmployeeID]
		p.JobTitleID, p.DepartmentID, p.ManagerID, p.DateJoined = h.JobTitleID, h.DepartmentID, h.ReportsToID, h.DateJoined
		if h.DepartmentID != nil {
			depts[*h.DepartmentID] = true
		}
		if h.JobTitleID != nil {
			titles[*h.JobTitleID] = true
		}
		out[h.EmployeeID] = p
	}
	outletName := s.outletNamesByID(ctx, tenantID, keys(outlets))
	deptName := s.namesByID(ctx, tenantID, "department", keys(depts))
	titleName := s.namesByID(ctx, tenantID, "jobtitle", keys(titles))
	for id, p := range out {
		if p.OutletID != nil {
			p.Outlet = outletName[*p.OutletID]
		}
		if p.DepartmentID != nil {
			p.Department = deptName[*p.DepartmentID]
		}
		if p.JobTitleID != nil {
			p.JobTitle = titleName[*p.JobTitleID]
		}
		out[id] = p
	}
	return out, nil
}

// NamesByUser resolves staff names for auth user ids, for a history that records who did a step.
func (s *Service) NamesByUser(ctx context.Context, tenantID uuid.UUID, users ...uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(users) == 0 {
		return out, nil
	}
	rows, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.UserIDIn(users...)).
		Select(employee.FieldUserID, employee.FieldFirstName, employee.FieldLastName).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: names: %w", err)
	}
	for _, e := range rows {
		out[*e.UserID] = strings.TrimSpace(e.FirstName + " " + e.LastName)
	}
	return out, nil
}

// JobTitles resolves job title names for the ids given.
func (s *Service) JobTitles(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) map[uuid.UUID]string {
	return s.namesByID(ctx, tenantID, "jobtitle", ids)
}

// Departments resolves department names for the ids given.
func (s *Service) Departments(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) map[uuid.UUID]string {
	return s.namesByID(ctx, tenantID, "department", ids)
}

// Outlets resolves branch names for the ids given.
func (s *Service) Outlets(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) map[uuid.UUID]string {
	return s.outletNamesByID(ctx, tenantID, ids)
}
