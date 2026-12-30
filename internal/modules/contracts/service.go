// Package contracts implements tenant-isolated employment-contract CRUD
// (/hrm/contracts). Duration is recomputed from start/end on write.
package contracts

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// Service holds contract CRUD. Every query is tenant-filtered.
type Service struct {
	orm *ent.Client
}

func NewService(orm *ent.Client) *Service { return &Service{orm: orm} }

// Filter narrows a contract list. EndFrom and EndTo pick contracts that end in the range.
type Filter struct {
	People         people.Filter
	Status         string
	ContractType   string
	EndFrom, EndTo *time.Time
}

// List returns one page of tenant-scoped contracts, newest first, with the total.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, f Filter, limit, offset int) ([]*ent.Contract, int, error) {
	q := s.orm.Contract.Query().Where(contract.TenantID(tenantID), f.People.On(tenantID, contract.FieldEmployeeID))
	if f.Status != "" {
		q = q.Where(contract.StatusEqualFold(f.Status))
	}
	if f.ContractType != "" {
		q = q.Where(contract.ContractTypeEqualFold(f.ContractType))
	}
	if f.EndFrom != nil {
		q = q.Where(contract.EndDateGTE(*f.EndFrom))
	}
	if f.EndTo != nil {
		q = q.Where(contract.EndDateLT(f.EndTo.AddDate(0, 0, 1)))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("contracts: count: %w", err)
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := q.Order(ent.Desc(contract.FieldCreatedAt)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("contracts: list: %w", err)
	}
	return rows, total, nil
}

func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID) (*ent.Contract, error) {
	return s.orm.Contract.Query().
		Where(contract.ID(id), contract.TenantID(tenantID)).
		Only(ctx)
}

// Input is the create/update payload for a contract.
type Input struct {
	EmployeeID   uuid.UUID
	ContractType string
	StartDate    *time.Time
	EndDate      *time.Time
	Salary       decimal.Decimal
	Status       string
	// Notes are HR's notes on the contract, kept in its metadata; nil keeps them, "" clears them.
	Notes *string
}

// NotesKey is the contract metadata key holding HR's notes.
const NotesKey = "notes"

// Notes reads a contract's notes ("" when none).
func Notes(c *ent.Contract) string {
	n, _ := c.Metadata[NotesKey].(string)
	return n
}

// withNotes returns a copy of meta with the notes set or cleared; nil when nothing is left.
func withNotes(meta map[string]any, notes string) map[string]any {
	out := map[string]any{}
	for k, v := range meta {
		out[k] = v
	}
	if notes == "" {
		delete(out, NotesKey)
	} else {
		out[NotesKey] = notes
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// durationMonths recomputes whole months between start and end (rounded down).
func durationMonths(start, end *time.Time) int {
	if start == nil || end == nil || end.Before(*start) {
		return 0
	}
	months := (end.Year()-start.Year())*12 + int(end.Month()) - int(start.Month())
	if end.Day() < start.Day() {
		months--
	}
	if months < 0 {
		months = 0
	}
	return months
}

func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, in Input) (*ent.Contract, error) {
	// Validate the employee belongs to the tenant.
	if exists, err := s.orm.Employee.Query().
		Where(employee.ID(in.EmployeeID), employee.TenantID(tenantID)).Exist(ctx); err != nil {
		return nil, fmt.Errorf("contracts: employee check: %w", err)
	} else if !exists {
		return nil, fmt.Errorf("contracts: employee not found for tenant")
	}
	b := s.orm.Contract.Create().
		SetTenantID(tenantID).
		SetEmployeeID(in.EmployeeID).
		SetSalary(in.Salary).
		SetDurationMonths(durationMonths(in.StartDate, in.EndDate))
	if in.ContractType != "" {
		b = b.SetContractType(in.ContractType)
	}
	if in.Status != "" {
		b = b.SetStatus(in.Status)
	}
	if in.StartDate != nil {
		b = b.SetStartDate(*in.StartDate)
	}
	if in.EndDate != nil {
		b = b.SetEndDate(*in.EndDate)
	}
	if in.Notes != nil {
		if meta := withNotes(nil, *in.Notes); meta != nil {
			b = b.SetMetadata(meta)
		}
	}
	row, err := b.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("contracts: create: %w", err)
	}
	return row, nil
}

func (s *Service) Update(ctx context.Context, tenantID, id uuid.UUID, in Input) (*ent.Contract, error) {
	existing, err := s.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	start := existing.StartDate
	end := existing.EndDate
	u := existing.Update()
	if in.ContractType != "" {
		u = u.SetContractType(in.ContractType)
	}
	if in.Status != "" {
		u = u.SetStatus(in.Status)
	}
	if in.StartDate != nil {
		u = u.SetStartDate(*in.StartDate)
		start = in.StartDate
	}
	if in.EndDate != nil {
		u = u.SetEndDate(*in.EndDate)
		end = in.EndDate
	}
	if !in.Salary.IsZero() {
		u = u.SetSalary(in.Salary)
	}
	if in.Notes != nil {
		if meta := withNotes(existing.Metadata, *in.Notes); meta != nil {
			u = u.SetMetadata(meta)
		} else {
			u = u.ClearMetadata()
		}
	}
	u = u.SetDurationMonths(durationMonths(start, end))
	row, err := u.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("contracts: update: %w", err)
	}
	return row, nil
}

func (s *Service) Delete(ctx context.Context, tenantID, id uuid.UUID) error {
	n, err := s.orm.Contract.Delete().
		Where(contract.ID(id), contract.TenantID(tenantID)).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("contracts: delete: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("contracts: not found")
	}
	return nil
}

// EmployeeName resolves "First Last" + employee_number for the contract's employee
// (best-effort; empty on miss). Used to enrich list/detail responses for erp-ui.
func (s *Service) EmployeeName(ctx context.Context, tenantID, employeeID uuid.UUID) (name, number string) {
	emp, err := s.orm.Employee.Query().
		Where(employee.ID(employeeID), employee.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return "", ""
	}
	name = emp.FirstName
	if emp.LastName != "" {
		if name != "" {
			name += " "
		}
		name += emp.LastName
	}
	if emp.EmployeeNumber != nil {
		number = *emp.EmployeeNumber
	}
	return name, number
}
