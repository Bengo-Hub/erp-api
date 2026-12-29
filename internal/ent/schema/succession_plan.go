package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// SuccessionCandidate is somebody who could take over a key job.
type SuccessionCandidate struct {
	EmployeeID uuid.UUID `json:"employee_id"`
	// Readiness: now | one_year | two_years.
	Readiness string `json:"readiness"`
	Note      string `json:"note,omitempty"`
}

// SuccessionPlan names a key job, how likely it is to become free, how much that would hurt and who
// could take over.
type SuccessionPlan struct {
	ent.Schema
}

func (SuccessionPlan) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.UUID("job_title_id", uuid.UUID{}).Comment("FK -> job_titles.id"),
		field.UUID("department_id", uuid.UUID{}).Optional().Nillable(),
		field.UUID("incumbent_id", uuid.UUID{}).Optional().Nillable().Comment("employee.id holding the job now"),
		field.Enum("risk").Values("low", "medium", "high").Default("medium").Comment("How likely the job becomes free"),
		field.Enum("impact").Values("low", "medium", "high").Default("medium").Comment("How much that would hurt"),
		field.JSON("candidates", []SuccessionCandidate{}).Optional(),
		field.Text("note").Optional(),
		field.Time("review_on").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (SuccessionPlan) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id"),
		index.Fields("tenant_id", "incumbent_id"),
	}
}
