package staffsync

import (
	"context"
	"errors"
	"time"

	sharedevents "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

// firstSyncTimeout covers one company's outlets, member list and employee rows.
const firstSyncTimeout = 2 * time.Minute

// FirstSync fills ERP for a company that has no employee record yet. A company with any is left
// alone: from then on each login change arrives as its own event, and HR can run the sync by hand.
// entitled is asked only when there is something to do.
func (s *Service) FirstSync(ctx context.Context, tenantID uuid.UUID, slug string, entitled func(context.Context, uuid.UUID) bool) (bool, error) {
	has, err := s.employees.HasAny(ctx, tenantID)
	if err != nil || has || !entitled(ctx, tenantID) {
		return false, err
	}
	if slug != "" {
		if err := s.shadows.EnsureTenantSlug(ctx, tenantID, slug); err != nil {
			return false, err
		}
	}
	res, err := s.Company(ctx, tenantID)
	if errors.Is(err, ErrNotConfigured) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.log.Info("first staff sync of a company new to ERP", zap.String("tenant_id", tenantID.String()), zap.Int("outlets", res.Outlets),
		zap.Int("created", res.Created), zap.Int("skipped", res.Skipped), zap.Int("failed", res.Failed))
	return true, nil
}

// SubscribePlanChanges runs the first sync when subscriptions-api announces a change of a company's
// plan. A core queue subscription is enough: an event lost while this service restarts leaves the
// company with the "Bring in staff from logins" button, which does the same.
func (s *Service) SubscribePlanChanges(ctx context.Context, conn *nats.Conn, entitled func(context.Context, uuid.UUID) bool) error {
	_, err := sharedevents.QueueSubscribe(s.log, conn, "tenant.subscription.updated", "erp-first-staff-sync", func(msg *nats.Msg) {
		evt, err := sharedevents.FromJSON(msg.Data)
		if err != nil {
			return
		}
		tenantID := evt.TenantID
		if tenantID == uuid.Nil {
			raw, _ := evt.Payload["tenant_id"].(string)
			tenantID, _ = uuid.Parse(raw)
		}
		slug, _ := evt.Payload["tenant_slug"].(string)
		if tenantID == uuid.Nil {
			return
		}
		run, cancel := context.WithTimeout(ctx, firstSyncTimeout)
		defer cancel()
		if _, err := s.FirstSync(run, tenantID, slug, entitled); err != nil {
			s.log.Warn("first staff sync failed; HR can run it from the employee list",
				zap.String("tenant_id", tenantID.String()), zap.Error(err))
		}
	})
	return err
}
