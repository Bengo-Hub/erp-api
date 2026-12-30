// Package employees implements tenant-isolated HR employee management (the FK hub).
package employees

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authtenant"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebankaccount"
	"github.com/Bengo-Hub/erp-api/internal/ent/userroleassignment"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// blankOrNull matches a string column that is NULL or empty (junk placeholder rows
// from the legacy migration stored NULL, not ""), so the predicate must cover both.
func blankOrNull(col string) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		s.Where(entsql.Or(entsql.IsNull(s.C(col)), entsql.EQ(s.C(col), "")))
	}
}

// StaffNumberer issues a tenant-scoped staff number (SLUG/YYYY/### from the document-sequence
// service). Kept as a minimal interface so employees doesn't import the docs/sequence package.
type StaffNumberer interface {
	GenerateEmployeeNumber(ctx context.Context, tenantID uuid.UUID, slug string) (string, error)
	// RestartEmployeeNumbers makes the next staff number the first one again.
	RestartEmployeeNumbers(ctx context.Context, tenantID uuid.UUID) error
}

// Service holds employee CRUD + derived-field recomputation. Every query is filtered by
// tenant_id; callers pass the tenant from the request scope.
type Service struct {
	orm *ent.Client
	seq StaffNumberer // optional; when set, blank staff numbers are auto-issued as SLUG/YYYY/###
	// systemTenant owns the platform job groups every company inherits.
	systemTenant uuid.UUID
	// staffRoles resolves a company's staff role policy (see WithStaffRoles); nil = code default.
	staffRoles      func(ctx context.Context, tenantID uuid.UUID) StaffRoles
	staffRolesCache *sync.Map
}

func NewService(orm *ent.Client) *Service { return &Service{orm: orm} }

// WithSequence wires the staff-number generator so new employees get a meaningful number.
func (s *Service) WithSequence(seq StaffNumberer) *Service {
	s.seq = seq
	return s
}

// WithSystemTenant sets the tenant whose job groups every company inherits.
func (s *Service) WithSystemTenant(id uuid.UUID) *Service {
	s.systemTenant = id
	return s
}

// tenantSlug resolves the tenant's slug (used as the staff-number prefix). Blank on lookup failure.
func (s *Service) tenantSlug(ctx context.Context, tenantID uuid.UUID) string {
	if at, err := s.orm.AuthTenant.Query().Where(authtenant.ID(tenantID)).Only(ctx); err == nil {
		return at.Slug
	}
	return ""
}

// nextStaffNumber returns a generated staff number, or "" when no generator is wired.
func (s *Service) nextStaffNumber(ctx context.Context, tenantID uuid.UUID) string {
	if s.seq == nil {
		return ""
	}
	if n, err := s.seq.GenerateEmployeeNumber(ctx, tenantID, s.tenantSlug(ctx, tenantID)); err == nil {
		return n
	}
	return ""
}

// hoursPerMonth / daysPerMonth are the divisors for derived rate recomputation
// (recompute on write — never trust stored values;.
var (
	hoursPerMonth = decimal.NewFromInt(208) // 26 days * 8h
	daysPerMonth  = decimal.NewFromInt(26)
)

// ListParams filters an employee listing.
type ListParams struct {
	TenantID       uuid.UUID
	People         people.Filter
	IncludeDeleted bool
	Limit          int
	Offset         int
}

// List returns one page of tenant-scoped employees by name, with the total. Soft-deleted ones are
// left out.
func (s *Service) List(ctx context.Context, p ListParams) ([]*ent.Employee, int, error) {
	q := s.orm.Employee.Query().Where(employee.TenantID(p.TenantID), p.People.On(p.TenantID, employee.FieldID))
	if !p.IncludeDeleted {
		q = q.Where(employee.Deleted(false))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("employees: count: %w", err)
	}
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 50
	}
	rows, err := q.Order(ent.Asc(employee.FieldFirstName, employee.FieldLastName, employee.FieldID)).
		Limit(p.Limit).Offset(p.Offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("employees: list: %w", err)
	}
	return rows, total, nil
}

// Get fetches one tenant-scoped employee.
func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID) (*ent.Employee, error) {
	return s.orm.Employee.Query().
		Where(employee.TenantID(tenantID), employee.ID(id)).
		Only(ctx)
}

