package taxcards

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings/payrolltest"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

var d = decimal.RequireFromString

// company is one tenant with KRA's rules, seen on 4 January 2027.
type company struct {
	*testing.T
	ctx   context.Context
	orm   *ent.Client
	id    uuid.UUID
	svc   *Service
	clock time.Time
}

func newCompany(t *testing.T) *company {
	t.Helper()
	c := &company{T: t, ctx: context.Background(), orm: testdb.Client(t), id: uuid.New(), clock: time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)}
	set := payrollsettings.NewService(c.orm, uuid.New())
	payrolltest.SeedPlatform(c.ctx, t, c.orm, set)
	c.svc = NewService(c.orm, set).WithClock(func() time.Time { return c.clock })
	return c
}

// person is an employee with a start date, or without one when joined is blank.
func (c *company) person(name, joined string) uuid.UUID {
	id := c.orm.Employee.Create().SetTenantID(c.id).SetFirstName(name).SetLastName("Doe").SetEmployeeNumber("ACME/" + name).SetPinNo("a00" + name).SaveX(c.ctx).ID
	if joined != "" {
		day, err := time.Parse(time.DateOnly, joined)
		if err != nil {
			c.Fatal(err)
		}
		c.orm.HRDetails.Create().SetTenantID(c.id).SetEmployeeID(id).SetDateJoined(day).SaveX(c.ctx)
	}
	return id
}

// slip is a payslip of KES 50,000 as the payroll stores it: NSSF 3,000, SHIF 1,375, housing levy 750.
func (c *company) slip(who uuid.UUID, month time.Month, change func(*ent.PayslipCreate)) *ent.Payslip {
	p := c.orm.Payslip.Create().SetTenantID(c.id).SetEmployeeID(who).SetPaymentPeriod(time.Date(2026, month, 1, 0, 0, 0, 0, time.UTC)).
		SetPayrollStatus("complete").SetApprovalStatus("approved").SetGrossPay(d("50000")).SetNssfEmployeeTier1(d("540")).SetNssfEmployeeTier2(d("2460")).
		SetShifOrNhifContribution(d("1375")).SetHousingLevy(d("750")).SetTaxablePay(d("44875")).SetTaxRelief(d("2400")).SetPaye(d("5845.85")).SetNetPay(d("39029.15"))
	if change != nil {
		change(p)
	}
	return p.SaveX(c.ctx)
}

func (c *company) card(who uuid.UUID) Card {
	c.Helper()
	card, err := c.svc.One(c.ctx, c.id, 2026, who)
	if err != nil {
		c.Fatal(err)
	}
	return *card
}

func (c *company) columns(what string, a Amounts, want map[string]string) {
	c.Helper()
	got := map[string]decimal.Decimal{"A": a.Basic, "B": a.Benefits, "D": a.Gross, "E1": a.PensionShare, "E2": a.Pension, "E3": a.PensionLimit,
		"F": a.HousingLevy, "G": a.SHIF, "H": a.Medical, "J": a.Deductions, "K": a.Chargeable, "L": a.Tax, "M": a.PersonalRelief, "N": a.InsuranceRelief, "O": a.PAYE}
	for column, v := range want {
		if !got[column].Equal(d(v)) {
			c.Errorf("%s: column %s = %s, want %s", what, column, got[column], v)
		}
	}
}

func refused(err error) bool {
	var r *refuse.Error
	return errors.As(err, &r)
}

// month is what HR copies from the old payroll for a pay of KES 50,000.
func month() *schema.TaxCardMonth {
	return &schema.TaxCardMonth{Basic: d("50000"), Pension: d("3000"), HousingLevy: d("750"), SHIF: d("1375"), PAYE: d("5845.85")}
}

