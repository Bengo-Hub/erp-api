package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// TaxCard is what the ERP keeps about somebody's yearly tax deduction card (KRA's P9A) next to the
// payslips it is made of: the months from before the company ran its payroll here, and whether the
// person has filed their return. The figures of the other months stay on the payslips.
type TaxCard struct {
	ent.Schema
}

// TaxCardMonth is one month HR entered, in the columns of KRA's card. What can be worked out from these
// (total pay, chargeable pay, tax before relief) is not kept.
type TaxCardMonth struct {
	// NotPaid says that the person earned nothing from the company in this month.
	NotPaid bool `json:"not_paid,omitempty"`

	Basic           decimal.Decimal `json:"basic"`            // A: pay in cash that is taxed
	Benefits        decimal.Decimal `json:"benefits"`         // B: benefits not in cash
	Quarters        decimal.Decimal `json:"quarters"`         // C: value of housing
	Pension         decimal.Decimal `json:"pension"`          // E2: NSSF and any other retirement scheme
	HousingLevy     decimal.Decimal `json:"housing_levy"`     // F
	SHIF            decimal.Decimal `json:"shif"`             // G
	Medical         decimal.Decimal `json:"medical"`          // H: post-retirement medical fund
	Interest        decimal.Decimal `json:"interest"`         // I: interest on the loan of an own home
	InsuranceRelief decimal.Decimal `json:"insurance_relief"` // N
	PAYE            decimal.Decimal `json:"paye"`             // O
}

func (TaxCard) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}).Comment("Owning tenant"),
		field.UUID("employee_id", uuid.UUID{}).Comment("FK -> employee.id"),
		field.Int("year").Comment("Year of income"),
		field.JSON("earlier", map[int]TaxCardMonth{}).Optional().Comment("Months without a payslip in the ERP, 1 to 12"),
		field.Time("filed_at").Optional().Nillable().Comment("The person said their return is filed: no more reminders"),
		field.Int("reminded_days").Optional().Nillable().Comment("The last reminder went out this many days before the deadline"),
		field.UUID("updated_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (TaxCard) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "employee_id", "year").Unique(),
		index.Fields("tenant_id", "year"),
	}
}
