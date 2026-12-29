package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// ExitClearance is one point of an exit's clearance list (laptop returned, stock handed over). The
// list is copied from the company's checklist when the exit opens. Something not returned is
// charged with a normal loss and damage record, which payroll recovers.
type ExitClearance struct {
	ent.Schema
}

func (ExitClearance) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.UUID("exit_id", uuid.UUID{}).Comment("FK -> employee_exits.id"),
		field.String("area").Default("HR").Comment("Department responsible, as the company names it"),
		field.String("title").NotEmpty(),
		field.Int("position").Default(0),
		field.UUID("responsible_employee_id", uuid.UUID{}).Optional().Nillable(),
		field.Enum("status").Values("pending", "cleared", "not_needed").Default("pending"),
		field.String("note").Optional(),
		field.UUID("loss_damage_id", uuid.UUID{}).Optional().Nillable().Comment("Charge raised for this point"),
		field.UUID("done_by", uuid.UUID{}).Optional().Nillable().Comment("User who cleared it"),
		field.Time("done_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (ExitClearance) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "exit_id"),
		index.Fields("tenant_id", "responsible_employee_id", "status"),
	}
}
