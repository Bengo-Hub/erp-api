package consumers

import (
	"context"
	"testing"

	sharedevents "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

type payMailLog []string

func (l *payMailLog) Delivered(_ context.Context, tenant uuid.UUID, reference, status, reason string) error {
	*l = append(*l, tenant.String()+" "+reference+" "+status+" "+reason)
	return nil
}

func (l *payMailLog) ReleaseBatch(_ context.Context, tenant uuid.UUID, batch string) (int, error) {
	*l = append(*l, tenant.String()+" batch "+batch)
	return 1, nil
}

// Every service hears every delivery report and every decision of finance: only the ones about our
// e-mails and about a payroll's payout may do something.
func TestPayEmailEvents(t *testing.T) {
	tenant, other := uuid.New(), uuid.New()
	id := tenant.String()
	report := func(change map[string]any) map[string]any {
		p := map[string]any{"tenant_id": id, "source_service": "erp", "reference_type": "pay_email", "reference_id": "ref", "status": "bounced", "error": "full"}
		for k, v := range change {
			p[k] = v
		}
		return p
	}
	decision := func(change map[string]any) map[string]any {
		p := map[string]any{"tenant_id": id, "module": "payout", "object_ref": "PAYROLL-run-1", "status": "approved"}
		for k, v := range change {
			p[k] = v
		}
		return p
	}
	for name, c := range map[string]struct {
		decided bool
		payload map[string]any
		want    string
	}{
		"our e-mail":                 {false, report(nil), id + " ref bounced full"},
		"another service":            {false, report(map[string]any{"source_service": "pos"}), ""},
		"another kind of ERP mail":   {false, report(map[string]any{"reference_type": ""}), ""},
		"two companies in one event": {false, report(map[string]any{"tenant_id": other.String()}), ""},
		"payout approved":            {true, decision(nil), id + " batch run-1"},
		"payout refused":             {true, decision(map[string]any{"status": "rejected"}), ""},
		"an expense":                 {true, decision(map[string]any{"object_ref": "EXP-261230-000001"}), ""},
		"payout of another company":  {true, decision(map[string]any{"tenant_id": other.String()}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got payMailLog
			consumer := &PayEmailConsumer{log: zap.NewNop(), svc: &got}
			handle := consumer.handleStatus
			if c.decided {
				handle = consumer.handleDecision
			}
			if err := handle(context.Background(), &sharedevents.Event{TenantID: tenant, Payload: c.payload}); err != nil {
				t.Fatal(err)
			}
			if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || got[0] != c.want) {
				t.Errorf("did %q, want %q", got, c.want)
			}
		})
	}
}
