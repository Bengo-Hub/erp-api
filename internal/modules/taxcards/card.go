// Package taxcards makes the yearly tax deduction card of every employee (KRA's P9A): from the payslips of
// the year, and for the months before the company ran its payroll here from what HR entered. The card on
// the screen, the PDF, the e-mail and the P9 reports all come from here.
package taxcards

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
)

// Where the figures of a month come from.
const (
	FromPayslip = "payslip"
	Entered     = "entered"  // by HR, from before the payroll was here
	NotPaid     = "not_paid" // HR says the person earned nothing
	Missing     = "missing"  // somebody has to enter it
	Waiting     = "waiting"  // the payroll is not approved
	None        = ""         // nothing was paid, or the month is not over
)

// Amounts are the columns of KRA's card, A to O.
type Amounts struct {
	Basic           decimal.Decimal `json:"basic"`             // A: pay in cash that is taxed
	Benefits        decimal.Decimal `json:"benefits"`          // B: benefits not in cash
	Quarters        decimal.Decimal `json:"quarters"`          // C: value of housing
	Gross           decimal.Decimal `json:"gross"`             // D: A + B + C
	PensionShare    decimal.Decimal `json:"pension_share"`     // E1: 30% of A
	Pension         decimal.Decimal `json:"pension"`           // E2: what was paid in, NSSF included
	PensionLimit    decimal.Decimal `json:"pension_limit"`     // E3: the fixed limit of a month
	HousingLevy     decimal.Decimal `json:"housing_levy"`      // F
	SHIF            decimal.Decimal `json:"shif"`              // G
	Medical         decimal.Decimal `json:"medical"`           // H: post-retirement medical fund
	Interest        decimal.Decimal `json:"interest"`          // I: interest on the loan of an own home
	Deductions      decimal.Decimal `json:"deductions"`        // J: the lowest E + F + G + H + I
	Chargeable      decimal.Decimal `json:"chargeable"`        // K: D - J
	Tax             decimal.Decimal `json:"tax"`               // L
	PersonalRelief  decimal.Decimal `json:"personal_relief"`   // M
	InsuranceRelief decimal.Decimal `json:"insurance_relief"`  // N
	PAYE            decimal.Decimal `json:"paye"`              // O: L - M - N
	Exempt          decimal.Decimal `json:"disability_exempt"` // of a person with a disability: not in K, KRA has no column for it
	Net             decimal.Decimal `json:"-"`                 // paid out, only known from a payslip
}

// PensionDeducted is the lowest of E1, E2 and E3: what of NSSF and pension was taken off before tax.
func (a Amounts) PensionDeducted() decimal.Decimal {
	return a.Deductions.Sub(a.HousingLevy).Sub(a.SHIF).Sub(a.Medical).Sub(a.Interest)
}

func (a Amounts) plus(b Amounts) Amounts {
	for _, p := range []struct{ to, add *decimal.Decimal }{
		{&a.Basic, &b.Basic}, {&a.Benefits, &b.Benefits}, {&a.Quarters, &b.Quarters}, {&a.Gross, &b.Gross},
		{&a.PensionShare, &b.PensionShare}, {&a.Pension, &b.Pension}, {&a.PensionLimit, &b.PensionLimit},
		{&a.HousingLevy, &b.HousingLevy}, {&a.SHIF, &b.SHIF}, {&a.Medical, &b.Medical}, {&a.Interest, &b.Interest},
		{&a.Deductions, &b.Deductions}, {&a.Chargeable, &b.Chargeable}, {&a.Tax, &b.Tax},
		{&a.PersonalRelief, &b.PersonalRelief}, {&a.InsuranceRelief, &b.InsuranceRelief}, {&a.PAYE, &b.PAYE},
		{&a.Exempt, &b.Exempt}, {&a.Net, &b.Net},
	} {
		*p.to = p.to.Add(*p.add)
	}
	return a
}

// Month is one line of a card.
type Month struct {
	Month  int    `json:"month"` // 1 to 12
	Source string `json:"source"`
	Amounts
}

// Figures are the months of one person's year and their sum.
type Figures struct {
	Months [12]Month `json:"months"`
	Total  Amounts   `json:"total"`
	// Checks are things HR should look at. They do not hold the card back.
	Checks []string `json:"checks"`
}

// Rules gives the tax rules of a month: payrollsettings.Service.BuildEngineConfig.
type Rules interface {
	BuildEngineConfig(ctx context.Context, tenantID uuid.UUID, period time.Time, recoverAdvances bool) (payrollengine.Config, error)
}

