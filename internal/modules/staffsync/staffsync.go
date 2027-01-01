// Package staffsync brings a company's outlets and staff logins into ERP. ERP ignores the events of
// a company whose plan does not include it, so a company that gets ERP later starts with neither.
// Each member of auth-api's list goes through employees.ProjectAuthMember, the same decision a
// single login event takes, so repeating a sync only updates.
package staffsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/consumers"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/services/usersync"
)

// ErrNotConfigured means this service has no key for auth-api (local development).
var ErrNotConfigured = errors.New("the login service is not connected")

// Directory lists a company's members and outlets (platformauth.MemberDirectory).
type Directory interface {
	Members(ctx context.Context, tenantRef, kind string) ([]platformauth.Member, error)
	Outlets(ctx context.Context, tenantSlug string) ([]platformauth.Outlet, error)
}

// Service syncs a company's outlets and staff logins.
type Service struct {
	auth      Directory
	employees *employees.Service
	shadows   *usersync.TenantSyncer
	log       *zap.Logger
}

// New returns a sync service. A nil directory makes every sync answer ErrNotConfigured.
func New(directory *platformauth.MemberDirectory, svc *employees.Service, shadows *usersync.TenantSyncer, log *zap.Logger) *Service {
	s := &Service{employees: svc, shadows: shadows, log: log.Named("staffsync")}
	if directory != nil {
		s.auth = directory
	}
	return s
}

// Result counts what a sync did.
type Result struct {
	Outlets int `json:"outlets"`
	Created int `json:"created"`
	Updated int `json:"updated"`
	Skipped int `json:"skipped"` // system accounts and members who are not staff
	Waiting int `json:"waiting"` // somebody on the staff list has the same name: HR decides
	Failed  int `json:"failed"`
	// Outcomes has the exact counts behind created, updated and skipped.
	Outcomes map[employees.SyncOutcome]int `json:"-"`
}

// Members reads a company's members (kind "staff" for staff only, "" for all) as the staff
// decision's input. Each member is still judged by ProjectAuthMember, so an auth-api without the
// kind filter (every member answered) is handled the same way. tenantRef is the slug or the id.
func (s *Service) Members(ctx context.Context, tenantID uuid.UUID, tenantRef, kind string) ([]employees.AuthMember, error) {
	if s.auth == nil {
		return nil, ErrNotConfigured
	}
	users, err := s.auth.Members(ctx, tenantRef, kind)
	if err != nil {
		return nil, err
	}
	out := make([]employees.AuthMember, 0, len(users))
	for _, u := range users {
		id, perr := uuid.Parse(strings.TrimSpace(u.ID))
		if perr != nil || id == uuid.Nil {
			s.log.Warn("member with an invalid id skipped", zap.String("tenant_id", tenantID.String()), zap.String("id", u.ID))
			continue
		}
		m := employees.AuthMember{
			TenantID: tenantID, AuthUserID: id, Email: u.Email, FullName: u.Name,
			Roles: u.Roles, AccountType: u.AccountType, Kind: u.Kind,
			PlatformAdmin: consumers.IsPlatformAdmin(u.Email, u.Roles),
		}
		if u.OutletID != nil {
			if oid, oerr := uuid.Parse(strings.TrimSpace(*u.OutletID)); oerr == nil && oid != uuid.Nil {
				m.OutletID = &oid
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// Logins lists a company's staff logins with the record each one belongs to.
func (s *Service) Logins(ctx context.Context, tenantID uuid.UUID) ([]employees.Login, error) {
	list, err := s.Members(ctx, tenantID, tenantID.String(), platformauth.MemberKindStaff)
	if err != nil {
		return nil, err
	}
	return s.employees.Logins(ctx, tenantID, list)
}

// Link gives a staff login of the company to a person on its staff list.
func (s *Service) Link(ctx context.Context, tenantID, employeeID, userID uuid.UUID) (*ent.Employee, error) {
	list, err := s.Members(ctx, tenantID, tenantID.String(), platformauth.MemberKindStaff)
	if err != nil {
		return nil, err
	}
	for _, m := range list {
		if m.AuthUserID == userID {
			return s.employees.LinkLogin(ctx, tenantID, employeeID, m)
		}
	}
	return nil, refuse.Because("This company has no such staff login.")
}

// Company brings one company's outlets, then its staff logins, into ERP. One member that fails is
// logged and counted; the others still sync. With chosen logins only those come in, each as a new record.
func (s *Service) Company(ctx context.Context, tenantID uuid.UUID, chosen ...uuid.UUID) (Result, error) {
	list, err := s.Members(ctx, tenantID, tenantID.String(), platformauth.MemberKindStaff)
	if err != nil {
		return Result{}, err
	}
	if len(chosen) > 0 {
		list = slices.DeleteFunc(list, func(m employees.AuthMember) bool { return !slices.Contains(chosen, m.AuthUserID) })
		for i := range list {
			list[i].Chosen = true
		}
	}
	res := Result{Outcomes: map[employees.SyncOutcome]int{}}
	// Outlets come first: a new employee is linked to the company's main one.
	if res.Outlets, err = s.outlets(ctx, tenantID); err != nil {
		return Result{}, err
	}
	for _, m := range list {
		_, outcome, perr := s.employees.ProjectAuthMember(ctx, m)
		if perr != nil {
			res.Failed++
			s.log.Error("staff login not brought into the employee list", zap.String("tenant_id", tenantID.String()),
				zap.String("auth_user_id", m.AuthUserID.String()), zap.Error(perr))
			continue
		}
		res.Outcomes[outcome]++
		switch outcome {
		case employees.SyncCreated:
			res.Created++
		case employees.SyncUpdated:
			res.Updated++
		case employees.SyncSameName:
			res.Waiting++
		default:
			res.Skipped++
		}
	}
	return res, nil
}

func (s *Service) outlets(ctx context.Context, tenantID uuid.UUID) (int, error) {
	slug, err := s.shadows.SlugOf(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("staffsync: company %s is not known here yet: %w", tenantID, err)
	}
	list, err := s.auth.Outlets(ctx, slug)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range list {
		id, perr := uuid.Parse(o.ID)
		if perr != nil {
			continue
		}
		hq := o.IsHQ
		if _, err := s.shadows.UpsertOutlet(ctx, usersync.OutletInput{
			ID: id, TenantID: tenantID, Code: o.Code, Name: o.Name, UseCase: o.UseCase,
			IsHQ: &hq, Status: o.Status, Timezone: o.Timezone,
		}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
