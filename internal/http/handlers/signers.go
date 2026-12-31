package handlers

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/payrollrunjob"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/signatures"
)

// signers names the people behind logins on documents. The zero value names nobody.
type signers struct {
	log        *zap.Logger
	orm        *ent.Client
	signatures *signatures.Service
}

// logins are the ERP's copies of an SSO login, which HR's record may point at by either id.
func (s signers) logins(ctx context.Context, userID uuid.UUID) []*ent.CustomUser {
	rows, err := s.orm.CustomUser.Query().
		Where(customuser.Or(customuser.ID(userID), customuser.ExternalID(userID.String()))).All(ctx)
	if err != nil {
		s.log.Warn("name of a login", zap.Error(err))
	}
	return rows
}

// staff is the employee record of a login in the company, or nil. The record in use comes before one
// that was removed.
func (s signers) staff(ctx context.Context, tenantID, userID uuid.UUID) *ent.Employee {
	ids := []uuid.UUID{userID}
	for _, u := range s.logins(ctx, userID) {
		ids = append(ids, u.ID)
	}
	emp, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.UserIDIn(ids...)).
		Order(ent.Asc(employee.FieldDeleted)).First(ctx)
	if err != nil {
		if !ent.IsNotFound(err) {
			s.log.Warn("staff record of a login", zap.Error(err))
		}
		return nil
	}
	return emp
}

// name is the first name found for a list of logins: the company's own staff come first, then
// whoever has a name on their login. A run that support started for a company is on record under a
// login the company does not know, so that login must not hide the staff member who ran it before.
func (s signers) name(ctx context.Context, tenantID uuid.UUID, userIDs ...uuid.UUID) string {
	if s.orm == nil {
		return ""
	}
	seen := map[uuid.UUID]bool{uuid.Nil: true}
	var distinct []uuid.UUID
	for _, id := range userIDs {
		if !seen[id] {
			seen[id] = true
			distinct = append(distinct, id)
		}
	}
	for _, id := range distinct {
		if name := people.FullName(s.staff(ctx, tenantID, id)); name != "" {
			return name
		}
	}
	for _, id := range distinct {
		for _, u := range s.logins(ctx, id) {
			if name := strings.Join(strings.Fields(u.FirstName+" "+u.MiddleName+" "+u.LastName), " "); name != "" {
				return name
			}
		}
	}
	return ""
}

// signatory is the first of the logins that works for the company now, with the job title and the
// signature they keep in their account. Nobody found leaves lines to sign by hand.
func (s signers) signatory(ctx context.Context, tenantID uuid.UUID, staff *employees.Service, userIDs ...uuid.UUID) employees.Signatory {
	if s.orm == nil {
		return employees.Signatory{}
	}
	for _, id := range userIDs {
		if id == uuid.Nil {
			continue
		}
		emp := s.staff(ctx, tenantID, id)
		if emp == nil || emp.Deleted || emp.Terminated {
			continue
		}
		out := employees.Signatory{Name: people.FullName(emp), Signature: s.signatures.ForRecord(ctx, tenantID, id, signatures.Copy{})}
		if p, err := staff.People(ctx, tenantID, emp.ID); err == nil {
			out.Position = p[emp.ID].JobTitle
		}
		return out
	}
	return employees.Signatory{}
}

// payrollRunners are the logins that ran the payroll of a month, the latest first.
func (s signers) payrollRunners(ctx context.Context, tenantID uuid.UUID, month time.Time) []uuid.UUID {
	rows, err := s.orm.PayrollRunJob.Query().Where(payrollrunjob.TenantID(tenantID), payrollrunjob.Period(month),
		payrollrunjob.StatusEQ(payrollrunjob.StatusCompleted), payrollrunjob.CreatedByNotNil()).
		Order(ent.Desc(payrollrunjob.FieldCreatedAt)).Limit(20).All(ctx)
	if err != nil {
		s.log.Warn("who ran the payroll", zap.Error(err))
	}
	out := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		out[i] = *r.CreatedBy
	}
	return out
}
