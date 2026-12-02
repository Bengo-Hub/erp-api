package employees

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
)

// NonStaffEmployee is a current employee record whose SSO member is not staff under the
// company's policy (all roles non-staff, a customer kind or a system account).
type NonStaffEmployee struct {
	EmployeeID     uuid.UUID `json:"employee_id"`
	EmployeeNumber string    `json:"employee_number"`
	Name           string    `json:"name"`
	Email          string    `json:"email"`
	AuthUserID     uuid.UUID `json:"auth_user_id"`
	Roles          []string  `json:"roles"`
	Kind           string    `json:"kind"`
	// History counts the records that tie the person to HR: payslips, contracts, attendance
	// records and attendance punches. Only rows with none are candidates for removal.
	Payslips   int  `json:"payslips"`
	Contracts  int  `json:"contracts"`
	Attendance int  `json:"attendance"`
	Punches    int  `json:"punches"`
	Candidate  bool `json:"candidate"`
}

// NonStaffReview lists, for one company, the current employee records whose SSO member (from
// auth-api's member list, passed in) is not staff, with their payroll, contract and attendance
// history. It reads only; nothing is changed or deleted. A record whose person is not in members
// is left out (nothing is known about their roles).
func (s *Service) NonStaffReview(ctx context.Context, tenantID uuid.UUID, members []AuthMember) ([]NonStaffEmployee, error) {
	byAuth := make(map[string]AuthMember, len(members))
	for _, m := range members {
		byAuth[strings.ToLower(m.AuthUserID.String())] = m
	}
	emps, err := s.orm.Employee.Query().
		Where(employee.TenantID(tenantID), employee.Deleted(false), employee.UserIDNotNil()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: list for review: %w", err)
	}
	policy := s.StaffRolesFor(ctx, tenantID)
	var out []NonStaffEmployee
	for _, e := range emps {
		cu, err := s.orm.CustomUser.Query().Where(customuser.ID(*e.UserID)).Only(ctx)
		if err != nil {
			continue // no login shadow: not an SSO-projected record
		}
		m, ok := byAuth[strings.ToLower(strings.TrimSpace(cu.ExternalID))]
		if !ok {
			continue
		}
		kind := policy.Classify(m)
		if kind != MemberNonStaff && kind != MemberSystem {
			continue
		}
		row := NonStaffEmployee{
			EmployeeID: e.ID, Name: strings.TrimSpace(e.FirstName + " " + e.LastName), Email: e.Email,
			AuthUserID: m.AuthUserID, Roles: m.Roles, Kind: kind.String(),
		}
		if e.EmployeeNumber != nil {
			row.EmployeeNumber = *e.EmployeeNumber
		}
		if row.Payslips, err = s.orm.Payslip.Query().Where(payslip.EmployeeID(e.ID)).Count(ctx); err != nil {
			return nil, fmt.Errorf("employees: count payslips: %w", err)
		}
		if row.Contracts, err = s.orm.Contract.Query().Where(contract.EmployeeID(e.ID)).Count(ctx); err != nil {
			return nil, fmt.Errorf("employees: count contracts: %w", err)
		}
		if row.Attendance, err = s.orm.AttendanceRecord.Query().Where(attendancerecord.EmployeeID(e.ID)).Count(ctx); err != nil {
			return nil, fmt.Errorf("employees: count attendance: %w", err)
		}
		if row.Punches, err = s.orm.AttendancePunch.Query().Where(attendancepunch.EmployeeID(e.ID)).Count(ctx); err != nil {
			return nil, fmt.Errorf("employees: count punches: %w", err)
		}
		row.Candidate = row.Payslips == 0 && row.Contracts == 0 && row.Attendance == 0 && row.Punches == 0
		out = append(out, row)
	}
	return out, nil
}
