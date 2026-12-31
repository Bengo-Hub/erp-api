package payroll

import (
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// TestBuildPayslipBreakdownWithLines: when lines exist they drive the rows, and what does not change
// net pay (benefits in kind, relief, the employer's part, what was not deducted) stands in lists of its
// own; with no lines it falls back to the aggregate "Gross Pay" + 4 statutory rows.
func TestBuildPayslipBreakdownWithLines(t *testing.T) {
	ps := &ent.Payslip{
		GrossPay: dec("76000"), NetPay: dec("52985.40"), Paye: dec("16687.10"),
		ShifOrNhifContribution: dec("2227.50"), HousingLevy: dec("0"),
		NssfEmployeeTier1: dec("480"), NssfEmployeeTier2: dec("1680"),
	}

	// Fallback (no lines): single Gross Pay earning row.
	agg := BuildPayslipBreakdownWithLines(ps, nil)
	if len(agg.Earnings) != 1 || agg.Earnings[0].Label != "Gross Pay" {
		t.Fatalf("fallback earnings = %+v, want single Gross Pay", agg.Earnings)
	}

	// With lines: one row per item, and each kind of item in the list it belongs to.
	lines := []*ent.PayslipLine{
		{Section: secEarningCash, Code: "basic", Label: "Basic Pay", CashAmount: dec("70000")},
		{Section: secEarningCash, Label: "House Allowance", CashAmount: dec("6000")},
		{Section: secBenefitNonCash, Label: "Company house", CashAmount: dec("5000")},
		{Section: secReimbursement, Label: "Expense claim", CashAmount: dec("900")},
		{Section: secReimbursement, Label: "Per diem above the limit", TaxableAmount: dec("300")},
		{Section: secBeforeTax, Label: "N.S.S.F. Tier I", CashAmount: dec("480")},
		{Section: secBeforeTax, Label: "N.S.S.F. Tier II", CashAmount: dec("1680")},
		{Section: secBeforeTax, Label: "S.H.I.F.", CashAmount: dec("2227.50")},
		{Section: secRelief, Label: "Personal Relief", CashAmount: dec("2400")},
		{Section: secTax, Label: "P.A.Y.E.", CashAmount: dec("16687.10")},
		{Section: secTax, Label: "P.A.Y.E. on final pay"}, // stored for the return, nothing to pay
		{Section: secAfterPaye, Label: "Loan", CashAmount: dec("2840")},
		{Section: secShortfall, Label: "Welfare (not deducted)", CashAmount: dec("500")},
		{Section: secEmployer, Label: "N.S.S.F. Employer", EmployerAmount: dec("2160")},
	}
	b := BuildPayslipBreakdownWithLines(ps, lines)
	show := func(items []AmountItem) string {
		var parts []string
		for _, i := range items {
			parts = append(parts, i.Label+" "+i.Amount.String())
		}
		return strings.Join(parts, "; ")
	}
	for name, c := range map[string]struct{ got, want string }{
		"earnings":     {show(b.Earnings), "Basic Pay 70000; House Allowance 6000; Expense claim 900"},
		"deductions":   {show(b.Deductions), "N.S.S.F. Tier I 480; N.S.S.F. Tier II 1680; S.H.I.F. 2227.5; P.A.Y.E. 16687.1; Loan 2840"},
		"benefits":     {show(b.Benefits), "Company house 5000; Per diem above the limit 300"},
		"relief":       {show(b.Relief), "Personal Relief 2400"},
		"employer":     {show(b.Employer), "N.S.S.F. Employer 2160"},
		"not deducted": {show(b.NotDeducted), "Welfare (not deducted) 500"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %s\nwant %s", name, c.got, c.want)
		}
	}
	sum := func(items []AmountItem) decimal.Decimal {
		total := decimal.Zero
		for _, i := range items {
			total = total.Add(i.Amount)
		}
		return total
	}
	if !b.BasicSalary.Equal(dec("70000")) || !b.TotalEarnings.Equal(sum(b.Earnings)) || !b.TotalDeductions.Equal(sum(b.Deductions)) ||
		!b.OtherDeductions.Equal(dec("2840")) || !b.TotalEarnings.Sub(b.TotalDeductions).Equal(b.NetPay) {
		t.Errorf("totals do not agree with the rows: %+v", b)
	}
}

// A non-taxable claim repaid with net pay is listed with the earnings, and the totals still
// reconcile: total earnings - total deductions = net pay.
func TestBuildPayslipBreakdownWithReimbursement(t *testing.T) {
	ps := &ent.Payslip{GrossPay: dec("50000"), NetPay: dec("41900"), Paye: dec("8000"),
		ShifOrNhifContribution: dec("1000")}
	lines := []*ent.PayslipLine{
		{Section: "earning_cash", Label: "Basic Pay", CashAmount: dec("50000")},
		{Section: secReimbursement, Label: "Expense claim (reimbursement)", CashAmount: dec("900")},
		{Section: "deduction_before_tax", Label: "S.H.I.F.", CashAmount: dec("1000")},
		{Section: "tax", Label: "P.A.Y.E.", CashAmount: dec("8000")},
	}
	b := BuildPayslipBreakdownWithLines(ps, lines)
	if len(b.Earnings) != 2 {
		t.Fatalf("earnings = %+v, want Basic Pay and the claim", b.Earnings)
	}
	if !b.TotalEarnings.Equal(dec("50900")) || !b.TotalDeductions.Equal(dec("9000")) || !b.OtherDeductions.IsZero() {
		t.Fatalf("totals = earnings %s deductions %s other %s, want 50900 / 9000 / 0",
			b.TotalEarnings, b.TotalDeductions, b.OtherDeductions)
	}
	if !b.TotalEarnings.Sub(b.TotalDeductions).Equal(b.NetPay) {
		t.Fatalf("earnings - deductions != net")
	}
}