// Build makes the figures of a year by employee, from payslips and from the months HR entered. A month
// that has a payslip takes nothing from the entered ones. Consultants have no card: their fee is no
// employment income, and they get a certificate of the tax withheld instead.
func Build(ctx context.Context, orm *ent.Client, rules Rules, tenantID uuid.UUID, year int, slips []*ent.Payslip,
	entered map[uuid.UUID]map[int]schema.TaxCardMonth) (map[uuid.UUID]*Figures, error) {
	facts, err := payroll.TaxFacts(ctx, orm, tenantID, slips)
	if err != nil {
		return nil, err
	}
	b := builder{ctx: ctx, rules: rules, tenantID: tenantID, year: year}
	out := map[uuid.UUID]*Figures{}
	of := func(id uuid.UUID) *Figures {
		if out[id] == nil {
			out[id] = emptyYear()
		}
		return out[id]
	}
	for _, p := range slips {
		if p.PaymentPeriod == nil || p.PayType == payroll.PayTypeConsultant {
			continue
		}
		when := p.PaymentPeriod.UTC()
		if when.Year() != year {
			continue
		}
		a, err := b.payslip(p, facts[p.ID])
		if err != nil {
			return nil, err
		}
		f := of(p.EmployeeID)
		m := &f.Months[when.Month()-1]
		limit := m.PensionLimit
		if m.Source, m.Amounts = FromPayslip, m.plus(a); limit.IsPositive() {
			m.PensionLimit = limit // two payslips of one month share the month's limit
		}
		if over := a.PensionDeducted().Sub(a.PensionLimit); over.IsPositive() {
			f.Checks = append(f.Checks, when.Month().String()+": "+over.StringFixed(2)+" more pension was deducted before tax than the limit of a month allows")
		}
	}
	for id, months := range entered {
		f := of(id)
		for n, e := range months {
			if n < 1 || n > 12 || f.Months[n-1].Source == FromPayslip {
				continue
			}
			m := &f.Months[n-1]
			if e.NotPaid {
				m.Source = NotPaid
				continue
			}
			var check string
			if m.Amounts, check, err = b.entered(n, e); err != nil {
				return nil, err
			}
			if m.Source = Entered; check != "" {
				f.Checks = append(f.Checks, check)
			}
		}
	}
	for _, f := range out {
		for _, m := range f.Months {
			f.Total = f.Total.plus(m.Amounts)
		}
	}
	return out, nil
}

func emptyYear() *Figures {
	f := &Figures{Checks: []string{}}
	for i := range f.Months {
		f.Months[i].Month = i + 1
	}
	return f
}

type builder struct {
	ctx      context.Context
	rules    Rules
	tenantID uuid.UUID
	year     int
	months   map[int]*payrollengine.Config
}

// config is the tax rules of a month, nil where the company has none.
func (b *builder) config(month int) (*payrollengine.Config, error) {
	if c, ok := b.months[month]; ok {
		return c, nil
	}
	if b.months == nil {
		b.months = map[int]*payrollengine.Config{}
	}
	cfg, err := b.rules.BuildEngineConfig(b.ctx, b.tenantID, time.Date(b.year, time.Month(month), 1, 0, 0, 0, 0, time.UTC), false)
	switch {
	case errors.Is(err, payrollengine.ErrFormulaNotConfigured):
		b.months[month] = nil
	case err != nil:
		return nil, err
	default:
		b.months[month] = &cfg
	}
	return b.months[month], nil
}

// bands is the tax on a month's chargeable pay before any relief. ok is false without tax bands.
func (b *builder) bands(month int, chargeable decimal.Decimal) (tax decimal.Decimal, ok bool, err error) {
	cfg, err := b.config(month)
	if err != nil || cfg == nil || cfg.Income == nil {
		return decimal.Zero, false, err
	}
	tax, err = payrollengine.CalculateIncomeTax(cfg.Income, chargeable)
	if errors.Is(err, payrollengine.ErrFormulaNotConfigured) {
		return decimal.Zero, false, nil
	}
	return tax.Round(2), err == nil, err
}

var (
	pensionShare = decimal.RequireFromString("0.30")
	cent         = decimal.RequireFromString("0.05") // rounding between figures that were rounded one by one
	shilling     = decimal.NewFromInt(1)
	// The limit of a month's pension contribution rose from December 2024 (Tax Laws Amendment Act 2024).
	pensionLimit    = decimal.NewFromInt(30000)
	oldPensionLimit = decimal.NewFromInt(20000)
	// medicalLimit is the most a month's contribution to a post-retirement medical fund takes off.
	medicalLimit = decimal.NewFromInt(15000)
)

// PensionLimit is the fixed limit of a month's pension contribution, column E3.
func PensionLimit(year, month int) decimal.Decimal {
	if year > 2024 || year == 2024 && month == 12 {
		return pensionLimit
	}
	return oldPensionLimit
}