// CreateInput is the payload for creating an employee.
type CreateInput struct {
	OutletID          *uuid.UUID
	UserID            *uuid.UUID
	EmployeeNumber    string
	FirstName         string
	LastName          string
	Email             string
	Gender            string
	NationalID        string
	PinNo             string
	ShifOrNhifNumber  string
	NssfNo            string
	ResidentialStatus string
	IsDirector        bool
	IsShareholder     bool
	DateOfBirth       *time.Time
	MiddleName        string // kept in the employee's metadata
}

// ErrNameRequired is returned by Create when first_name or last_name is blank. The HTTP
// layer maps it to 400 validation_failed (this is what allowed the blank placeholder rows).
var ErrNameRequired = fmt.Errorf("first_name and last_name are required")

// Create inserts a tenant-scoped employee.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, in CreateInput) (*ent.Employee, error) {
	if strings.TrimSpace(in.FirstName) == "" || strings.TrimSpace(in.LastName) == "" {
		return nil, ErrNameRequired
	}
	// Auto-issue a meaningful staff number (SLUG/YYYY/###) when the caller didn't supply one.
	if strings.TrimSpace(in.EmployeeNumber) == "" {
		in.EmployeeNumber = s.nextStaffNumber(ctx, tenantID)
	}
	// No outlet chosen: the company's default outlet (its only one, else its HQ) when it has one.
	if in.OutletID == nil {
		def, err := s.DefaultOutlet(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		in.OutletID = def
	}
	b := s.orm.Employee.Create().
		SetTenantID(tenantID).
		SetEmployeeNumber(in.EmployeeNumber).
		SetFirstName(in.FirstName).
		SetLastName(in.LastName).
		SetEmail(in.Email).
		SetGender(in.Gender).
		SetNationalID(in.NationalID).
		SetPinNo(in.PinNo).
		SetShifOrNhifNumber(in.ShifOrNhifNumber).
		SetNssfNo(in.NssfNo).
		SetResidentialStatus(in.ResidentialStatus).
		SetIsDirector(in.IsDirector).
		SetIsShareholder(in.IsShareholder).
		SetNillableDateOfBirth(in.DateOfBirth)
	if in.OutletID != nil {
		b = b.SetOutletID(*in.OutletID)
	}
	if in.UserID != nil {
		b = b.SetUserID(*in.UserID)
	}
	if in.ShifOrNhifNumber != "" {
		b = b.SetShifOrNhifNumber(in.ShifOrNhifNumber)
	}
	if strings.TrimSpace(in.MiddleName) != "" {
		b = b.SetMetadata(withMeta(nil, metaMiddleName, in.MiddleName))
	}
	row, err := b.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("employees: create: %w", err)
	}
	return row, nil
}

