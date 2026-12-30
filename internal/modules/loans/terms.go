// Package loans works out staff loans: the monthly installment, the interest and what falls due in a
// month. The issue form, the loan list and the payroll run all use it, so they show the same figures.
package loans

import (
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// How interest is worked out.
const (
	MethodNone     = "none"     // no interest
	MethodFlat     = "flat"     // on the full loan amount, the same every month
	MethodReducing = "reducing" // on what is still owed, so it falls every month
)

// What the interest rate is for.
const (
	PeriodYear  = "year"
	PeriodMonth = "month"
	PeriodOnce  = "once" // one charge for the whole loan, whatever the time
)

// MaxInstallments bounds a loan's term.
const MaxInstallments = 600

var hundred = decimal.NewFromInt(100)

// Terms are what is agreed when a loan is given.
type Terms struct {
	Principal    decimal.Decimal
	Rate         decimal.Decimal // percent for the period: 5 is 5%
	Method       string
	Period       string
	Installments int
}

// Row is one month of the repayment plan.
type Row struct {
	Number    int             `json:"number"`
	Payment   decimal.Decimal `json:"payment"`
	Principal decimal.Decimal `json:"principal"`
	Interest  decimal.Decimal `json:"interest"`
	Balance   decimal.Decimal `json:"balance"` // principal still owed after the payment
}

// Plan is the repayment plan of a loan.
type Plan struct {
	Installment   decimal.Decimal `json:"installment"`
	TotalInterest decimal.Decimal `json:"total_interest"`
	TotalToRepay  decimal.Decimal `json:"total_to_repay"`
	Formula       string          `json:"formula"`
	Rows          []Row           `json:"rows"`
}

// Normalise fills in the method and the period and drops a rate that charges nothing.
func (t Terms) Normalise() Terms {
	t.Method = strings.ToLower(strings.TrimSpace(t.Method))
	t.Period = strings.ToLower(strings.TrimSpace(t.Period))
	if t.Method == "" {
		t.Method = MethodNone
	}
	if t.Period == "" {
		t.Period = PeriodYear
	}
	if t.Installments <= 0 {
		t.Installments = 1
	}
	return t
}

// CheckRate refuses an interest rule that cannot be worked out. A loan type is checked with it as well.
func (t Terms) CheckRate() error {
	switch t.Method {
	case MethodNone, MethodFlat, MethodReducing:
	default:
		return fmt.Errorf("choose how the interest is worked out: none, flat or reducing balance")
	}
	switch t.Period {
	case PeriodYear, PeriodMonth, PeriodOnce:
	default:
		return fmt.Errorf("choose what the interest rate is for: a year, a month or once")
	}
	if t.Rate.IsNegative() || t.Rate.GreaterThan(hundred) {
		return fmt.Errorf("the interest rate must be between 0 and 100")
	}
	if t.Method == MethodReducing && t.Period == PeriodOnce {
		return fmt.Errorf("a reducing balance needs a rate per year or per month")
	}
	return nil
}

// Check refuses terms no plan can be made of.
func (t Terms) Check() error {
	if !t.Principal.IsPositive() {
		return fmt.Errorf("the loan amount must be more than zero")
	}
	if t.Installments > MaxInstallments {
		return fmt.Errorf("a loan can have at most %d installments", MaxInstallments)
	}
	return t.CheckRate()
}

// monthlyRate is the interest rate of a month as a fraction.
func (t Terms) monthlyRate() decimal.Decimal {
	if t.Period == PeriodYear {
		return t.Rate.Div(decimal.NewFromInt(1200))
	}
	return t.Rate.Div(hundred)
}

// charges reports whether the terms charge interest at all.
func (t Terms) charges() bool { return t.Method != MethodNone && t.Rate.IsPositive() }

// flatInterest is the whole interest of a flat loan.
func (t Terms) flatInterest() decimal.Decimal {
	if t.Period == PeriodOnce {
		return t.Principal.Mul(t.Rate).Div(hundred).Round(2)
	}
	return t.Principal.Mul(t.monthlyRate()).Mul(decimal.NewFromInt(int64(t.Installments))).Round(2)
}

// installment is the monthly payment, rounded up to the cent so the last one is never the largest.
func (t Terms) installment() decimal.Decimal {
	n := decimal.NewFromInt(int64(t.Installments))
	switch {
	case !t.charges():
		return t.Principal.Div(n).RoundCeil(2)
	case t.Method == MethodFlat:
		return t.Principal.Add(t.flatInterest()).Div(n).RoundCeil(2)
	}
	// Annuity: P x r / (1 - (1 + r)^-n), with the power worked out step by step.
	r := t.monthlyRate()
	growth := decimal.NewFromInt(1)
	for range t.Installments {
		growth = growth.Mul(decimal.NewFromInt(1).Add(r)).Round(20)
	}
	return t.Principal.Mul(r).Mul(growth).Div(growth.Sub(decimal.NewFromInt(1))).RoundCeil(2)
}

// Formula says in words how the plan was worked out.
func (t Terms) Formula() string {
	n := t.Installments
	switch {
	case !t.charges():
		return fmt.Sprintf("No interest: loan amount / %d installments", n)
	case t.Method == MethodFlat && t.Period == PeriodOnce:
		return fmt.Sprintf("One charge of %s%% on the loan amount, then (loan + interest) / %d installments", t.Rate, n)
	case t.Method == MethodFlat && t.Period == PeriodYear:
		return fmt.Sprintf("Flat rate: loan amount x %s%% a year x %d months / 12, then (loan + interest) / %d installments", t.Rate, n, n)
	case t.Method == MethodFlat:
		return fmt.Sprintf("Flat rate: loan amount x %s%% a month x %d months, then (loan + interest) / %d installments", t.Rate, n, n)
	case t.Period == PeriodYear:
		return fmt.Sprintf("Reducing balance: every month %s%% / 12 on what is still owed, in %d equal installments", t.Rate, n)
	}
	return fmt.Sprintf("Reducing balance: every month %s%% on what is still owed, in %d equal installments", t.Rate, n)
}

// Plan works out the installment and every month of the repayment.
func (t Terms) Plan() (Plan, error) { return t.PlanWith(decimal.Zero) }

// PlanWith is the plan with an installment HR chose instead of the worked out one (zero). The loan
// then takes as many months as it needs, whatever number of installments was agreed.
func (t Terms) PlanWith(installment decimal.Decimal) (Plan, error) {
	t = t.Normalise()
	if err := t.Check(); err != nil {
		return Plan{}, err
	}
	b := Balance{Terms: t, Installment: installment}
	if t.charges() && t.Method == MethodFlat {
		b.TotalInterest = t.flatInterest()
	}
	chosen := installment.IsPositive()
	if !chosen {
		b.Installment = t.installment()
	} else if due := b.interestDue(); installment.LessThanOrEqual(due) {
		return Plan{}, fmt.Errorf("an installment of %s never repays the loan, because the interest of a month is already %s", installment.StringFixed(2), due.StringFixed(2))
	}
	p := Plan{Installment: decimal.Min(b.Installment, b.owed()), Formula: t.Formula()}
	for i := 1; !b.Cleared(); i++ {
		if i > MaxInstallments {
			return Plan{}, fmt.Errorf("with an installment of %s the loan takes more than %d months", installment.StringFixed(2), MaxInstallments)
		}
		if !chosen && i == t.Installments {
			b.Installment = b.owed()
		}
		pay, interest := b.Due(false)
		b.PrincipalPaid = b.PrincipalPaid.Add(pay.Sub(interest))
		b.InterestPaid = b.InterestPaid.Add(interest)
		p.Rows = append(p.Rows, Row{Number: i, Payment: pay, Principal: pay.Sub(interest), Interest: interest,
			Balance: t.Principal.Sub(b.PrincipalPaid)})
	}
	p.TotalInterest = b.InterestPaid
	p.TotalToRepay = t.Principal.Add(p.TotalInterest)
	return p, nil
}

// Balance is a loan as it stands: its terms and what was paid so far.
type Balance struct {
	Terms
	Installment   decimal.Decimal // agreed for each month; HR may have set another than the plan's
	TotalInterest decimal.Decimal // flat interest agreed at the start
	PrincipalPaid decimal.Decimal
	InterestPaid  decimal.Decimal
}

// Of reads a stored loan.
func Of(l *ent.EmployeeLoan) Balance {
	t := Terms{Principal: l.PrincipalAmount, Rate: l.InterestRate, Period: l.InterestPeriod, Installments: l.Installments}
	if l.InterestFormula != nil {
		t.Method = *l.InterestFormula
	}
	if t.Installments <= 0 && l.MonthlyInstallment.IsPositive() {
		// Issued before the number of installments was recorded.
		t.Installments = int(l.PrincipalAmount.Div(l.MonthlyInstallment).Ceil().IntPart())
	}
	return Balance{Terms: t.Normalise(), Installment: l.MonthlyInstallment, TotalInterest: l.TotalInterest,
		PrincipalPaid: l.AmountRepaid, InterestPaid: l.InterestPaid}
}

// PrincipalLeft is the part of the loan amount still owed.
func (b Balance) PrincipalLeft() decimal.Decimal {
	return decimal.Max(decimal.Zero, b.Principal.Sub(b.PrincipalPaid))
}

// interestDue is the interest of the coming month.
func (b Balance) interestDue() decimal.Decimal {
	if !b.charges() {
		return decimal.Zero
	}
	if b.Method == MethodReducing {
		return b.PrincipalLeft().Mul(b.monthlyRate()).Round(2)
	}
	share := b.TotalInterest.Div(decimal.NewFromInt(int64(b.Installments))).RoundCeil(2)
	return decimal.Min(share, b.flatLeft())
}

func (b Balance) flatLeft() decimal.Decimal {
	return decimal.Max(decimal.Zero, b.TotalInterest.Sub(b.InterestPaid))
}

// owed is everything that would clear the loan with the coming payment.
func (b Balance) owed() decimal.Decimal {
	if b.charges() && b.Method == MethodFlat {
		return b.PrincipalLeft().Add(b.flatLeft())
	}
	return b.PrincipalLeft().Add(b.interestDue())
}

// Owed is what is still to be repaid, with the flat interest agreed at the start or the reducing
// interest of the coming month.
func (b Balance) Owed() decimal.Decimal { return b.owed() }

// Due is the coming payment and the interest in it. all asks for the whole balance (the last payslip
// of somebody who leaves).
func (b Balance) Due(all bool) (payment, interest decimal.Decimal) {
	owed := b.owed()
	if all || b.Installment.GreaterThanOrEqual(owed) {
		return owed, owed.Sub(b.PrincipalLeft())
	}
	if !b.Installment.IsPositive() {
		return decimal.Zero, decimal.Zero
	}
	interest = decimal.Min(b.interestDue(), b.Installment)
	// A large installment can finish the loan amount before the flat interest: the rest of the payment
	// is interest, never more principal than is owed.
	if rest := b.Installment.Sub(b.PrincipalLeft()); rest.GreaterThan(interest) {
		interest = rest
	}
	return b.Installment, interest
}

// AnnualRate is the interest actually charged for the coming month as a yearly percentage of what is
// owed. Fringe benefit tax compares it with the market rate.
func (b Balance) AnnualRate() decimal.Decimal {
	left := b.PrincipalLeft()
	if !left.IsPositive() {
		return decimal.Zero
	}
	return b.interestDue().Mul(decimal.NewFromInt(1200)).Div(left).Round(4)
}

// Cleared reports whether nothing is owed any more.
func (b Balance) Cleared() bool {
	return !b.PrincipalLeft().IsPositive() && !b.owed().IsPositive()
}
