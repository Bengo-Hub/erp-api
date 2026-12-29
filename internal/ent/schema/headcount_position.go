package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// HeadcountPosition is one line of a year's staffing plan: how many people a department may have in
// a job title at a branch, from which month, at what monthly cost. The people actually in the job
// are counted from hr_details, open vacancies from job_postings; neither is stored here.
type HeadcountPosition struct {
	ent.Schema
}

func (HeadcountPosition) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.Int("year"),
		field.UUID("department_id", uuid.UUID{}).Optional().Nillable(),
		field.UUID("job_title_id", uuid.UUID{}).Comment("FK -> job_titles.id"),
		field.UUID("outlet_id", uuid.UUID{}).Optional().Nillable().Comment("Branch; empty covers every branch"),
		field.String("employment_type").Optional(),
		field.Int("planned").Default(1).NonNegative(),
		moneyField("monthly_cost"), // per person, employer levies included
		field.Int("start_month").Default(1).Min(1).Max(12),
		field.Enum("status").Values("draft", "approved", "frozen").Default("draft"),
		field.String("note").Optional(),
		field.UUID("approved_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("approved_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (HeadcountPosition) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "year"),
		index.Fields("tenant_id", "year", "job_title_id"),
	}
}
