// Package people narrows a list to some of the staff. Every list whose rows belong to employees
// (attendance, leave, payslips, contracts and so on) takes the same Filter, so a search box or a
// department filter means the same thing on every page.
package people

import (
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
)

// Status values of a Filter.
const (
	StatusActive = "active"
	StatusLeft   = "terminated"
)

// A search is cut to these bounds, so that it cannot grow the query without limit.
const (
	maxSearchLength = 100
	maxSearchWords  = 6
)

// Filter picks employees. The zero value picks everybody.
type Filter struct {
	EmployeeID     *uuid.UUID
	Search         string // every word is part of the first name, last name, staff number or email
	OutletID       *uuid.UUID
	DepartmentID   *uuid.UUID
	JobTitleID     *uuid.UUID
	EmploymentType string
	Status         string // StatusActive, StatusLeft, or blank for both
}

// Only is the filter for one employee, or for everybody when id is nil.
func Only(id *uuid.UUID) Filter { return Filter{EmployeeID: id} }

// Any reports whether the filter leaves somebody out.
func (f Filter) Any() bool { return f.EmployeeID != nil || f.describesPeople() }

// describesPeople reports whether the filter asks for more than one known employee.
func (f Filter) describesPeople() bool {
	return len(f.Words()) > 0 || f.OutletID != nil || f.ofJob() || f.Status == StatusActive || f.Status == StatusLeft
}

// ofJob reports whether the filter looks at the job details, which are kept in their own table.
func (f Filter) ofJob() bool {
	return f.DepartmentID != nil || f.JobTitleID != nil || f.EmploymentType != ""
}

// Words are the words of the search, for a list that also looks in its own text.
func (f Filter) Words() []string {
	search := f.Search
	if len(search) > maxSearchLength {
		search = search[:maxSearchLength]
	}
	words := strings.Fields(strings.ToValidUTF8(search, ""))
	if len(words) > maxSearchWords {
		words = words[:maxSearchWords]
	}
	return words
}

// On limits a query to rows whose column holds one of the picked employees. The result can be
// passed to Where of any Ent query; a filter that picks everybody adds no condition.
func (f Filter) On(tenantID uuid.UUID, column string) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		var conditions []*entsql.Predicate
		if f.EmployeeID != nil {
			conditions = append(conditions, entsql.EQ(s.C(column), *f.EmployeeID))
		}
		if f.describesPeople() {
			conditions = append(conditions, entsql.In(s.C(column), f.employees(tenantID)))
		}
		if len(conditions) > 0 {
			s.Where(entsql.And(conditions...))
		}
	}
}

// employees selects the ids of the picked employees of one company.
func (f Filter) employees(tenantID uuid.UUID) *entsql.Selector {
	t := entsql.Table(employee.Table)
	sub := entsql.Select(t.C(employee.FieldID)).From(t)
	employee.TenantID(tenantID)(sub)
	for _, w := range f.Words() {
		employee.Or(
			employee.FirstNameContainsFold(w),
			employee.LastNameContainsFold(w),
			employee.EmployeeNumberContainsFold(w),
			employee.EmailContainsFold(w),
		)(sub)
	}
	if f.OutletID != nil {
		employee.OutletID(*f.OutletID)(sub)
	}
	switch f.Status {
	case StatusActive:
		employee.Terminated(false)(sub)
	case StatusLeft:
		employee.Terminated(true)(sub)
	}
	if f.ofJob() {
		sub.Where(entsql.In(sub.C(employee.FieldID), f.jobs(tenantID)))
	}
	return sub
}

// jobs selects the employee ids whose job details match.
func (f Filter) jobs(tenantID uuid.UUID) *entsql.Selector {
	t := entsql.Table(hrdetails.Table)
	sub := entsql.Select(t.C(hrdetails.FieldEmployeeID)).From(t)
	hrdetails.TenantID(tenantID)(sub)
	if f.DepartmentID != nil {
		hrdetails.DepartmentID(*f.DepartmentID)(sub)
	}
	if f.JobTitleID != nil {
		hrdetails.JobTitleID(*f.JobTitleID)(sub)
	}
	if f.EmploymentType != "" {
		hrdetails.EmploymentTypeEqualFold(f.EmploymentType)(sub)
	}
	return sub
}
