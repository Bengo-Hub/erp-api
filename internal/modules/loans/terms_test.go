package loans

import (
	"testing"

	"github.com/shopspring/decimal"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func TestPlan(t *testing.T) {
	for _, c := range []struct {
		name               string
		terms              Terms
		installment, total string
	}{
		{"no interest", Terms{Principal: d("12000"), Installments: 12}, "1000", "0"},
		{"a rate without a method charges nothing", Terms{Principal: d("7028"), Rate: d("5"), Installments: 1}, "7028", "0"},
		{"one charge", Terms{Principal: d("5000"), Rate: d("5"), Method: MethodFlat, Period: PeriodOnce, Installments: 1}, "5250", "250"},
		{"flat a year", Terms{Principal: d("12000"), Rate: d("10"), Method: MethodFlat, Period: PeriodYear, Installments: 6}, "2100", "600"},
		{"flat a month", Terms{Principal: d("10000"), Rate: d("2"), Method: MethodFlat, Period: PeriodMonth, Installments: 5}, "2200", "1000"},
		{"reducing", Terms{Principal: d("100000"), Rate: d("12"), Method: MethodReducing, Period: PeriodYear, Installments: 12}, "8884.88", "6618.53"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := c.terms.Plan()
			if err != nil {
				t.Fatal(err)
			}
			if !p.Installment.Equal(d(c.installment)) {
				t.Errorf("installment %s, want %s", p.Installment, c.installment)
			}
			if p.TotalInterest.Sub(d(c.total)).Abs().GreaterThan(d("0.05")) {
				t.Errorf("interest %s, want %s", p.TotalInterest, c.total)
			}
			principal, paid := decimal.Zero, decimal.Zero
			for _, r := range p.Rows {
				principal, paid = principal.Add(r.Principal), paid.Add(r.Payment)
				if r.Payment.GreaterThan(p.Installment) {
					t.Errorf("month %d pays %s, more than the installment %s", r.Number, r.Payment, p.Installment)
				}
			}
			if !principal.Equal(c.terms.Principal) || !paid.Equal(p.TotalToRepay) {
				t.Errorf("the rows repay %s of %s and pay %s of %s", principal, c.terms.Principal, paid, p.TotalToRepay)
			}
			if last := p.Rows[len(p.Rows)-1]; !last.Balance.IsZero() {
				t.Errorf("the last month leaves %s", last.Balance)
			}
		})
	}
}

// HR may agree another installment than the worked out one: the loan then runs for as long as it takes.
func TestPlanWithAChosenInstallment(t *testing.T) {
	flat := Terms{Principal: d("100"), Rate: d("5"), Method: MethodFlat, Period: PeriodMonth, Installments: 10}
	p, err := flat.PlanWith(d("40"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rows) != 4 || !p.TotalToRepay.Equal(d("150")) || !p.Rows[3].Balance.IsZero() {
		t.Errorf("flat: %d months, %s in all, rows %+v", len(p.Rows), p.TotalToRepay, p.Rows)
	}
	free := Terms{Principal: d("65000"), Installments: 12}
	if p, err = free.PlanWith(d("5000")); err != nil || len(p.Rows) != 13 {
		t.Errorf("65000 at 5000 a month takes 13 months, got %d (%v)", len(p.Rows), err)
	}
	costly := Terms{Principal: d("100000"), Rate: d("24"), Method: MethodReducing, Period: PeriodYear, Installments: 12}
	if _, err = costly.PlanWith(d("2000")); err == nil {
		t.Error("an installment that only covers the interest never repays the loan")
	}
	if _, err = free.PlanWith(d("1")); err == nil {
		t.Error("a loan cannot run for thousands of months")
	}
}

func TestPlanRefuses(t *testing.T) {
	for name, terms := range map[string]Terms{
		"no amount":         {Installments: 3},
		"unknown method":    {Principal: d("100"), Method: "compound"},
		"unknown period":    {Principal: d("100"), Method: MethodFlat, Period: "week"},
		"rate over 100":     {Principal: d("100"), Method: MethodFlat, Rate: d("101")},
		"reducing and once": {Principal: d("100"), Method: MethodReducing, Period: PeriodOnce, Rate: d("5")},
		"too long":          {Principal: d("100"), Installments: MaxInstallments + 1},
	} {
		if _, err := terms.Plan(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// A month in which the deduction limits let less through still collects the interest first, and the
// loan goes on until everything is paid.
func TestBalanceDue(t *testing.T) {
	terms := Terms{Principal: d("12000"), Rate: d("10"), Method: MethodFlat, Period: PeriodYear, Installments: 6}
	b := Balance{Terms: terms, Installment: d("2100"), TotalInterest: d("600")}
	pay, interest := b.Due(false)
	if !pay.Equal(d("2100")) || !interest.Equal(d("100")) {
		t.Fatalf("first month: %s with %s interest", pay, interest)
	}
	pay, interest = b.Due(true)
	if !pay.Equal(d("12600")) || !interest.Equal(d("600")) {
		t.Fatalf("whole balance: %s with %s interest", pay, interest)
	}
	b.PrincipalPaid, b.InterestPaid = d("12000"), d("500")
	if b.Cleared() {
		t.Error("interest is still owed")
	}
	if pay, interest = b.Due(false); !pay.Equal(d("100")) || !interest.Equal(d("100")) {
		t.Errorf("last interest: %s with %s interest", pay, interest)
	}
	b.InterestPaid = d("600")
	if !b.Cleared() {
		t.Error("everything is paid")
	}
}

func TestAnnualRate(t *testing.T) {
	once := Balance{Terms: Terms{Principal: d("5000"), Rate: d("5"), Method: MethodFlat, Period: PeriodOnce, Installments: 1}, TotalInterest: d("250")}
	if got := once.AnnualRate(); !got.Equal(d("60")) {
		t.Errorf("5%% for one month is 60%% a year, got %s", got)
	}
	reducing := Balance{Terms: Terms{Principal: d("100000"), Rate: d("6"), Method: MethodReducing, Period: PeriodYear, Installments: 12}}
	if got := reducing.AnnualRate(); !got.Equal(d("6")) {
		t.Errorf("reducing 6%% a year, got %s", got)
	}
	if got := (Balance{Terms: Terms{Principal: d("100"), Rate: d("5"), Method: MethodNone, Installments: 1}}).AnnualRate(); !got.IsZero() {
		t.Errorf("no interest charged, got %s", got)
	}
}
