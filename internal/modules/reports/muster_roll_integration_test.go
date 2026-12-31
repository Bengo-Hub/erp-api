package reports

import (
	"context"
	"slices"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// The muster roll has one column per kind of item: purchases of different people stand together, the
// employer's part shows what the employer pays, two items with similar names keep their own columns, and
// every row adds up to its net pay.
func TestIntegration_MusterRollShowsEveryItem(t *testing.T) {
	fx := newReturnsFixture(t)
	ctx := context.Background()
	d := decimal.RequireFromString
	order := 0
	line := func(slip *ent.Payslip, section, code, label, cash, taxed, employer string) {
		order++
		fx.client.PayslipLine.Create().SetTenantID(fx.tenant).SetPayslipID(slip.ID).SetSection(section).SetCode(code).
			SetLabel(label).SetCashAmount(d(cash)).SetTaxableAmount(d(taxed)).SetEmployerAmount(d(employer)).SetSortOrder(order).SaveX(ctx)
	}
	fx.octA.Update().SetGrossPay(d("50000")).SetNetPay(d("41900")).ExecX(ctx)
	line(fx.octA, "earning_cash", "basic", "Basic Pay (20 days)", "48000", "48000", "0")
	line(fx.octA, "earning_cash", "benefit", "House Allowance", "2000", "2000", "0")
	line(fx.octA, "benefit_noncash", "benefit", "Company car", "3000", "3000", "0")
	line(fx.octA, "reimbursement", "expense_claim", "Expense claim: fuel", "900", "0", "0")
	line(fx.octA, "reimbursement", "per_diem_taxable", "Per diem above the limit", "0", "150", "0")
	line(fx.octA, "deduction_before_tax", "nssf_t1", "N.S.S.F. Tier I", "540", "9000", "0")
	line(fx.octA, "relief", "personal_relief", "Personal Relief", "2400", "0", "0")
	line(fx.octA, "tax", "paye", "P.A.Y.E.", "6460", "40000", "0")
	line(fx.octA, "deduction_after_tax", "staff_purchase", "Staff purchase: PIZZA", "1200", "0", "0")
	line(fx.octA, "deduction_after_tax", "deduction", "Welfare - A", "500", "0", "0")
	line(fx.octA, "deduction_after_tax", "deduction", "Welfare A", "300", "0", "0")
	line(fx.octA, "deduction_after_tax", "sacco", "Unused", "0", "0", "0")
	line(fx.octA, "deduction_shortfall", "loan", "Staff loan (deferred to next month)", "700", "0", "0")
	line(fx.octA, "employer_contribution", "nssf_employer", "N.S.S.F. Employer", "0", "0", "1200")

	fx.octB.Update().SetGrossPay(d("30000")).SetNetPay(d("28400")).ExecX(ctx)
	line(fx.octB, "earning_cash", "basic", "Basic Pay", "30000", "30000", "0")
	line(fx.octB, "deduction_after_tax", "staff_purchase", "Staff purchase: CHIPS", "1600", "0", "0")

	rep, err := NewService(fx.client).MusterRoll(ctx, fx.tenant, fx.octF)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Staff No.", "Employee Name", "Basic Pay", "House Allowance", "Gross Pay", "Expense Claims", "N.S.S.F. Tier I",
		"P.A.Y.E.", "Total Statutory", "Staff Purchases", "Welfare - A", "Welfare A", "Total Other Ded.", "Net Pay",
		"Company car (not in cash)", "Per diem above the limit (not in cash)", "Personal Relief", "N.S.S.F. Employer",
		"Staff loan (deferred to next month)"}
	if got := rep.Headers(); !slices.Equal(got, want) {
		t.Fatalf("columns = %q\nwant %q", got, want)
	}
	if len(rep.Rows) != 2 || rep.Rows[0]["employee_name"] != "Amina Otieno" || rep.Rows[1]["employee_name"] != "Brian" {
		t.Fatalf("rows are not in name order: %v", rep.Rows)
	}
	key := map[string]string{}
	for _, c := range rep.ColumnDefs {
		if key[c.Header] != "" || slices.Contains([]string{key["Welfare - A"], key["Welfare A"]}, c.Key) {
			t.Fatalf("column %q shares its key with another", c.Header)
		}
		key[c.Header] = c.Key
	}
	amina, brian := rep.Rows[0], rep.Rows[1]
	for header, amounts := range map[string][3]string{
		"Basic Pay":                              {"48000.00", "30000.00", "78000.00"},
		"Staff Purchases":                        {"1200.00", "1600.00", "2800.00"},
		"Welfare - A":                            {"500.00", "0.00", "500.00"},
		"Welfare A":                              {"300.00", "0.00", "300.00"},
		"N.S.S.F. Employer":                      {"1200.00", "0.00", "1200.00"},
		"Total Statutory":                        {"7000.00", "0.00", "7000.00"},
		"Total Other Ded.":                       {"2000.00", "1600.00", "3600.00"},
		"Net Pay":                                {"41900.00", "28400.00", "70300.00"},
		"Per diem above the limit (not in cash)": {"150.00", "0.00", "150.00"},
	} {
		k := key[header]
		if amina[k] != amounts[0] || brian[k] != amounts[1] || rep.Totals[k] != amounts[2] {
			t.Errorf("%s = %v, %v, total %v; want %v", header, amina[k], brian[k], rep.Totals[k], amounts)
		}
	}
	for _, row := range rep.Rows {
		sum := func(headers ...string) decimal.Decimal {
			total := decimal.Zero
			for _, h := range headers {
				total = total.Add(d(row[key[h]].(string)))
			}
			return total
		}
		if net := sum("Gross Pay", "Expense Claims").Sub(sum("Total Statutory", "Total Other Ded.")); !net.Equal(sum("Net Pay")) {
			t.Errorf("%v: gross plus claims less deductions is %s, net pay says %s", row["employee_name"], net, sum("Net Pay"))
		}
	}
	if rep.Period.Label != "October 2026" {
		t.Errorf("period = %q", rep.Period.Label)
	}
}
