package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
)

// ExitAnswer is one question of the exit interview with what the leaver said.
type ExitAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// ExitInterview is the talk HR has with a leaver.
type ExitInterview struct {
	HeldOn  string       `json:"held_on,omitempty"` // YYYY-MM-DD
	HeldBy  *uuid.UUID   `json:"held_by,omitempty"` // employee.id
	Answers []ExitAnswer `json:"answers,omitempty"`
	Note    string       `json:"note,omitempty"`
}

// EmployeeExit is a person leaving the company: the kind of exit, the notice, the last working day,
// the final pay HR confirmed and the exit interview. The person stays on staff until the last
// working day has passed; a daily job then sets employees.terminated.
type EmployeeExit struct {
	ent.Schema
}

func (EmployeeExit) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.UUID("employee_id", uuid.UUID{}).Comment("FK -> employee.id"),
		field.String("kind").NotEmpty().Comment("finalpay.Kinds: resignation, termination, dismissal, redundancy, ..."),
		field.Enum("status").Values("requested", "open", "closed", "cancelled").Default("open").
			Comment("requested: the person resigned in self-service and HR has not accepted the last day yet"),
		field.Time("notice_date").Optional().Nillable().Comment("When notice was given; empty without notice"),
		field.Time("last_working_day").Comment("Last day employed, inclusive"),
		field.Text("reason").Optional(),
		// FinalPay is the statement payroll pays from once confirmed (finalpay.Statement).
		field.JSON("final_pay", &finalpay.Statement{}).Optional(),
		field.UUID("final_payslip_id", uuid.UUID{}).Optional().Nillable().
			Comment("Payslip that carries the confirmed final pay, set by the payroll run"),
		field.JSON("interview", &ExitInterview{}).Optional(),
		field.String("cancel_reason").Optional().Comment("Why the exit was cancelled or the resignation declined"),
		field.Bool("requested_by_employee").Default(false).Comment("The person resigned in self-service"),
		field.UUID("created_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("closed_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (EmployeeExit) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "status"),
		index.Fields("tenant_id", "employee_id"),
		// The daily job and the payroll run look exits up by their last day.
		index.Fields("tenant_id", "last_working_day"),
		// One exit in progress per person.
		index.Fields("employee_id").Unique().StorageKey("employeeexit_one_open").
			Annotations(entsql.IndexWhere("status = 'open'")),
	}
}
