// Package doctemplates holds the platform-inherited, company-customisable settings behind
// generated documents: the officer pay policy that shapes director and shareholder contracts, the
// contract and governance templates, the document-sharing defaults, and the staff role policy
// that decides which SSO members become employees.
//
// Every setting follows the platform-templates rule: the platform tenant's AppSetting row is the
// default (a code default stands in until it exists), a company row holds only what it changes,
// and Reset deletes the company row so the company inherits again.
package doctemplates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// AppSetting keys.
const (
	KeyOfficerPay = "officer_remuneration"
	KeyTemplates  = "document_templates"
	KeySharing    = "document_sharing"
)

// ErrInvalid wraps a validation failure (the handlers answer 400).
var ErrInvalid = errors.New("invalid setting")

// Service resolves and stores the inherited document settings.
type Service struct {
	orm    *ent.Client
	system uuid.UUID
}

// NewService builds the service. system is the platform tenant whose rows every company
// inherits; uuid.Nil means code defaults only.
func NewService(orm *ent.Client, system uuid.UUID) *Service {
	return &Service{orm: orm, system: system}
}

// SystemTenant is the platform tenant id.
func (s *Service) SystemTenant() uuid.UUID { return s.system }

// spec describes one single-record setting.
type spec[T any] struct {
	key      string
	def      func() T
	validate func(T) error
}

var paySpec = spec[employees.OfficerPay]{
	key: KeyOfficerPay, def: employees.DefaultOfficerPay,
	validate: func(p employees.OfficerPay) error { return p.Validate() },
}

// staffSpec is the staff role policy: the SSO role codes that never make a member an employee
// (customers, students and the like). Its key and default live in employees, which applies it.
var staffSpec = spec[employees.StaffRoles]{
	key: employees.KeyStaffRoles, def: employees.DefaultStaffRoles,
	validate: func(p employees.StaffRoles) error { return p.Validate() },
}

// SharingSettings are the defaults for new share links.
type SharingSettings struct {
	// DefaultExpiryDays is how long a new link lives when the creator gives no expiry. 0 means
	// links do not expire unless an expiry is given.
	DefaultExpiryDays int `json:"default_expiry_days"`
}

var sharingSpec = spec[SharingSettings]{
	key: KeySharing, def: func() SharingSettings { return SharingSettings{DefaultExpiryDays: 30} },
	validate: func(v SharingSettings) error {
		if v.DefaultExpiryDays < 0 || v.DefaultExpiryDays > 3650 {
			return fmt.Errorf("default_expiry_days must be between 0 and 3650")
		}
		return nil
	},
}

func (s *Service) platformFields(ctx context.Context, key string) (map[string]json.RawMessage, error) {
	if s.system == uuid.Nil {
		return nil, nil
	}
	return inherited.Fields(ctx, s.orm, s.system, key)
}

// effective resolves a setting for a company: code default, then platform row, then company row.
// For the platform tenant itself the platform row is the company row.
func effective[T any](ctx context.Context, s *Service, sp spec[T], tenantID uuid.UUID) (inherited.Record[T], error) {
	platform, err := s.platformFields(ctx, sp.key)
	if err != nil {
		return inherited.Record[T]{}, err
	}
	if tenantID == s.system {
		return inherited.Overlay(sp.def(), nil, platform)
	}
	own, err := inherited.Fields(ctx, s.orm, tenantID, sp.key)
	if err != nil {
		return inherited.Record[T]{}, err
	}
	return inherited.Overlay(sp.def(), platform, own)
}

