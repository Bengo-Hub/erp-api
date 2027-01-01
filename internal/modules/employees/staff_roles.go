package employees

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
)

// KeyStaffRoles is the AppSetting key of the staff role policy. The platform tenant's row is the
// default every company inherits; a company row holds only what it changes (doctemplates serves
// GET/PUT/DELETE /business/staff-roles).
const KeyStaffRoles = "staff_role_policy"

// DefaultNonStaffRoles are the SSO role codes of people a company serves rather than employs.
// They follow auth-api's CUSTOMER_ROLES default (the source of the list), plus marketflow_reviewer,
// the Meta app review login, which is not a person on any payroll.
var DefaultNonStaffRoles = []string{
	"customer", "member", "student", "parent", "client",
	"isp_customer", "library_member", "guest", "patient",
	"marketflow_reviewer",
}

// StaffRoles is the staff role policy: an SSO member whose roles are all in NonStaffRoles is not
// staff, so ERP never makes them an employee. Any other role makes the member staff.
type StaffRoles struct {
	NonStaffRoles []string `json:"non_staff_roles"`
}

// DefaultStaffRoles is the code default that stands in until the platform stores its own.
func DefaultStaffRoles() StaffRoles {
	return StaffRoles{NonStaffRoles: append([]string(nil), DefaultNonStaffRoles...)}
}

var roleCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// Validate checks every role code is a plain lowercase code and the list is of a sane size.
func (p StaffRoles) Validate() error {
	if len(p.NonStaffRoles) > 100 {
		return fmt.Errorf("non_staff_roles holds at most 100 role codes")
	}
	for _, r := range p.NonStaffRoles {
		if !roleCodePattern.MatchString(r) {
			return fmt.Errorf("non_staff_roles: %q is not a role code (lowercase letters, digits, _ . -)", r)
		}
	}
	return nil
}

// IsNonStaffRole reports whether one SSO role code is in the policy's non-staff list.
func (p StaffRoles) IsNonStaffRole(role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	for _, r := range p.NonStaffRoles {
		if strings.ToLower(strings.TrimSpace(r)) == role {
			return true
		}
	}
	return false
}

// MemberKind is what the policy makes of an SSO member.
type MemberKind int

const (
	// MemberUnknown: the source carried no roles (an email change event), so nothing can be
	// decided; an existing employee record is kept up to date, none is created.
	MemberUnknown MemberKind = iota
	// MemberStaff: at least one role is a staff role.
	MemberStaff
	// MemberNonStaff: every role is a non-staff role (customer, student, ...).
	MemberNonStaff
	// MemberSystem: a platform-management account; never an employee of any company.
	MemberSystem
)

func (k MemberKind) String() string {
	switch k {
	case MemberStaff:
		return "staff"
	case MemberNonStaff:
		return "non_staff"
	case MemberSystem:
		return "system"
	}
	return "unknown"
}

// Values auth-api puts in account_type (tokens, /me, member lookups) and kind (member lookups and
// user events).
const (
	AccountTypeSystem  = "system"
	MemberKindStaff    = "staff"
	MemberKindCustomer = "customer"
	MemberKindSystem   = "system"
)

// AuthMember is an SSO member of a company as auth-api describes it (a user event, the S2S member
// list or a POS staff purchase).
type AuthMember struct {
	TenantID   uuid.UUID
	AuthUserID uuid.UUID
	Email      string
	FullName   string
	OutletID   *uuid.UUID
	// Roles are the member's SSO roles in the company; nil when the source carried none.
	Roles []string
	// AccountType is auth-api's account_type ("system" for a platform-management account); empty
	// means a person.
	AccountType string
	// Kind is auth-api's member kind (staff, customer or system); empty when not sent.
	Kind string
	// PlatformAdmin is the older platform-owner heuristic (consumers.IsPlatformAdmin).
	PlatformAdmin bool
	// VouchedStaff is set by a caller that acts on the person as staff of the company (a POS
	// purchase recovered from salary): with no roles to judge by, the person counts as staff.
	VouchedStaff bool
	// Chosen is set when HR picked this login to become a new record, so a person with the same name is
	// somebody else.
	Chosen bool
}

// Classify is the one place that decides whether an SSO member is staff. It follows auth-api's
// kind (staff, customer or system) when it is sent and falls back to the role list when it is not
// (user events carry no kind):
//   - a system account (account_type or kind "system", or the platform-domain admin check) is
//     never staff, whatever its roles; a superuser role alone never excludes a person;
//   - kind "customer" is not staff;
//   - otherwise any role outside the company's non-staff list makes staff and roles that are all
//     in it make non-staff (the company's override can only narrow auth's "staff");
//   - with no roles: kind "staff" is staff, a stated empty list is non-staff, a vouching caller
//     (a POS staff purchase) is staff, and no role information at all is unknown.
func (p StaffRoles) Classify(m AuthMember) MemberKind {
	kind := strings.ToLower(strings.TrimSpace(m.Kind))
	if strings.EqualFold(strings.TrimSpace(m.AccountType), AccountTypeSystem) || kind == MemberKindSystem || m.PlatformAdmin {
		return MemberSystem
	}
	if kind == MemberKindCustomer {
		return MemberNonStaff
	}
	hasRole := false
	for _, r := range m.Roles {
		if strings.TrimSpace(r) == "" {
			continue
		}
		hasRole = true
		if !p.IsNonStaffRole(r) {
			return MemberStaff
		}
	}
	if hasRole {
		return MemberNonStaff
	}
	if kind == MemberKindStaff {
		return MemberStaff
	}
	// A stated, empty role list is no staff role (auth-api's kind rule says customer).
	if m.Roles != nil {
		return MemberNonStaff
	}
	if m.VouchedStaff {
		return MemberStaff
	}
	return MemberUnknown
}

