package consumers

import (
	"context"
	"fmt"
	"time"

	"github.com/Bengo-Hub/httpware/geo"
	sharedevents "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

const posStream = "pos"

// TillShiftConsumer keeps attendance in step with the till: a shift started on the POS clocks the
// person in when they have not clocked in yet, a shift they end clocks them out
// (attendance.Service.RecordTillShift). Companies whose plan has no ERP are left out.
type TillShiftConsumer struct {
	log        *zap.Logger
	attendance *attendance.Service
	employees  *employees.Service
	idem       *sharedevents.IdempotencyStore
	// Entitled reports whether the tenant's plan includes the erp service (nil: every tenant).
	Entitled func(ctx context.Context, tenantID uuid.UUID) bool
}

func NewTillShiftConsumer(log *zap.Logger, att *attendance.Service, emps *employees.Service, idem *sharedevents.IdempotencyStore) *TillShiftConsumer {
	return &TillShiftConsumer{log: log.Named("consumers.till_shifts"), attendance: att, employees: emps, idem: idem}
}

// Start registers durable subscriptions to pos-api's shift events.
func (c *TillShiftConsumer) Start(ctx context.Context, nc *nats.Conn) error {
	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("till-shifts: jetstream init: %w", err)
	}
	ensureStream(c.log, js, posStream)
	subscribeAll(ctx, c.log, js, posStream, c.idem, []subSpec{
		{"pos.shift.opened", "erp-pos-shift-opened", c.shift(false)},
		{"pos.shift.closed", "erp-pos-shift-closed", c.shift(true)},
	})
	return nil
}

// tillPlace reads where the shift was started or ended: own_till, and location when the browser gave
// one. An event without either was not made at work as far as anybody can tell.
func tillPlace(payload map[string]any) attendance.TillPlace {
	place := attendance.TillPlace{}
	place.OwnTill, _ = payload["own_till"].(bool)
	loc, ok := payload["location"].(map[string]any)
	if !ok {
		return place
	}
	lat, okLat := loc["lat"].(float64)
	lng, okLng := loc["lng"].(float64)
	if okLat && okLng {
		place.Location = &geo.Point{Lat: lat, Lng: lng}
		place.AccuracyM, _ = loc["accuracy_m"].(float64)
	}
	return place
}

func (c *TillShiftConsumer) shift(ended bool) func(context.Context, *sharedevents.Event) error {
	return func(ctx context.Context, evt *sharedevents.Event) error {
		tenantID, userID := tenantIDFromEvent(evt), parseUUID(str(evt.Payload, "user_id"))
		at, err := time.Parse(time.RFC3339Nano, str(evt.Payload, "at"))
		if tenantID == uuid.Nil || userID == uuid.Nil || err != nil {
			c.log.Warn("till shift event without company, person or time skipped", zap.String("event_id", evt.ID.String()))
			return nil
		}
		if c.Entitled != nil && !c.Entitled(ctx, tenantID) {
			return nil
		}
		emp, err := c.employees.OfAuthUser(ctx, tenantID, userID)
		if err != nil || emp == nil {
			return err // nil: someone who is not on the staff list
		}
		outcome, err := c.attendance.RecordTillShift(ctx, attendance.TillShift{Employee: emp, Ended: ended, At: at,
			Outlet: str(evt.Payload, "outlet_name"), Place: tillPlace(evt.Payload)})
		if err != nil {
			return err
		}
		c.log.Info("till shift applied to attendance", zap.String("tenant_id", tenantID.String()),
			zap.String("employee_id", emp.ID.String()), zap.Bool("ended", ended), zap.String("outcome", outcome))
		return nil
	}
}
