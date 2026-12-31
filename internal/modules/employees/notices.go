package employees

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/contactdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// noEmail ends the placeholder address of a login that has none.
const noEmail = "@unknown.local"

// Contact is where a notice for an employee id or a login id goes. The e-mail address is the login's,
// else the one on the employee's file, else the private one. The phone number is the one HR keeps,
// else the login's.
func (s *Service) Contact(ctx context.Context, tenantID uuid.UUID, person string) events.Contact {
	id, err := uuid.Parse(person)
	if err != nil {
		return events.Contact{}
	}
	var login *ent.CustomUser
	e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(id)).Only(ctx)
	if err != nil {
		if login = s.activeLogin(ctx, id); login == nil {
			return events.Contact{}
		}
		e = s.staffOf(ctx, tenantID, login)
	} else if e.UserID != nil {
		login = s.activeLogin(ctx, *e.UserID)
	}

	var c events.Contact
	if login != nil {
		c = events.Contact{Name: strings.TrimSpace(login.FirstName), Email: realEmail(login.Email), Phone: strings.TrimSpace(login.Phone)}
	}
	if e == nil {
		return c
	}
	c.Name = cmp.Or(strings.TrimSpace(e.FirstName), c.Name)
	c.Email = cmp.Or(c.Email, realEmail(e.Email))
	file, err := s.orm.ContactDetails.Query().Where(contactdetails.TenantID(tenantID), contactdetails.EmployeeID(e.ID)).First(ctx)
	if err != nil {
		return c
	}
	c.Email = cmp.Or(c.Email, realEmail(textOf(file.PersonalEmail)))
	c.Phone = cmp.Or(textOf(file.Phone), textOf(file.AlternatePhone), c.Phone)
	return c
}

// Addresses is where the letters of several employees go: the address on the employee's file, else the
// private one, else the login's. Somebody without any is left out.
func (s *Service) Addresses(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	staff, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: addresses: %w", err)
	}
	files, err := s.orm.ContactDetails.Query().Where(contactdetails.TenantID(tenantID), contactdetails.EmployeeIDIn(ids...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: private addresses: %w", err)
	}
	private := map[uuid.UUID]string{}
	for _, f := range files {
		private[f.EmployeeID] = cmp.Or(private[f.EmployeeID], realEmail(textOf(f.PersonalEmail)))
	}
	logins := map[uuid.UUID]uuid.UUID{} // login, employee
	for _, e := range staff {
		if mail := cmp.Or(realEmail(e.Email), private[e.ID]); mail != "" {
			out[e.ID] = mail
		} else if e.UserID != nil {
			logins[*e.UserID] = e.ID
		}
	}
	if len(logins) == 0 {
		return out, nil
	}
	var own []uuid.UUID
	var sso []string
	for id := range logins {
		own, sso = append(own, id), append(sso, id.String())
	}
	users, err := s.orm.CustomUser.Query().Where(customuser.Or(customuser.IDIn(own...), customuser.ExternalIDIn(sso...)), customuser.IsActive(true)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: login addresses: %w", err)
	}
	for _, u := range users {
		emp, ok := logins[u.ID]
		if id, err := uuid.Parse(u.ExternalID); !ok && err == nil {
			emp, ok = logins[id]
		}
		if mail := realEmail(u.Email); ok && mail != "" {
			out[emp] = mail
		}
	}
	return out, nil
}

func (s *Service) activeLogin(ctx context.Context, id uuid.UUID) *ent.CustomUser {
	u, err := s.orm.CustomUser.Query().
		Where(customuser.Or(customuser.ID(id), customuser.ExternalID(id.String())), customuser.IsActive(true)).First(ctx)
	if err != nil {
		return nil
	}
	return u
}

// staffOf is the employee a login belongs to, nil when it is nobody on the staff.
func (s *Service) staffOf(ctx context.Context, tenantID uuid.UUID, login *ent.CustomUser) *ent.Employee {
	ids := []uuid.UUID{login.ID}
	if id, err := uuid.Parse(login.ExternalID); err == nil {
		ids = append(ids, id)
	}
	e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false), employee.UserIDIn(ids...)).First(ctx)
	if err != nil {
		return nil
	}
	return e
}

func realEmail(mail string) string {
	mail = strings.TrimSpace(mail)
	if !strings.Contains(mail, "@") || strings.HasSuffix(mail, noEmail) {
		return ""
	}
	return mail
}

func textOf(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}
