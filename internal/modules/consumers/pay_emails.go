package consumers

import (
	"context"
	"fmt"
	"strings"

	sharedevents "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
)

const notificationsStream = "notifications"

// payoutPrefix starts the reference of a payroll's payout in treasury; the payroll's batch follows.
const payoutPrefix = "PAYROLL-"

// payMailer is the side of the pay e-mails these events are for.
type payMailer interface {
	Delivered(ctx context.Context, tenantID uuid.UUID, reference, status, reason string) error
	ReleaseBatch(ctx context.Context, tenantID uuid.UUID, batchRef string) (int, error)
}

// PayEmailConsumer keeps what became of the e-mails about pay (notifications.delivery.status) and lets
// the payslips of a payroll go when finance approves its payout (treasury.approval.decided).
type PayEmailConsumer struct {
	log  *zap.Logger
	svc  payMailer
	idem *sharedevents.IdempotencyStore
}

func NewPayEmailConsumer(log *zap.Logger, svc *payemails.Service, idem *sharedevents.IdempotencyStore) *PayEmailConsumer {
	return &PayEmailConsumer{log: log.Named("consumers.pay_emails"), svc: svc, idem: idem}
}

func (c *PayEmailConsumer) Start(ctx context.Context, nc *nats.Conn) error {
	if nc == nil {
		c.log.Warn("NATS not available; the e-mails about pay will not learn whether they arrived")
		return nil
	}
	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("pay-emails: jetstream init: %w", err)
	}
	ensureStream(c.log, js, notificationsStream)
	ensureStream(c.log, js, treasuryStream)
	subscribeAll(ctx, c.log, js, notificationsStream, c.idem, []subSpec{
		{"notifications.delivery.status", "erp-pay-email-status", c.handleStatus},
	})
	subscribeAll(ctx, c.log, js, treasuryStream, c.idem, []subSpec{
		{"treasury.approval.decided", "erp-pay-email-payout", c.handleDecision},
	})
	return nil
}

// handleStatus reads one delivery report. Every service hears all of them, so most are not about pay.
func (c *PayEmailConsumer) handleStatus(ctx context.Context, evt *sharedevents.Event) error {
	if str(evt.Payload, "source_service") != "erp" || str(evt.Payload, "reference_type") != payemails.ReferenceType {
		return nil
	}
	tenantID := eventTenant(evt)
	if tenantID == uuid.Nil {
		c.log.Error("delivery report without a company", zap.String("reference_id", str(evt.Payload, "reference_id")))
		return nil
	}
	return c.svc.Delivered(ctx, tenantID, str(evt.Payload, "reference_id"), str(evt.Payload, "status"), str(evt.Payload, "error"))
}

func (c *PayEmailConsumer) handleDecision(ctx context.Context, evt *sharedevents.Event) error {
	ref, ours := strings.CutPrefix(str(evt.Payload, "object_ref"), payoutPrefix)
	if !ours || str(evt.Payload, "status") != "approved" {
		return nil
	}
	tenantID := eventTenant(evt)
	if tenantID == uuid.Nil {
		c.log.Error("payout decision without a company", zap.String("object_ref", str(evt.Payload, "object_ref")))
		return nil
	}
	n, err := c.svc.ReleaseBatch(ctx, tenantID, ref)
	if err == nil && n > 0 {
		c.log.Info("payslips released by finance", zap.Stringer("tenant_id", tenantID), zap.Int("e-mails", n))
	}
	return err
}

// eventTenant is the company of an event, uuid.Nil when envelope and payload name different ones.
func eventTenant(evt *sharedevents.Event) uuid.UUID {
	id := tenantIDFromEvent(evt)
	if p := parseUUID(str(evt.Payload, "tenant_id")); p != uuid.Nil && p != id {
		return uuid.Nil
	}
	return id
}
