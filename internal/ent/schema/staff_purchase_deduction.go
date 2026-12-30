package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// StaffPurchaseDeduction is something an employee took on credit and pays from the salary: goods or a
// meal sold at the till (on credit or layaway), or a purchase HR wrote down by hand. It is kept apart
// from salary advances and loans, and carries the till's reference with a key that stops the sync
// from creating it twice. Payroll recovers it after PAYE like other recoverables (the installment, or
// what is left when that is less), and erp.staff_purchase.recovered tells the till to pay down its
// balance.
type StaffPurchaseDeduction struct {
	ent.Schema
}

func (StaffPurchaseDeduction) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.UUID("employee_id", uuid.UUID{}).Comment("FK -> employee.id (resolved from the auth user id)"),

		field.Enum("origin").Values("layaway", "credit_sale", "manual").
			Comment("Where it comes from: a layaway or credit sale at the till, or written down by HR"),
		field.String("pos_reference").Optional().
			Comment("POS layaway_plan.id or pos_order.id (display/trace)"),
		field.String("source_key").NotEmpty().
			Comment("Idempotency key, e.g. pos:layaway:<id> or manual:<id>; unique per tenant"),
		field.String("description").Optional().Comment("What was bought, shown on the payslip"),
		field.Time("purchased_on").Optional().Nillable().Comment("Day of the purchase"),
		field.Time("recover_from").Optional().Nillable().
			Comment("First payroll month that takes it; empty = the month of the purchase"),

		moneyField("principal"),          // amount owed (pushed from POS)
		moneyField("amount_recovered"),   // running total recovered via payroll (starts 0)
		moneyField("installment_amount"), // per-period deduction
		field.Int("installments_total").Optional().
			Comment("Informational cap on the number of payroll periods"),

		field.Enum("status").Values("active", "settled", "cancelled").Default("active"),
		field.Bool("is_active").Default(true).
			Comment("Engine filter parity with loans/advances; false once settled/cancelled"),

		field.String("last_settled_batch").Optional().
			Comment("Last payroll batch_ref that recovered against this (audit)"),

		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (StaffPurchaseDeduction) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id"),
		index.Fields("employee_id", "is_active"),
		index.Fields("tenant_id", "source_key").Unique(),
	}
}