// upsertFromAuthUser projects an auth-api user into an erp Employee, keyed (verifiable)
// on the auth user id. It is idempotent: re-running updates the same row rather than
// creating duplicates. Steps:
//  1. resolve/create the erp CustomUser shadow for this auth user (keyed on external_id =
//     authUserID), mirroring rbac.EnsureUserFromToken's provisioning;
//  2. find the employee by user_id == customUser.id (the CustomUser shadow id) and upsert
//     name/email/outlet, giving the next number of the company's staff number sequence when the
//     record has none.
//
// With no outlet given, a new record gets the company's default outlet and an existing record
// without one gets the company's only outlet; an existing link is never changed by a default.
// Only ProjectAuthMember calls it, after deciding the member is staff.
func (s *Service) upsertFromAuthUser(ctx context.Context, tenantID, authUserID uuid.UUID, email, fullName string, outletID *uuid.UUID) (*ent.Employee, error) {
	cu, before, err := s.ensureCustomUser(ctx, tenantID, authUserID, email, fullName)
	if err != nil {
		return nil, err
	}

	first, last := splitName(fullName)

	existing, err := ofLogin(s.orm.Employee.Query(), tenantID, cu.ID).First(ctx)
	if ent.IsNotFound(err) {
		b := s.orm.Employee.Create().
			SetTenantID(tenantID).
			SetUserID(cu.ID).
			SetFirstName(first).
			SetLastName(last).
			SetEmail(email).
			SetEmployeeNumber(s.nextStaffNumber(ctx, tenantID))
		if outletID == nil {
			if outletID, err = s.DefaultOutlet(ctx, tenantID); err != nil {
				return nil, err
			}
		}
		if outletID != nil {
			b = b.SetOutletID(*outletID)
		}
		return b.Save(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("employees: upsert lookup: %w", err)
	}

	upd := existing.Update()
	// HR's own spelling wins: payslips and tax returns need the legal name, while a login may say
	// just "Brian". The record follows the login only while it still says what the login said.
	if before == nil || followsLogin(existing.FirstName+" "+existing.LastName, before.FirstName+" "+before.LastName) {
		if first != "" {
			upd = upd.SetFirstName(first)
		}
		if last != "" {
			upd = upd.SetLastName(last)
		}
	}
	if email != "" && (before == nil || followsLogin(existing.Email, before.Email)) {
		upd = upd.SetEmail(email)
	}
	if outletID == nil && existing.OutletID == nil {
		if outletID, err = s.soleOutlet(ctx, tenantID); err != nil {
			return nil, err
		}
	}
	if outletID != nil {
		upd = upd.SetOutletID(*outletID)
	}
	if !existing.Deleted && (existing.EmployeeNumber == nil || *existing.EmployeeNumber == "") {
		upd = upd.SetEmployeeNumber(s.nextStaffNumber(ctx, tenantID))
	}
	return upd.Save(ctx)
}

// ofLogin finds a login's employee record: the current one before a removed one, then the newest.
func ofLogin(q *ent.EmployeeQuery, tenantID, userID uuid.UUID) *ent.EmployeeQuery {
	return q.Where(employee.TenantID(tenantID), employee.UserID(userID)).
		Order(ent.Asc(employee.FieldDeleted), ent.Desc(employee.FieldCreatedAt))
}

// followsLogin reports whether an employee field is empty or still holds what the login held.
func followsLogin(recorded, login string) bool {
	recorded = strings.TrimSpace(recorded)
	return recorded == "" || strings.EqualFold(recorded, strings.TrimSpace(login))
}

// HasAny reports whether the company has any employee record, removed ones included.
func (s *Service) HasAny(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	return s.orm.Employee.Query().Where(employee.TenantID(tenantID)).Exist(ctx)
}

// Employee metadata keys set when the person's login is disabled in auth-api. HR sees them on the
// dashboard ("login disabled, review exit") and decides whether to exit the person.
const (
	MetaLoginDisabledAt = "login_disabled_at"
	MetaLoginStatus     = "login_status"
)

// DeactivateAuthUser reacts to auth-api disabling a user: the ERP login shadow is marked inactive
// and every current employee record of the user is flagged for HR review. Employment, pay and
// history stay as they are: exiting someone is HR's decision (Mark as exited, then final pay).
// Returns how many employee records were flagged.
func (s *Service) DeactivateAuthUser(ctx context.Context, authUserID uuid.UUID, status string, at time.Time) (int, error) {
	if _, err := s.orm.CustomUser.Update().Where(customuser.ID(authUserID), customuser.IsActive(true)).
		SetIsActive(false).Save(ctx); err != nil {
		return 0, fmt.Errorf("employees: deactivate user: %w", err)
	}
	emps, err := s.orm.Employee.Query().Where(employee.UserID(authUserID), employee.Deleted(false), employee.Terminated(false)).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("employees: deactivate user: %w", err)
	}
	for _, e := range emps {
		meta := map[string]any{}
		for k, v := range e.Metadata {
			meta[k] = v
		}
		if _, flagged := meta[MetaLoginDisabledAt]; !flagged {
			meta[MetaLoginDisabledAt] = at.UTC().Format(time.RFC3339)
		}
		meta[MetaLoginStatus] = status
		if err := e.Update().SetMetadata(meta).Exec(ctx); err != nil {
			return 0, fmt.Errorf("employees: flag employee: %w", err)
		}
	}
	return len(emps), nil
}