func TestIntegration_TaxCards(t *testing.T) {
	c := newCompany(t)
	december := map[string]string{"A": "50000", "B": "0", "D": "50000", "E1": "15000", "E2": "3000", "E3": "30000", "F": "750", "G": "1375",
		"J": "5125", "K": "44875", "L": "8245.85", "M": "2400", "N": "0", "O": "5845.85"}

	ann := c.person("Ann", "")
	c.slip(ann, time.December, nil)
	card := c.card(ann)
	c.columns("a payslip", card.Months[11].Amounts, december)
	if card.Ready || !slices.Equal(card.Missing, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}) || card.NotReady != "The pay of January to November is missing" {
		t.Errorf("without the other months: ready %v, missing %v, %q", card.Ready, card.Missing, card.NotReady)
	}
	if card.TaxPIN != "A00ANN" || card.FirstNames != "Ann" || card.LastName != "Doe" {
		t.Errorf("names on the card: %+v", card)
	}

	// HR enters what the old payroll paid: the card is complete and adds up.
	year := map[int]*schema.TaxCardMonth{11: {NotPaid: true}}
	for n := 1; n <= 10; n++ {
		year[n] = month()
	}
	if err := c.svc.SaveEarlier(c.ctx, c.id, 2026, []Entry{{EmployeeID: ann, Months: year}}, uuid.New()); err != nil {
		t.Fatal(err)
	}
	card = c.card(ann)
	c.columns("an entered month", card.Months[0].Amounts, december)
	c.columns("the year", card.Total, map[string]string{"A": "550000", "E2": "33000", "J": "56375", "K": "493625", "L": "90704.35", "M": "26400", "O": "64304.35"})
	if !card.Ready || len(card.Checks) != 0 || card.Months[10].Source != NotPaid || card.Months[11].Source != FromPayslip {
		t.Errorf("complete card: ready %v (%s), checks %v, sources %q %q", card.Ready, card.NotReady, card.Checks, card.Months[10].Source, card.Months[11].Source)
	}

	t.Run("the company's own PIN", func(t *testing.T) {
		pin := ""
		c.svc.WithEmployerPIN(func(context.Context, uuid.UUID) (string, error) { return pin, nil })
		t.Cleanup(func() { c.svc.WithEmployerPIN(nil) })
		if card := c.card(ann); card.Ready || !card.NoEmployerPIN || card.NotReady != "The KRA PIN of the company is not set" {
			t.Errorf("without it: ready %v, %v, %q", card.Ready, card.NoEmployerPIN, card.NotReady)
		}
		pin = "P000000001X"
		if card := c.card(ann); !card.Ready || card.NoEmployerPIN || card.EmployerPIN != pin {
			t.Errorf("with it: ready %v, %v, %q", card.Ready, card.NoEmployerPIN, card.EmployerPIN)
		}
		c.svc.WithEmployerPIN(func(context.Context, uuid.UUID) (string, error) { return "", errors.New("no answer") })
		if _, err := c.svc.One(c.ctx, c.id, 2026, ann); err == nil {
			t.Error("a PIN that could not be read counts as not set")
		}
	})

	t.Run("figures that cannot be right", func(t *testing.T) {
		with := func(change func(*schema.TaxCardMonth)) *schema.TaxCardMonth {
			m := month()
			change(m)
			return m
		}
		stranger := c.orm.Employee.Create().SetTenantID(uuid.New()).SetFirstName("Else").SaveX(c.ctx).ID
		for name, e := range map[string]Entry{
			"a month with a payslip":      {EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{12: month()}},
			"month 13":                    {EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{13: month()}},
			"below zero":                  {EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{1: with(func(m *schema.TaxCardMonth) { m.PAYE = d("-1") })}},
			"deductions above the pay":    {EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{1: with(func(m *schema.TaxCardMonth) { m.PAYE = d("49000") })}},
			"no pay and not marked so":    {EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{1: {}}},
			"somebody of another company": {EmployeeID: stranger, Months: map[int]*schema.TaxCardMonth{1: month()}},
		} {
			if err := c.svc.SaveEarlier(c.ctx, c.id, 2026, []Entry{e}, uuid.Nil); !refused(err) {
				t.Errorf("%s: %v, want it refused", name, err)
			}
		}
		if err := c.svc.SaveEarlier(c.ctx, c.id, 2027, []Entry{{EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{2: month()}}}, uuid.Nil); !refused(err) {
			t.Errorf("a month that has not started: %v", err)
		}
		if !c.card(ann).Ready {
			t.Error("a refused entry changed the card")
		}
		// A PAYE that KRA's rates do not give is kept and pointed out; removing a month opens it again.
		odd := with(func(m *schema.TaxCardMonth) { m.PAYE = d("5000") })
		if err := c.svc.SaveEarlier(c.ctx, c.id, 2026, []Entry{{EmployeeID: ann, Months: map[int]*schema.TaxCardMonth{1: odd, 2: nil}}}, uuid.Nil); err != nil {
			t.Fatal(err)
		}
		card := c.card(ann)
		if len(card.Checks) != 1 || !strings.Contains(card.Checks[0], "January: the PAYE entered is 5000.00") || !slices.Equal(card.Missing, []int{2}) {
			t.Errorf("checks %v, missing %v", card.Checks, card.Missing)
		}
	})

	t.Run("who has a card and when it is complete", func(t *testing.T) {
		ben := c.person("Ben", "2026-11-15") // only the months since the start date count
		c.slip(ben, time.December, nil)
		if card := c.card(ben); !slices.Equal(card.Missing, []int{11}) || card.NotReady != "The pay of November is missing" {
			t.Errorf("joined in November: missing %v, %q", card.Missing, card.NotReady)
		}

		dan := c.person("Dan", "2026-12-01")
		c.slip(dan, time.December, func(p *ent.PayslipCreate) { p.SetApprovalStatus("pending") })
		if card := c.card(dan); card.Ready || !slices.Equal(card.Waiting, []int{12}) || card.Total.Gross.IsPositive() {
			t.Errorf("a payroll that is not approved is on the card: %+v", card)
		}

		consultant := c.person("Con", "2026-12-01")
		c.slip(consultant, time.December, func(p *ent.PayslipCreate) { p.SetPayType("consultant") })
		if _, err := c.svc.One(c.ctx, c.id, 2026, consultant); !refused(err) {
			t.Errorf("a consultant has a card: %v", err)
		}

		// Somebody who left needs the card for the next employer before the year is over.
		cat := c.person("Cat", "2026-11-01")
		c.slip(cat, time.November, nil)
		last := c.slip(cat, time.December, nil)
		c.orm.EmployeeExit.Create().SetTenantID(c.id).SetEmployeeID(cat).SetKind("resignation").SetLastWorkingDay(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)).
			SetFinalPayslipID(last.ID).SetStatus(employeeexit.StatusClosed).SaveX(c.ctx)
		eve := c.person("Eve", "2026-12-01")
		c.slip(eve, time.December, nil)
		now := c.clock
		c.clock = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
		if card := c.card(cat); !card.Ready {
			t.Errorf("the card of somebody who left: %q", card.NotReady)
		}
		if card := c.card(eve); card.Ready || card.NotReady != "The year is not over yet" {
			t.Errorf("a card before the year is over: ready %v, %q", card.Ready, card.NotReady)
		}
		c.clock = now
		if !c.card(eve).Ready {
			t.Error("not ready after the year")
		}

		all, err := c.svc.List(c.ctx, c.id, 2026, people.Filter{})
		if err != nil || len(all) != 5 {
			t.Fatalf("%d cards, %v, want 5", len(all), err)
		}
		if found, err := c.svc.List(c.ctx, c.id, 2026, people.Filter{Search: "eve"}); err != nil || len(found) != 1 || found[0].EmployeeID != eve {
			t.Errorf("searched: %v %v", found, err)
		}
		if years, err := c.svc.Years(c.ctx, c.id, eve); err != nil || !slices.Equal(years, []int{2027, 2026}) {
			t.Errorf("years %v, %v", years, err)
		}
	})
}

