// Package defaults seeds the shared HR settings (job groups, leave types, the appraisal template and
// sample goals) on the platform tenant. Every company inherits them, so a company gets no copies. Each
// Ensure method adds nothing when rows exist, so cmd/seed-defaults runs them on every release.
package defaults

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// Service seeds the shared settings.
type Service struct{ orm *ent.Client }

// NewService builds the Service.
func NewService(orm *ent.Client) *Service { return &Service{orm: orm} }

// EnsurePlatform seeds the shared settings on the platform tenant, once each: a kind the
// platform already holds rows of is left as it is.
func (s *Service) EnsurePlatform(ctx context.Context, tenantID uuid.UUID) error {
	if tenantID == uuid.Nil {
		return fmt.Errorf("defaults: empty platform tenant id")
	}
	if err := s.EnsureJobGroups(ctx, tenantID); err != nil {
		return fmt.Errorf("defaults: job groups: %w", err)
	}
	if err := s.EnsureLeaveCategories(ctx, tenantID); err != nil {
		return fmt.Errorf("defaults: leave categories: %w", err)
	}
	if err := s.EnsureAppraisalTemplate(ctx, tenantID); err != nil {
		return fmt.Errorf("defaults: appraisal template: %w", err)
	}
	if err := s.EnsureGoalLibrary(ctx, tenantID); err != nil {
		return fmt.Errorf("defaults: goal library: %w", err)
	}
	return s.revisePlatform(ctx, tenantID)
}