// payslip puts a payslip into the columns. The chargeable pay and the PAYE are the ones the payroll
// worked with, so the card adds up to what the person was charged.
func (b *builder) payslip(p *ent.Payslip, f payroll.TaxFact) (Amounts, error) {
	month := int(p.PaymentPeriod.UTC().Month())
	nssf := p.NssfEmployeeTier1.Add(p.NssfEmployeeTier2)
	a := Amounts{
		Basic: f.Cash, Pension: nssf.Add(decimal.Max(f.Scheme, p.PensionDeduction)),
		PensionLimit: PensionLimit(b.year, month), HousingLevy: p.HousingLevy, SHIF: p.ShifOrNhifContribution,
		Medical: decimal.Min(f.MedicalFund, medicalLimit), Interest: p.MortgageDeduction, Chargeable: p.TaxablePay,
		InsuranceRelief: p.InsuranceRelief, PersonalRelief: p.TaxRelief.Sub(p.InsuranceRelief),
		PAYE: p.Paye.Sub(f.LumpSumTax), Exempt: p.DisabilityExemption, Net: p.NetPay,
	}
	a.PensionShare = a.Basic.Mul(pensionShare).Round(2)
	a.Deductions = nssf.Add(p.PensionDeduction).Add(a.HousingLevy).Add(a.SHIF).Add(a.Medical).Add(a.Interest)
	a.Gross = a.Basic
	if a.Chargeable.IsPositive() || a.Exempt.IsPositive() {
		// What was taxed beyond the pay in cash is the value of benefits. A component the company keeps
		// out of PAYE works the other way: that part of the cash is not taxed.
		taxed := a.Chargeable.Add(a.Exempt).Add(a.Deductions)
		if extra := taxed.Sub(a.Basic); extra.GreaterThan(cent) {
			a.Benefits, a.Gross = extra, taxed
		} else if extra.LessThan(cent.Neg()) {
			a.Basic, a.Gross = taxed, taxed
		}
	} else {
		a.Deductions = decimal.Min(a.Deductions, a.Gross)
	}
	reliefs := a.PersonalRelief.Add(a.InsuranceRelief)
	if a.Tax = a.PAYE.Add(reliefs); a.PAYE.IsPositive() {
		return a, nil
	}
	// Relief that is larger than the tax leaves no PAYE, and then the payslip does not tell the tax.
	tax, ok, err := b.bands(month, a.Chargeable)
	if ok {
		a.Tax = decimal.Min(tax, reliefs)
	}
	return a, err
}

// entered works out the columns of a month HR entered, and says what does not fit.
func (b *builder) entered(month int, e schema.TaxCardMonth) (a Amounts, check string, err error) {
	a = Amounts{
		Basic: e.Basic, Benefits: e.Benefits, Quarters: e.Quarters, Gross: e.Basic.Add(e.Benefits).Add(e.Quarters),
		PensionShare: e.Basic.Mul(pensionShare).Round(2), Pension: e.Pension, PensionLimit: PensionLimit(b.year, month),
		HousingLevy: e.HousingLevy, SHIF: e.SHIF, Medical: e.Medical, Interest: e.Interest, InsuranceRelief: e.InsuranceRelief, PAYE: e.PAYE,
	}
	a.Deductions = decimal.Min(a.Gross, decimal.Min(a.PensionShare, a.Pension, a.PensionLimit).
		Add(a.HousingLevy).Add(a.SHIF).Add(a.Medical).Add(a.Interest))
	a.Chargeable = a.Gross.Sub(a.Deductions)
	cfg, err := b.config(month)
	if err != nil {
		return a, "", err
	}
	if cfg != nil && cfg.Income != nil {
		a.PersonalRelief = cfg.Income.PersonalRelief
	}
	tax, ok, err := b.bands(month, a.Chargeable)
	if err != nil {
		return a, "", err
	}
	if !ok {
		a.Tax = a.PAYE.Add(a.PersonalRelief).Add(a.InsuranceRelief)
		return a, "", nil
	}
	if a.PAYE.IsPositive() && a.PAYE.Sub(tax.Sub(a.InsuranceRelief)).Abs().LessThanOrEqual(shilling) {
		a.PersonalRelief = decimal.Zero // a second job: the relief went to the first
	}
	due := decimal.Max(decimal.Zero, tax.Sub(a.PersonalRelief).Sub(a.InsuranceRelief))
	a.Tax = tax
	if a.PAYE.Sub(due).Abs().GreaterThan(shilling) {
		if a.PAYE.IsPositive() {
			a.Tax = a.PAYE.Add(a.PersonalRelief).Add(a.InsuranceRelief)
		}
		check = time.Month(month).String() + ": the PAYE entered is " + a.PAYE.StringFixed(2) + ", KRA's rates give " + due.StringFixed(2)
	}
	return a, check, nil
}
