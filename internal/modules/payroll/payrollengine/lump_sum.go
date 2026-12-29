package payrollengine

import (
	"github.com/shopspring/decimal"
)

// maxSpreadYears is how many years back KRA spreads severance and service pay.
const maxSpreadYears = 5

var twelve = decimal.NewFromInt(12)

// SpreadBackShares splits severance or service pay over the years before the year of leaving, the
// way KRA's guide does: an equal share for each completed year of service, the most recent year
// first, at most five years, and everything older in the fifth. KRA's example: 660,000 after 30
// years is 22,000 a year with 550,000 more in the fifth. Less than two years stays in one share.
func SpreadBackShares(amount decimal.Decimal, yearsOfService int) []decimal.Decimal {
	if !amount.IsPositive() {
		return nil
	}
	n := min(max(yearsOfService, 1), maxSpreadYears)
	per := amount.DivRound(decimal.NewFromInt(int64(max(yearsOfService, 1))), 2)
	out := make([]decimal.Decimal, n)
	left := amount
	for i := 0; i < n-1; i++ {
		out[i] = per
		left = left.Sub(per)
	}
	out[n-1] = left
	return out
}

// YearIncome is what a past year's tax on a share is worked out from: the income tax table of that
// year and the pay already taxed in it.
type YearIncome struct {
	Table   *FormulaRates
	Taxable decimal.Decimal // the whole year's taxable pay
}

// SpreadBackTax is the PAYE on severance or service pay: each share is added to the taxable pay of
// its year, and the tax is what the year's tax grows by. The personal relief and the PAYE already
// paid for the year are the same with and without the share, so they drop out.
func SpreadBackTax(shares []decimal.Decimal, years []YearIncome) (decimal.Decimal, error) {
	total := decimal.Zero
	for i, share := range shares {
		if i >= len(years) {
			break
		}
		extra, err := annualTaxGrowth(years[i], share)
		if err != nil {
			return decimal.Zero, err
		}
		total = total.Add(extra)
	}
	return round2(total), nil
}

// annualTaxGrowth is how much a year's income tax grows by when extra pay is added to it. The
// tables hold monthly bands, so a year is twelve times a month.
func annualTaxGrowth(y YearIncome, extra decimal.Decimal) (decimal.Decimal, error) {
	before, err := CalculateIncomeTax(y.Table, y.Taxable.Div(twelve))
	if err != nil {
		return decimal.Zero, err
	}
	after, err := CalculateIncomeTax(y.Table, y.Taxable.Add(extra).Div(twelve))
	if err != nil {
		return decimal.Zero, err
	}
	// A year whose relief was not used up lowers the tax on the share as well.
	relief := y.Table.PersonalRelief
	before = decimal.Max(before.Sub(relief), decimal.Zero)
	after = decimal.Max(after.Sub(relief), decimal.Zero)
	return after.Sub(before).Mul(twelve), nil
}

// NextMonthsTax is the PAYE on pay instead of notice: KRA assesses it in the period right after the
// exit, so it is taxed as the monthly pay of the months it stands for, each with its relief.
func NextMonthsTax(table *FormulaRates, amount, months decimal.Decimal) (decimal.Decimal, error) {
	if !amount.IsPositive() {
		return decimal.Zero, nil
	}
	if months.LessThan(decimal.NewFromInt(1)) {
		months = decimal.NewFromInt(1)
	}
	tax, err := CalculateIncomeTax(table, amount.Div(months))
	if err != nil {
		return decimal.Zero, err
	}
	return round2(decimal.Max(tax.Sub(table.PersonalRelief), decimal.Zero).Mul(months)), nil
}
