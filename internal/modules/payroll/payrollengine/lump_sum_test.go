package payrollengine

import (
	"testing"

	"github.com/shopspring/decimal"
)

// KRA's published example: service gratuity of 660,000 after 30 years.
func TestSpreadBackShares_KRAExample(t *testing.T) {
	got := SpreadBackShares(d("660000"), 30)
	want := []string{"22000", "22000", "22000", "22000", "572000"} // the fifth year: 22,000 + 550,000
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if !got[i].Equal(d(want[i])) {
			t.Errorf("year %d: got %s, want %s", i+1, got[i], want[i])
		}
	}
}

func TestSpreadBackShares_ShortService(t *testing.T) {
	for _, c := range []struct {
		years int
		want  []string
	}{
		{0, []string{"100"}},
		{1, []string{"100"}},
		{3, []string{"33.33", "33.33", "33.34"}},
	} {
		got := SpreadBackShares(d("100"), c.years)
		sum := decimal.Zero
		for i, s := range got {
			sum = sum.Add(s)
			if i >= len(c.want) || !s.Equal(d(c.want[i])) {
				t.Errorf("%d years: got %v, want %v", c.years, got, c.want)
				break
			}
		}
		if len(got) != len(c.want) || !sum.Equal(d("100")) {
			t.Errorf("%d years: %v does not add up", c.years, got)
		}
	}
	if SpreadBackShares(decimal.Zero, 4) != nil {
		t.Error("nothing to spread for a zero amount")
	}
}

func TestSpreadBackTax(t *testing.T) {
	table := kra2025Config().Income
	// A year of 100,000 a month is inside the 30% band, so a share of 60,000 costs 18,000.
	tax, err := SpreadBackTax([]decimal.Decimal{d("60000")}, []YearIncome{{Table: table, Taxable: d("1200000")}})
	if err != nil {
		t.Fatal(err)
	}
	if !tax.Equal(d("18000")) {
		t.Errorf("tax in the 30%% band: got %s, want 18000", tax)
	}
	// Pay below the taxed level uses the relief first: 20,000 a month pays no PAYE, and 12,000 more
	// in the year keeps it at zero.
	tax, err = SpreadBackTax([]decimal.Decimal{d("12000")}, []YearIncome{{Table: table, Taxable: d("240000")}})
	if err != nil {
		t.Fatal(err)
	}
	if !tax.IsZero() {
		t.Errorf("tax below the relief: got %s, want 0", tax)
	}
}

func TestNextMonthsTax(t *testing.T) {
	table := kra2025Config().Income
	one, err := NextMonthsTax(table, d("91430"), decimal.NewFromInt(1))
	if err != nil {
		t.Fatal(err)
	}
	if !one.Equal(d("19812.35")) { // the golden master's tax on the same taxable pay
		t.Errorf("one month: got %s, want 19812.35", one)
	}
	three, err := NextMonthsTax(table, d("274290"), decimal.NewFromInt(3))
	if err != nil {
		t.Fatal(err)
	}
	if !three.Equal(one.Mul(decimal.NewFromInt(3))) {
		t.Errorf("three months' notice: got %s, want three times %s", three, one)
	}
}

// A lump sum adds to gross and net pay and its tax to PAYE, without touching the statutory
// deductions or the month's taxable pay.
func TestComputeWithLumpSum(t *testing.T) {
	base, err := Compute(kra2025Config(), EmployeeInput{GrossPay: d("100000"), TaxCategory: "primary"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Compute(kra2025Config(), EmployeeInput{GrossPay: d("100000"), TaxCategory: "primary",
		LumpSum: d("200000"), LumpSumTax: d("50000")})
	if err != nil {
		t.Fatal(err)
	}
	if !res.GrossPay.Equal(d("300000")) || !res.TaxablePay.Equal(base.TaxablePay) || !res.DeductionsBeforeTax.Equal(base.DeductionsBeforeTax) {
		t.Errorf("gross %s, taxable %s, before tax %s", res.GrossPay, res.TaxablePay, res.DeductionsBeforeTax)
	}
	if !res.PAYE.Equal(base.PAYE.Add(d("50000"))) || !res.NetPay.Equal(base.NetPay.Add(d("150000"))) {
		t.Errorf("paye %s, net %s", res.PAYE, res.NetPay)
	}
	// Exempt people pay none, and a leaver with no days worked still gets the lump sum.
	res, err = Compute(kra2025Config(), EmployeeInput{GrossPay: d("40000"), UnpaidTime: d("40000"), TaxCategory: "none",
		LumpSum: d("10000"), LumpSumTax: d("3000")})
	if err != nil {
		t.Fatal(err)
	}
	if !res.LumpSumTax.IsZero() || !res.NetPay.Add(res.SHIFOrNHIF).Equal(d("10000")) {
		t.Errorf("exempt leaver: tax %s, net %s, shif %s", res.LumpSumTax, res.NetPay, res.SHIFOrNHIF)
	}
}
