package employees

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// LoginRecord is the staff record a login has, or may belong to.
type LoginRecord struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Number   string    `json:"employee_number,omitempty"`
	HasLogin bool      `json:"has_login"`
}

// Login is a staff login of the company with the record it belongs to.
type Login struct {
	UserID   uuid.UUID    `json:"user_id"`
	Name     string       `json:"name"`
	Email    string       `json:"email"`
	Roles    []string     `json:"roles"`
	Employee *LoginRecord `json:"employee,omitempty"`
	// Removed says HR took the record of this login off the staff list, so none is made by itself.
	Removed bool `json:"removed"`
	// Suggested is the one person on the staff list with the same e-mail address or name.
	Suggested *LoginRecord `json:"suggested,omitempty"`
}

// staffList is everybody of a company, to find who a login belongs to.
type staffList struct {
	byLogin map[uuid.UUID]*ent.Employee // the current record before a removed one
	current []*ent.Employee
}

func (s *Service) staffList(ctx context.Context, tenantID uuid.UUID) (staffList, error) {
	rows, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID)).Order(ent.Asc(employee.FieldCreatedAt, employee.FieldID)).All(ctx)
	if err != nil {
		return staffList{}, fmt.Errorf("employees: staff list: %w", err)
	}
	l := staffList{byLogin: make(map[uuid.UUID]*ent.Employee, len(rows))}
	for _, e := range rows {
		if !e.Deleted {
			l.current = append(l.current, e)
		}
		if e.UserID == nil {
			continue
		}
		if had := l.byLogin[*e.UserID]; had == nil || had.Deleted || !e.Deleted {
			l.byLogin[*e.UserID] = e
		}
	}
	return l, nil
}

// nameKey compares names whatever their order: "Otieno, Asha" is "asha otieno". One word alone is no name
// to go by.
func nameKey(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == ' ' || r == ',' || r == '.' })
	if len(words) < 2 {
		return ""
	}
	slices.Sort(words)
	return strings.Join(words, " ")
}

// of finds who on the staff list a login without a record may be: the people with its e-mail address and no
// login yet, and the people with its name.
func (l staffList) of(email, name string) (sameEmail, sameName []*ent.Employee) {
	email, key := strings.TrimSpace(email), nameKey(name)
	for _, e := range l.current {
		if email != "" && e.UserID == nil && strings.EqualFold(strings.TrimSpace(e.Email), email) {
			sameEmail = append(sameEmail, e)
		}
		if key != "" && (nameKey(e.FirstName+" "+e.LastName) == key || nameKey(people.FullName(e)) == key) {
			sameName = append(sameName, e)
		}
	}
	return sameEmail, sameName
}

func loginRecord(e *ent.Employee) *LoginRecord {
	return &LoginRecord{ID: e.ID, Name: people.FullName(e), Number: numberOf(e), HasLogin: e.UserID != nil}
}

// Logins lists the staff logins among the members of a company, each with its record or with the person it
// probably belongs to.
func (s *Service) Logins(ctx context.Context, tenantID uuid.UUID, members []AuthMember) ([]Login, error) {
	staff, err := s.staffList(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	external := make([]string, len(members))
	for i, m := range members {
		external[i] = m.AuthUserID.String()
	}
	shadows, err := s.orm.CustomUser.Query().Where(customuser.ExternalIDIn(external...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: logins: %w", err)
	}
	shadowOf := make(map[string]uuid.UUID, len(shadows))
	for _, u := range shadows {
		shadowOf[u.ExternalID] = u.ID
	}
	policy, out := s.StaffRolesFor(ctx, tenantID), []Login{}
	for _, m := range members {
		if policy.Classify(m) != MemberStaff {
			continue
		}
		row := Login{UserID: m.AuthUserID, Name: m.FullName, Email: m.Email, Roles: m.Roles}
		e := staff.byLogin[shadowOf[m.AuthUserID.String()]]
		switch {
		case e != nil && !e.Deleted:
			row.Employee = loginRecord(e)
		default:
			row.Removed = e != nil
			sameEmail, sameName := staff.of(m.Email, m.FullName)
			if len(sameEmail) == 1 {
				row.Suggested = loginRecord(sameEmail[0])
			} else if len(sameName) == 1 {
				row.Suggested = loginRecord(sameName[0])
			}
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b Login) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

// LinkLogin makes a staff login the one of a person on the staff list. Self service then shows them their
// own record, and the till and the other services get their staff number. A login has one current record; a
// removed one lets go of it.
func (s *Service) LinkLogin(ctx context.Context, tenantID, employeeID uuid.UUID, m AuthMember) (*ent.Employee, error) {
	if s.StaffRolesFor(ctx, tenantID).Classify(m) != MemberStaff {
		return nil, refuse.Because("%s is not a staff login.", m.FullName)
	}
	e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(employeeID), employee.Deleted(false)).Only(ctx)
	if err != nil {
		return nil, err
	}
	login, _, err := s.ensureCustomUser(ctx, tenantID, m.AuthUserID, m.Email, m.FullName)
	if err != nil {
		return nil, err
	}
	if e.UserID != nil && *e.UserID != login.ID {
		return nil, refuse.Because("%s already has another login. Take that one off first.", people.FullName(e))
	}
	holder, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.UserID(login.ID), employee.Deleted(false), employee.IDNEQ(employeeID)).First(ctx)
	if err == nil {
		return nil, refuse.Because("%s already uses this login. Take it off that person first.", people.FullName(holder))
	}
	if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("employees: who has the login: %w", err)
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: link login: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := releaseRemoved(ctx, tx.Client(), tenantID, login.ID); err != nil {
		return nil, err
	}
	u := tx.Employee.UpdateOneID(employeeID).SetUserID(login.ID)
	if strings.TrimSpace(e.Email) == "" && m.Email != "" {
		u.SetEmail(m.Email)
	}
	row, err := u.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: link login: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("employees: link login: %w", err)
	}
	return row.Unwrap(), nil
}

// UnlinkLogin takes the login off a person. The login itself stays as it is.
func (s *Service) UnlinkLogin(ctx context.Context, tenantID, employeeID uuid.UUID) (*ent.Employee, error) {
	e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(employeeID), employee.Deleted(false)).Only(ctx)
	if err != nil {
		return nil, err
	}
	return e.Update().ClearUserID().Save(ctx)
}

// releaseRemoved takes a login off the records HR removed from the staff list. Until then the link keeps
// that person from being added again.
func releaseRemoved(ctx context.Context, orm *ent.Client, tenantID, loginID uuid.UUID) error {
	if err := orm.Employee.Update().Where(employee.TenantID(tenantID), employee.UserID(loginID), employee.Deleted(true)).ClearUserID().Exec(ctx); err != nil {
		return fmt.Errorf("employees: take the login off removed records: %w", err)
	}
	return nil
}