// The columns of payslips that are not plain: pay below the tax threshold, a benefit that is not cash,
// a per diem, a pension scheme and a lump sum of final pay.
func TestIntegration_TaxCardColumns(t *testing.T) {
	c := newCompany(t)
	line := func(p *ent.Payslip, section, code, amount, taxable string) {
		c.orm.PayslipLine.Create().SetTenantID(c.id).SetPayslipID(p.ID).SetSection(section).SetCode(code).SetLabel(code).
			SetCashAmount(d(amount)).SetTaxableAmount(d(taxable)).SetTaxable(taxable != "0").SaveX(c.ctx)
	}
	one := func(name string, change func(*ent.PayslipCreate)) (*ent.Payslip, func() Amounts) {
		who := c.person(name, "2026-12-01")
		return c.slip(who, time.December, change), func() Amounts { return c.card(who).Months[11].Amounts }
	}

	_, low := one("Low", func(p *ent.PayslipCreate) {
		p.SetGrossPay(d("20000")).SetNssfEmployeeTier2(d("660")).SetShifOrNhifContribution(d("550")).SetHousingLevy(d("300")).SetTaxablePay(d("17950")).SetPaye(d("0"))
	})
	c.columns("below the threshold", low(), map[string]string{"D": "20000", "J": "2050", "K": "17950", "L": "1795", "M": "2400", "O": "0"})

	_, car := one("Car", func(p *ent.PayslipCreate) { p.SetTaxablePay(d("54875")).SetPaye(d("8845.85")) })
	c.columns("a company car", car(), map[string]string{"A": "50000", "B": "10000", "D": "60000", "J": "5125", "K": "54875", "L": "11245.85", "O": "8845.85"})

	trip, perDiem := one("Trip", func(p *ent.PayslipCreate) { p.SetGrossPay(d("58000")) })
	line(trip, "earning_cash", "per_diem", "8000", "0")
	c.columns("a per diem", perDiem(), map[string]string{"A": "50000", "B": "0", "D": "50000", "K": "44875"})

	// NSSF 3,000 and a scheme of 20,000: only 12,000 of the scheme was deductible (30% of 50,000).
	fund, pension := one("Fund", func(p *ent.PayslipCreate) {
		p.SetPensionDeduction(d("12000")).SetTaxablePay(d("32875")).SetPaye(d("2245.85"))
	})
	line(fund, "deduction_after_tax", "pension", "20000", "0")
	c.columns("a pension scheme", pension(), map[string]string{"A": "50000", "E1": "15000", "E2": "23000", "J": "17125", "K": "32875", "O": "2245.85"})

	left, lump := one("Left", func(p *ent.PayslipCreate) { p.SetGrossPay(d("80000")).SetPaye(d("14845.85")) })
	line(left, "earning_cash", "severance", "30000", "0")
	line(left, "tax", "paye_lump_sum", "9000", "30000")
	c.columns("a lump sum of final pay", lump(), map[string]string{"A": "50000", "D": "50000", "K": "44875", "O": "5845.85"})
}