// HardDeleteAuthUser reacts to auth-api's real hard-delete (AdminPurgeUser, published as
// auth.user.deleted) of a platform user. Two different things reference this user's id:
//
//   - CustomUser (this package's SSO/RBAC shadow, PK == authUserID) + its
//     UserRoleAssignment child (real OnDelete:NoAction FK) — pure identity data,
//     hard-deleted here, child first.
//   - Employee (own random PK, plain `user_id` column pointing at CustomUser.id — no
//     ent edge/FK at all) is the documented "FK hub" for 40+ payroll/leave/attendance/
//     contract/loan/benefit tables with no cascade of their own. Hard-deleting it would
//     orphan or destroy that HR/payroll history. It already carries a `deleted bool`
//     soft-delete field for exactly this situation — SOFT-delete it (deleted=true)
//     instead, across every tenant this person was an employee of.
//
// No-op (not an error) if the user was never provisioned in erp-api at all.
func (s *Service) HardDeleteAuthUser(ctx context.Context, authUserID uuid.UUID) error {
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("employees: hard-delete: begin tx: %w", err)
	}

	if _, err := tx.Employee.Update().
		Where(employee.UserID(authUserID), employee.Deleted(false)).
		SetDeleted(true).
		Save(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("employees: hard-delete: soft-delete employee records: %w", err)
	}

	if _, err := tx.CustomUser.Get(ctx, authUserID); err != nil {
		_ = tx.Rollback()
		if ent.IsNotFound(err) {
			return nil // never provisioned locally beyond a soft-deleted Employee, if any
		}
		return fmt.Errorf("employees: hard-delete: query custom user: %w", err)
	}

	if _, err := tx.UserRoleAssignment.Delete().Where(userroleassignment.UserID(authUserID)).Exec(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("employees: hard-delete: delete role assignments: %w", err)
	}
	if err := tx.CustomUser.DeleteOneID(authUserID).Exec(ctx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("employees: hard-delete: delete custom user: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("employees: hard-delete: commit: %w", err)
	}
	return nil
}

// ensureCustomUser resolves the erp CustomUser shadow keyed on external_id (= auth user id),
// creating it if absent. Mirrors rbac.EnsureUserFromToken's provisioning (without role
// reconciliation, which the auth.user consumer/backfill does not need). before is the shadow as it
// was, nil for a new one.
func (s *Service) ensureCustomUser(ctx context.Context, tenantID, authUserID uuid.UUID, email, fullName string) (now, before *ent.CustomUser, err error) {
	externalID := authUserID.String()
	first, last := splitName(fullName)

	u, err := s.orm.CustomUser.Query().
		Where(customuser.ExternalID(externalID)).
		Only(ctx)
	if ent.IsNotFound(err) {
		// CustomUser.email is NotEmpty in the schema; fall back to a stable placeholder.
		if strings.TrimSpace(email) == "" {
			email = externalID + "@unknown.local"
		}
		// Pin the PK to the auth user id, mirroring the SSO/rbac provisioning path
		// (rbac.Service SetID(extUUID)). This consumer/backfill path fires BEFORE an
		// admin-provisioned user's first login and wins the create race; without SetID
		// the row gets a random PK while RBAC (UserRoleAssignment.UserID / requirePermission
		// scope.UserID) keys on the auth id → every non-superuser request 403s. This was
		// fixed for the SSO path on 2026-07-10 but the event/backfill path was missed.
		now, err = s.orm.CustomUser.Create().
			SetID(authUserID).
			SetTenantID(tenantID).
			SetExternalID(externalID).
			SetEmail(email).
			SetFirstName(first).
			SetLastName(last).
			Save(ctx)
		return now, nil, err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("employees: query custom_user: %w", err)
	}
	upd := u.Update()
	if email != "" && email != u.Email {
		upd = upd.SetEmail(email)
	}
	if first != "" {
		upd = upd.SetFirstName(first)
	}
	if last != "" {
		upd = upd.SetLastName(last)
	}
	if u.TenantID == uuid.Nil && tenantID != uuid.Nil {
		upd = upd.SetTenantID(tenantID)
	}
	now, err = upd.Save(ctx)
	return now, u, err
}

// ReactivateAuthUser undoes DeactivateAuthUser when auth-api reports the login active again: the
// ERP login works and HR's "login disabled" note goes from the person's records.
func (s *Service) ReactivateAuthUser(ctx context.Context, authUserID uuid.UUID) error {
	n, err := s.orm.CustomUser.Update().Where(customuser.ID(authUserID), customuser.IsActive(false)).SetIsActive(true).Save(ctx)
	if err != nil {
		return fmt.Errorf("employees: reactivate user: %w", err)
	}
	if n == 0 {
		return nil
	}
	emps, err := s.orm.Employee.Query().Where(employee.UserID(authUserID), employee.Deleted(false)).All(ctx)
	if err != nil {
		return fmt.Errorf("employees: reactivate user: %w", err)
	}
	for _, e := range emps {
		if _, flagged := e.Metadata[MetaLoginDisabledAt]; !flagged {
			continue
		}
		meta := withMeta(withMeta(e.Metadata, MetaLoginDisabledAt, ""), MetaLoginStatus, "")
		if err := e.Update().SetMetadata(meta).Exec(ctx); err != nil {
			return fmt.Errorf("employees: clear login flag: %w", err)
		}
	}
	return nil
}

