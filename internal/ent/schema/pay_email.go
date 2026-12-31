package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// PayEmail is one e-mail about pay to one person: a payslip, a payment voucher, a payment advice or the
// documents of somebody who left. It waits here until its time, and keeps what became of it, so HR can
// see who got what. Sending something again makes a new row.
type PayEmail struct {
	ent.Schema
}

func (PayEmail) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.String("kind").Comment("payslip | final_payslip | consultant_voucher | casual_payment | exit_documents | tax_card | tax_reminder"),
		field.UUID("object_id", uuid.UUID{}).Comment("The payslip, voucher, casual payment, exit or tax card it is about"),
		field.UUID("employee_id", uuid.UUID{}).Optional().Nillable().Comment("Empty for somebody without a staff record"),
		field.Time("period").Comment("First day of the month it belongs to"),
		field.String("recipient_name").Optional(),
		field.String("email").Optional(),
		field.String("subject").Optional(),
		field.Text("message").Optional().Comment("Written for this e-mail; empty takes the company's wording"),
		field.String("status").Default("scheduled").
			Comment("scheduled | sending | sent | failed | skipped | bounced | cancelled | handed_over"),
		field.String("reason").Optional().Comment("Why it was not sent"),
		field.String("trigger").Default("manual").Comment("manual | automatic"),
		field.Time("scheduled_at").Default(time.Now),
		field.Time("sent_at").Optional().Nillable(),
		field.Int("attempts").Default(0),
		field.UUID("created_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (PayEmail) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "period"),
		index.Fields("tenant_id", "kind", "object_id"),
		// The sender looks for what is due.
		index.Fields("status", "scheduled_at"),
	}
}