func TestIntegration_TaxCardReminders(t *testing.T) {
	c := newCompany(t)
	ann := c.person("Ann", "2026-12-01")
	c.slip(ann, time.December, nil)
	first, err := c.svc.Ensure(c.ctx, c.id, 2026, ann)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.svc.Ensure(c.ctx, c.id, 2026, ann); err != nil || again[ann] != first[ann] {
		t.Fatalf("stored twice: %v %v, %v", first, again, err)
	}
	claim := func(days int) bool {
		t.Helper()
		ok, err := c.svc.ClaimReminder(c.ctx, c.card(ann), days)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !claim(30) || claim(30) || !claim(7) || claim(30) {
		t.Error("each reminder goes out once, in order")
	}
	before := c.card(ann)
	if !claim(1) {
		t.Fatal("the last reminder was not free")
	}
	if err := c.svc.ReturnReminder(c.ctx, before, 1); err != nil {
		t.Fatal(err)
	}
	if !claim(1) {
		t.Error("a reminder that failed is not tried again")
	}

	if err := c.svc.SetFiled(c.ctx, c.id, 2026, ann, true); err != nil {
		t.Fatal(err)
	}
	if c.card(ann).FiledAt == nil || claim(0) {
		t.Error("somebody who filed is reminded")
	}
	if err := c.svc.SetFiled(c.ctx, c.id, 2026, ann, false); err != nil || c.card(ann).FiledAt != nil {
		t.Errorf("taken back: %v", err)
	}
	if err := c.svc.SetFiled(c.ctx, c.id, 2020, ann, true); !refused(err) {
		t.Errorf("a year without pay: %v", err)
	}
}

func TestMonthNames(t *testing.T) {
	for want, months := range map[string][]int{
		"":                               {},
		"March":                          {3},
		"March and April":                {3, 4},
		"January to March":               {1, 2, 3},
		"January to March, May and July": {1, 2, 3, 5, 7},
		"January, February and August":   {1, 2, 8},
		"January to November":            {1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
	} {
		if got := monthNames(months); got != want {
			t.Errorf("%v = %q, want %q", months, got, want)
		}
	}
}
