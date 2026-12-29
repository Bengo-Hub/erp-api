// Package payrolltest seeds the platform's payroll settings for integration tests. Only tests import
// it.
package payrolltest

import (
	"context"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

// SeedPlatform writes the KRA defaults (SHIF with its minimum) and the component catalogue under the
// platform tenant.
func SeedPlatform(ctx context.Context, t *testing.T, client *ent.Client, set *payrollsettings.Service) {
	t.Helper()
	def := payrollengine.KRADefaults()
	hundred := decimal.NewFromInt(100)
	from := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(ftype, cat string, r *payrollengine.FormulaRates, relief bool) {
		in := payrollsettings.FormulaInput{Type: ftype, Category: cat, Title: ftype + " " + cat, EffectiveFrom: &from, IsCurrent: true}
		if relief {
			in.PersonalRelief = r.PersonalRelief
		}
		for _, b := range r.Bands {
			to := b.To
			if to.Equal(payrollengine.Inf) {
				to = decimal.Zero
			}
			in.Items = append(in.Items, payrollsettings.FormulaItemInput{AmountFrom: b.From, AmountTo: to, DeductAmount: b.Amount, DeductPercentage: b.Rate.Mul(hundred)})
		}
		emp, empr := r.EmployeePercentage.Mul(hundred), r.EmployerPercentage.Mul(hundred)
		if emp.IsZero() {
			emp = hundred
		}
		in.EmployeePercentage, in.EmployerPercentage = &emp, &empr
		if r.MinimumContribution.IsPositive() {
			m := r.MinimumContribution
			in.MinimumContribution = &m
		}
		if _, err := set.UpsertFormula(ctx, set.SystemTenant(), in); err != nil {
			t.Fatalf("seed %s/%s: %v", ftype, cat, err)
		}
	}
	add("income", "primary", def.Income, true)
	add("deduction", "social_security_fund", def.NSSF, false)
	add("deduction", "shif", def.SHIF, false)
	add("deduction", "housing_levy", def.HousingLevy, false)
	if _, err := payrollsettings.EnsurePlatformCatalogue(ctx, client, set.SystemTenant()); err != nil {
		t.Fatal(err)
	}
}