// staffRolesTTL is how long a company's resolved policy is reused (it is read on every
// authenticated request by the login shadow sync).
const staffRolesTTL = time.Minute

type cachedStaffRoles struct {
	at  time.Time
	val StaffRoles
}

// WithStaffRoles wires the resolver of a company's effective staff role policy (the inherited
// setting in doctemplates). Unset, the code default applies.
func (s *Service) WithStaffRoles(fn func(ctx context.Context, tenantID uuid.UUID) StaffRoles) *Service {
	s.staffRoles = fn
	s.staffRolesCache = &sync.Map{}
	return s
}

// StaffRolesFor is the company's effective staff role policy.
func (s *Service) StaffRolesFor(ctx context.Context, tenantID uuid.UUID) StaffRoles {
	if s == nil || s.staffRoles == nil {
		return DefaultStaffRoles()
	}
	if v, ok := s.staffRolesCache.Load(tenantID); ok {
		if c := v.(cachedStaffRoles); time.Since(c.at) < staffRolesTTL {
			return c.val
		}
	}
	val := s.staffRoles(ctx, tenantID)
	s.staffRolesCache.Store(tenantID, cachedStaffRoles{at: time.Now(), val: val})
	return val
}

// SyncOutcome is what ProjectAuthMember did with a member.
type SyncOutcome string

const (
	SyncCreated             SyncOutcome = "created"
	SyncUpdated             SyncOutcome = "updated"
	SyncSkippedSystem       SyncOutcome = "skipped_system_account"
	SyncSkippedNonStaff     SyncOutcome = "skipped_non_staff"
	SyncSkippedRolesUnknown SyncOutcome = "skipped_roles_unknown"
	// SyncKeptNonStaff: the member is not staff but already has an employee record, which is
	// left untouched for HR to review (cmd/staff-audit lists it).
	SyncKeptNonStaff SyncOutcome = "kept_unchanged_non_staff"
	// SyncSameName: somebody on the staff list has the name of this login. No second record is made; HR
	// says on the staff logins page whether they are the same person.
	SyncSameName SyncOutcome = "waits_same_name"
)

// ProjectAuthMember is the only way an SSO member becomes (or stays in step with) an employee:
// the auth.user consumer, the sync-employees backfill and the POS staff purchase all call it.
// Staff are created or updated; a system account or a member whose roles are all non-staff never
// gets an Employee or a CustomUser here (an existing record is left exactly as it is, for HR or
// the staff-audit report to review); a member with unknown roles only updates an existing record.
// A new login with the e-mail address of somebody on the staff list becomes theirs. With only the same
// name it waits for HR, and the record with that name is returned when there is one, so a purchase at the
// till still lands on the right pay.
func (s *Service) ProjectAuthMember(ctx context.Context, m AuthMember) (*ent.Employee, SyncOutcome, error) {
	if m.TenantID == uuid.Nil || m.AuthUserID == uuid.Nil {
		return nil, "", fmt.Errorf("employees: project member requires tenant_id and auth_user_id")
	}
	kind := s.StaffRolesFor(ctx, m.TenantID).Classify(m)
	if kind == MemberSystem {
		return nil, SyncSkippedSystem, nil
	}
	existing, err := s.OfAuthUser(ctx, m.TenantID, m.AuthUserID)
	if err != nil {
		return nil, "", err
	}
	switch kind {
	case MemberNonStaff:
		if existing != nil {
			return existing, SyncKeptNonStaff, nil
		}
		return nil, SyncSkippedNonStaff, nil
	case MemberUnknown:
		if existing == nil {
			return nil, SyncSkippedRolesUnknown, nil
		}
	}
	if m.Chosen && existing != nil && existing.Deleted {
		if err := releaseRemoved(ctx, s.orm, m.TenantID, *existing.UserID); err != nil {
			return nil, "", err
		}
		existing = nil
	}
	if existing == nil && !m.Chosen {
		staff, err := s.staffList(ctx, m.TenantID)
		if err != nil {
			return nil, "", err
		}
		sameEmail, sameName := staff.of(m.Email, m.FullName)
		switch {
		case len(sameEmail) == 1:
			row, err := s.LinkLogin(ctx, m.TenantID, sameEmail[0].ID, m)
			return row, SyncUpdated, err
		case len(sameName) == 1:
			return sameName[0], SyncSameName, nil
		case len(sameName) > 1:
			return nil, SyncSameName, nil
		}
	}
	row, err := s.upsertFromAuthUser(ctx, m.TenantID, m.AuthUserID, m.Email, m.FullName, m.OutletID)
	if err != nil {
		return nil, "", err
	}
	if existing == nil {
		return row, SyncCreated, nil
	}
	return row, SyncUpdated, nil
}

// OfAuthUser finds the company's employee record linked to an auth user (through the
// CustomUser shadow): the current record, else a removed one so a removed person is never
// re-created. Nil when none.
func (s *Service) OfAuthUser(ctx context.Context, tenantID, authUserID uuid.UUID) (*ent.Employee, error) {
	cu, err := s.orm.CustomUser.Query().Where(customuser.ExternalID(authUserID.String())).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("employees: query custom_user: %w", err)
	}
	e, err := ofLogin(s.orm.Employee.Query(), tenantID, cu.ID).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("employees: query employee: %w", err)
	}
	return e, nil
}