// save applies a partial JSON patch to the current effective value and stores only the fields
// that differ from what the tenant would otherwise inherit (the code default for the platform).
func save[T any](ctx context.Context, s *Service, sp spec[T], tenantID uuid.UUID, patch []byte) (inherited.Record[T], error) {
	cur, err := effective(ctx, s, sp, tenantID)
	if err != nil {
		return cur, err
	}
	next := cur.Value
	if err := json.Unmarshal(patch, &next); err != nil {
		return cur, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := sp.validate(next); err != nil {
		return cur, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	base := sp.def()
	if tenantID != s.system {
		p, err := effective(ctx, s, sp, s.system)
		if err != nil {
			return cur, err
		}
		base = p.Value
	}
	diff, err := inherited.Diff(base, next)
	if err != nil {
		return cur, err
	}
	if len(diff) == 0 {
		err = inherited.Delete(ctx, s.orm, tenantID, sp.key)
	} else {
		err = inherited.Save(ctx, s.orm, tenantID, sp.key, diff)
	}
	if err != nil {
		return cur, err
	}
	return effective(ctx, s, sp, tenantID)
}

// OfficerPay is the company's effective officer pay policy with the source of each field.
func (s *Service) OfficerPay(ctx context.Context, tenantID uuid.UUID) (inherited.Record[employees.OfficerPay], error) {
	return effective(ctx, s, paySpec, tenantID)
}

// EffectiveOfficerPay is the policy contracts render with; the platform default on any error, so
// a contract always renders.
func (s *Service) EffectiveOfficerPay(ctx context.Context, tenantID uuid.UUID) employees.OfficerPay {
	if s == nil {
		return employees.DefaultOfficerPay()
	}
	r, err := s.OfficerPay(ctx, tenantID)
	if err != nil {
		return employees.DefaultOfficerPay()
	}
	return r.Value
}

// SaveOfficerPay stores a company's (or, for the system tenant, the platform's) changes.
func (s *Service) SaveOfficerPay(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[employees.OfficerPay], error) {
	return save(ctx, s, paySpec, tenantID, patch)
}

// ResetOfficerPay drops the company's override so it inherits the platform policy again.
func (s *Service) ResetOfficerPay(ctx context.Context, tenantID uuid.UUID) (inherited.Record[employees.OfficerPay], error) {
	if err := inherited.Delete(ctx, s.orm, tenantID, KeyOfficerPay); err != nil {
		return inherited.Record[employees.OfficerPay]{}, err
	}
	return s.OfficerPay(ctx, tenantID)
}

// StaffRoles is the company's effective staff role policy with the source of each field.
func (s *Service) StaffRoles(ctx context.Context, tenantID uuid.UUID) (inherited.Record[employees.StaffRoles], error) {
	return effective(ctx, s, staffSpec, tenantID)
}

// EffectiveStaffRoles is the policy the employee projection decides with; the code default on any
// error, so a lookup failure never turns customers into employees.
func (s *Service) EffectiveStaffRoles(ctx context.Context, tenantID uuid.UUID) employees.StaffRoles {
	if s == nil {
		return employees.DefaultStaffRoles()
	}
	r, err := s.StaffRoles(ctx, tenantID)
	if err != nil {
		return employees.DefaultStaffRoles()
	}
	return r.Value
}

// SaveStaffRoles stores a company's (or, for the system tenant, the platform's) policy changes.
func (s *Service) SaveStaffRoles(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[employees.StaffRoles], error) {
	return save(ctx, s, staffSpec, tenantID, patch)
}

// ResetStaffRoles drops the company's override so it inherits the platform policy again.
func (s *Service) ResetStaffRoles(ctx context.Context, tenantID uuid.UUID) (inherited.Record[employees.StaffRoles], error) {
	if err := inherited.Delete(ctx, s.orm, tenantID, employees.KeyStaffRoles); err != nil {
		return inherited.Record[employees.StaffRoles]{}, err
	}
	return s.StaffRoles(ctx, tenantID)
}

// Sharing is the company's effective share-link settings.
func (s *Service) Sharing(ctx context.Context, tenantID uuid.UUID) (inherited.Record[SharingSettings], error) {
	return effective(ctx, s, sharingSpec, tenantID)
}

// SaveSharing stores a company's (or the platform's) share-link settings.
func (s *Service) SaveSharing(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[SharingSettings], error) {
	return save(ctx, s, sharingSpec, tenantID, patch)
}

// ResetSharing drops the company's share-link settings.
func (s *Service) ResetSharing(ctx context.Context, tenantID uuid.UUID) (inherited.Record[SharingSettings], error) {
	if err := inherited.Delete(ctx, s.orm, tenantID, KeySharing); err != nil {
		return inherited.Record[SharingSettings]{}, err
	}
	return s.Sharing(ctx, tenantID)
}
