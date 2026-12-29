package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// GrievanceEvent is one step in a grievance's history.
type GrievanceEvent struct {
	At     time.Time  `json:"at"`
	UserID *uuid.UUID `json:"user_id,omitempty"`
	Kind   string     `json:"kind"` // raised | assigned | status | note | outcome | appeal
	Text   string     `json:"text,omitempty"`
	// Shared marks a step the person who raised the grievance can read; the rest is HR's own.
	Shared bool `json:"shared,omitempty"`
}

// Grievance is a complaint a member of staff raises about work, pay, a colleague or a manager
// (Employment Act s.12). It is readable by the person who raised it, by whoever holds the grievance
// permission and by its handler, never by the person it is about.
type Grievance struct {
	ent.Schema
}

func (Grievance) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.String("reference").NotEmpty().Comment("Number people quote, from the document sequence"),
		field.UUID("raised_by", uuid.UUID{}).Optional().Nillable().Comment("employee.id; empty when raised anonymously"),
		field.Bool("anonymous").Default(false),
		field.String("category").Default("other").Comment("pay, workload, harassment, discrimination, safety, management, colleague, other"),
		field.String("subject").NotEmpty(),
		field.Text("details").Optional(),
		field.UUID("about_employee_id", uuid.UUID{}).Optional().Nillable().Comment("Person named; may never read it"),
		field.UUID("handler_employee_id", uuid.UUID{}).Optional().Nillable(),
		field.Enum("status").Values("new", "in_review", "resolved", "appealed", "closed", "withdrawn").Default("new"),
		field.Time("due_date").Optional().Nillable().Comment("Answer promised by"),
		field.Text("outcome").Optional().Comment("Answer given to the person who raised it"),
		field.Time("resolved_at").Optional().Nillable(),
		field.JSON("log", []GrievanceEvent{}).Optional(),
		field.UUID("disciplinary_id", uuid.UUID{}).Optional().Nillable().Comment("Disciplinary record opened from it"),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (Grievance) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "reference").Unique(),
		index.Fields("tenant_id", "status", "due_date"),
		index.Fields("tenant_id", "raised_by"),
		index.Fields("tenant_id", "handler_employee_id"),
	}
}
