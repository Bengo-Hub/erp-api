package employees

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent/contactdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
)

// noEmail ends the placeholder address of a login that has none.
const noEmail = "@unknown.local"

// NoticeEmail is where a notice for an employee id or a login id goes: the login's address, else the
// one on the employee's file, else the private one.
func (s *Service) NoticeEmail(ctx context.Context, tenantID uuid.UUID, person string) string {
	id, err := uuid.Parse(person)
	if err != nil {
		return ""
	}
	e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(id)).Only(ctx)
	if err != nil {
		return s.loginEmail(ctx, id)
	}
	if e.UserID != nil {
		if mail := s.loginEmail(ctx, *e.UserID); mail != "" {
			return mail
		}
	}
	if mail := realEmail(e.Email); mail != "" {
		return mail
	}
	c, err := s.orm.ContactDetails.Query().
		Where(contactdetails.TenantID(tenantID), contactdetails.EmployeeID(id), contactdetails.PersonalEmailNotNil()).First(ctx)
	if err != nil {
		return ""
	}
	return realEmail(*c.PersonalEmail)
}

func (s *Service) loginEmail(ctx context.Context, id uuid.UUID) string {
	u, err := s.orm.CustomUser.Query().
		Where(customuser.Or(customuser.ID(id), customuser.ExternalID(id.String())), customuser.IsActive(true)).First(ctx)
	if err != nil {
		return ""
	}
	return realEmail(u.Email)
}

func realEmail(mail string) string {
	mail = strings.TrimSpace(mail)
	if !strings.Contains(mail, "@") || strings.HasSuffix(mail, noEmail) {
		return ""
	}
	return mail
}

// TenantSlug is the company's name in web addresses, "" when unknown.
func (s *Service) TenantSlug(ctx context.Context, tenantID uuid.UUID) string {
	return s.tenantSlug(ctx, tenantID)
}
