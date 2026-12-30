package employees

import (
	"errors"
	"fmt"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeyOfficerPay is the AppSetting with how a company treats its directors and shareholders: how
// they are paid and which staff rules they follow.
const KeyOfficerPay = "officer_remuneration"

// OfficerPaySpec layers that setting: the platform default, then what the company changed.
var OfficerPaySpec = inherited.Spec[OfficerPay]{Key: KeyOfficerPay, Default: DefaultOfficerPay, Validate: OfficerPay.Validate}

// metaWorksAsStaff marks a director or shareholder who is also employed here, so the staff rules
// apply to them whatever the company decided for directors.
const metaWorksAsStaff = "works_as_staff"

// metaPaidThroughPayroll is HR's own word on whether a director or shareholder is on the payroll:
// PayrollYes or PayrollNo. Without it the facts decide (OfficerOnPayroll).
const metaPaidThroughPayroll = "paid_through_payroll"

// The choices for a director or shareholder.
const (
	PayrollYes = "yes" // on the payroll run
	PayrollNo  = "no"  // paid another way, by dividends for example
)

// ErrPaidThroughPayroll refuses an unknown choice.
var ErrPaidThroughPayroll = errors.New("paid_through_payroll must be yes, no or empty")

// OfficerOnPayroll reports whether somebody belongs on the payroll run. Staff always do. A director or
// shareholder does when HR says so; without HR's word, when they also work here as staff or have a
// salary. The others are paid outside payroll (dividends) and are not missing from the run.
func OfficerOnPayroll(e *ent.Employee, hasSalary bool) bool {
	if !e.IsDirector && !e.IsShareholder {
		return true
	}
	switch e.Metadata[metaPaidThroughPayroll] {
	case PayrollYes:
		return true
	case PayrollNo:
		return false
	}
	return hasSalary || e.Metadata[metaWorksAsStaff] == "true"
}

// UnderStaffRules is the condition for the people a staff rule applies to: everyone, except
// directors and shareholders who do not also work here as staff. toOfficers is the company's choice
// to apply the rule to directors and shareholders as well.
func UnderStaffRules(toOfficers bool) predicate.Employee {
	return func(s *entsql.Selector) {
		if toOfficers {
			return
		}
		s.Where(entsql.ExprP(fmt.Sprintf("(NOT (%s OR %s) OR COALESCE(%s->>'%s', '') = 'true')",
			s.C(employee.FieldIsDirector), s.C(employee.FieldIsShareholder), s.C(employee.FieldMetadata), metaWorksAsStaff)))
	}
}
