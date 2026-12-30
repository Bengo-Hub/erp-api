package payroll

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

// One run pays everybody: staff, casual workers and consultants. They differ in what the law takes
// from their pay. Staff have the statutory deductions. Casual workers get their full pay and
// consultants have withholding tax, unless HR switches a statutory item on for one of them (or off
// for a member of staff) on the person's own page.

// Pay types, stored on each payslip.
const (
	PayTypeStaff      = "staff"
	PayTypeCasual     = "casual"
	PayTypeConsultant = "consultant"
)

// CodeWithholdingTax is the payslip line of the tax withheld from a consultant.
const CodeWithholdingTax = "wht"

// payTypeOf is how somebody with this employment type is paid.
func payTypeOf(employmentType string) string {
	switch employmentType {
	case PayTypeCasual, PayTypeConsultant:
		return employmentType
	}
	return PayTypeStaff
}

// EmploymentTypes are the employment types a run can be limited to. Staff without a type count as
// permanent.
var EmploymentTypes = []string{"permanent", "contract", "intern", PayTypeCasual, PayTypeConsultant}

// CheckEmploymentType turns a filter from a form into an employment type; "" means everybody.
func CheckEmploymentType(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || v == "all" {
		return "", nil
	}
	for _, t := range EmploymentTypes {
		if v == t {
			return v, nil
		}
	}
	return "", fmt.Errorf("employment_type must be one of %s, or empty for everybody", strings.Join(EmploymentTypes, ", "))
}

func ofType(filter, employmentType string) bool {
	if employmentType == "" {
		employmentType = "permanent"
	}
	return filter == "" || filter == employmentType
}

// settleItems turns a person's rows into the ones the month uses: rows that are switched off go, an
// item everybody gets is added unless a row of the person takes its place, and rows on a statutory
// item become the person's own switches.
func (in *runInputs) settleItems(e *ent.Employee, everyone []payrollsettings.ResolvedComponent, period time.Time) {
	var kept []*ent.EmployeeBenefit
	own := map[uuid.UUID]bool{}
	for _, b := range in.benefits[e.ID] {
		if b.ComponentID != nil {
			covers := payrollsettings.Replaces(b, period)
			if covers {
				own[*b.ComponentID] = true
			}
			if item := in.components[*b.ComponentID].StatutoryToggle; item != "" {
				if covers {
					if in.statutory[e.ID] == nil {
						in.statutory[e.ID] = map[string]bool{}
					}
					in.statutory[e.ID][item] = b.IsActive
				}
				continue
			}
		}
		if b.IsActive {
			kept = append(kept, b)
		}
	}
	for _, rc := range everyone {
		if !own[rc.Component.ID] {
			kept = append(kept, payrollsettings.CompanyRow(e.TenantID, e.ID, rc))
		}
	}
	in.benefits[e.ID] = kept
}

// statutoryItems are the engine components a person can have on or off.
var statutoryItems = []string{payrollengine.CompPAYE, payrollengine.CompNSSF, payrollengine.CompSHIF,
	payrollengine.CompNHIF, payrollengine.CompHousingLevy, payrollengine.CompNITA}

// configFor is the run's configuration for one person. What the company switched off stays off.
func (in *runInputs) configFor(cfg payrollengine.Config, empID uuid.UUID, payType string) payrollengine.Config {
	own := in.statutory[empID]
	if payType == PayTypeStaff && len(own) == 0 {
		return cfg
	}
	off := make(map[string]bool, len(statutoryItems))
	for k, v := range cfg.Disabled {
		off[k] = v
	}
	for _, item := range statutoryItems {
		word := item
		if item == payrollengine.CompNHIF {
			word = payrollengine.CompSHIF // one switch for the health contribution, whatever its name
		}
		on, said := own[word]
		if !said {
			on = payType == PayTypeStaff
		}
		off[item] = off[item] || !on
	}
	cfg.Disabled = off
	if payType == PayTypeConsultant {
		cfg.FBT = nil // fringe benefit tax is about loans to employees
	}
	return cfg
}

// applyWithholdingTax takes the withholding tax from a consultant's fees, before anything else.
func applyWithholdingTax(rates WHTRates, e *ent.Employee, in *payrollengine.EmployeeInput, items *EmployeeItemized) {
	resident := !strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.ResidentialStatus)), "non")
	rate := rates.fraction(resident)
	fees := in.GrossPay.Add(in.TaxableAllowances).Sub(in.UnpaidTime)
	tax := fees.Mul(rate).Round(2)
	if !tax.IsPositive() {
		return
	}
	items.OtherDeductions = append(items.OtherDeductions, DeductionLine{Code: CodeWithholdingTax,
		Label: fmt.Sprintf("Withholding Tax (%s%%)", rate.Mul(decimal.NewFromInt(100))),
		Phase: payrollengine.PhaseAfterTax, Amount: tax, Index: len(in.OtherDeductions)})
	in.OtherDeductions = append(in.OtherDeductions, payrollengine.Deduction{Phase: payrollengine.PhaseAfterTax, Amount: tax, ByLaw: true})
}

// loanLabel names a loan on the payslip by its type.
func (in *runInputs) loanLabel(l *ent.EmployeeLoan) string {
	if l.LoanTypeID != nil && in.loanTypes[*l.LoanTypeID] != "" {
		return in.loanTypes[*l.LoanTypeID]
	}
	return "Loan"
}