// SoftDeleteBlankPlaceholders soft-deletes keyless junk employees for a tenant: rows with no
// SSO link (user_id IS NULL) AND empty first_name/last_name/email. Returns the count deleted.
// Used by the one-time backfill after projecting real auth users (cmd/sync-employees).
func (s *Service) SoftDeleteBlankPlaceholders(ctx context.Context, tenantID uuid.UUID) (int, error) {
	return s.orm.Employee.Update().
		Where(
			employee.TenantID(tenantID),
			employee.UserIDIsNil(),
			employee.Deleted(false),
			blankOrNull(employee.FieldFirstName),
			blankOrNull(employee.FieldLastName),
		).
		SetDeleted(true).
		Save(ctx)
}

// splitName splits a full name on the first space: first token = first_name, the remainder
// (trimmed) = last_name. "Jane" -> ("Jane",""); "Jane Mary Doe" -> ("Jane","Mary Doe").
func splitName(full string) (first, last string) {
	full = strings.TrimSpace(full)
	if full == "" {
		return "", ""
	}
	if i := strings.IndexByte(full, ' '); i >= 0 {
		return strings.TrimSpace(full[:i]), strings.TrimSpace(full[i+1:])
	}
	return full, ""
}

// RenumberEmployees gives every employee on record a new staff number in the format of the company's
// document sequence, from the first number on, in creation order. Payslips and contracts reference
// the employee id, not the number. Returns the count updated.
func (s *Service) RenumberEmployees(ctx context.Context, tenantID uuid.UUID) (int, error) {
	if s.seq == nil {
		return 0, fmt.Errorf("employees: staff-number generator not configured")
	}
	emps, err := s.orm.Employee.Query().
		Where(employee.TenantID(tenantID), employee.Deleted(false)).
		Order(ent.Asc(employee.FieldCreatedAt)).All(ctx)
	if err != nil {
		return 0, err
	}
	if err := s.seq.RestartEmployeeNumbers(ctx, tenantID); err != nil {
		return 0, fmt.Errorf("employees: restart staff numbers: %w", err)
	}
	slug := s.tenantSlug(ctx, tenantID)
	n := 0
	for _, e := range emps {
		num, gerr := s.seq.GenerateEmployeeNumber(ctx, tenantID, slug)
		if gerr != nil {
			return n, gerr
		}
		if _, uerr := e.Update().SetEmployeeNumber(num).Save(ctx); uerr != nil {
			return n, uerr
		}
		n++
	}
	return n, nil
}

// SoftDelete marks an employee deleted (tenant-scoped).
func (s *Service) SoftDelete(ctx context.Context, tenantID, id uuid.UUID) error {
	n, err := s.orm.Employee.Update().
		Where(employee.TenantID(tenantID), employee.ID(id)).
		SetDeleted(true).Save(ctx)
	if err != nil {
		return fmt.Errorf("employees: delete: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("employees: not found")
	}
	return nil
}

// SetPrimaryBankAccount enforces "single primary per employee" atomically (port of
// EmployeeBankAccountViewSet): clears the flag on siblings, sets it on the target.
func (s *Service) SetPrimaryBankAccount(ctx context.Context, tenantID, employeeID, accountID uuid.UUID) error {
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("employees: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.EmployeeBankAccount.Update().
		Where(
			employeebankaccount.TenantID(tenantID),
			employeebankaccount.EmployeeID(employeeID),
		).SetIsPrimary(false).Save(ctx); err != nil {
		return fmt.Errorf("employees: clear primary: %w", err)
	}
	n, err := tx.EmployeeBankAccount.Update().
		Where(
			employeebankaccount.TenantID(tenantID),
			employeebankaccount.EmployeeID(employeeID),
			employeebankaccount.ID(accountID),
		).SetIsPrimary(true).Save(ctx)
	if err != nil {
		return fmt.Errorf("employees: set primary: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("employees: bank account not found for employee")
	}
	return tx.Commit()
}
