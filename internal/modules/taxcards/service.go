package taxcards

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/ent/taxcard"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Service makes the cards and keeps what is stored about them: the months HR entered, whether the
// person filed, and the last reminder.
type Service struct {
	orm   *ent.Client
	rules Rules
	now   func() time.Time
	// employerPIN is nil where nobody asks for it.
	employerPIN func(ctx context.Context, tenantID uuid.UUID) (string, error)
}

func NewService(orm *ent.Client, rules Rules) *Service {
	return &Service{orm: orm, rules: rules, now: func() time.Time { return time.Now().UTC() }}
}

// WithClock makes the service take the time from now.
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// WithEmployerPIN makes the cards carry the company's own tax PIN. A card without it is not ready: iTax
// asks for the PIN of the employer next to the pay.
func (s *Service) WithEmployerPIN(pin func(ctx context.Context, tenantID uuid.UUID) (string, error)) *Service {
	s.employerPIN = pin
	return s
}

// Card is one person's card of a year of income.
type Card struct {
	ID         uuid.UUID `json:"-"` // of the stored row, zero while nothing is stored
	EmployeeID uuid.UUID `json:"employee_id"`
	Name       string    `json:"employee_name"`
	Number     string    `json:"employee_number"`
	FirstNames string    `json:"-"`
	LastName   string    `json:"-"`
	TaxPIN     string    `json:"kra_pin"`
	// EmployerPIN is the company's. NoEmployerPIN says that the card waits for nothing else.
	EmployerPIN   string `json:"employer_pin"`
	NoEmployerPIN bool   `json:"no_employer_pin,omitempty"`
	Year          int    `json:"year"`
	Figures
	// Missing are the months somebody still has to enter, Waiting those whose payroll is not approved.
	Missing []int `json:"missing_months"`
	Waiting []int `json:"waiting_months"`
	// Ready says that the card is complete: the person's year is over and every month has its figures.
	Ready        bool       `json:"ready"`
	NotReady     string     `json:"not_ready,omitempty"`
	FiledAt      *time.Time `json:"filed_at"`
	RemindedDays *int       `json:"-"`
}

// List makes the cards of a year for the people a filter names. Somebody has a card when the company
// paid them as an employee in that year, or HR entered a month.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, year int, who people.Filter) ([]Card, error) {
	return s.load(ctx, tenantID, year, func(column string) func(*entsql.Selector) { return who.On(tenantID, column) })
}

// Of makes the cards of some employees. Whoever has none is left out.
func (s *Service) Of(ctx context.Context, tenantID uuid.UUID, year int, staff ...uuid.UUID) ([]Card, error) {
	return s.load(ctx, tenantID, year, only(staff...))
}

// One is a person's card. Somebody who was not paid in the year has none.
func (s *Service) One(ctx context.Context, tenantID uuid.UUID, year int, employeeID uuid.UUID) (*Card, error) {
	cards, err := s.Of(ctx, tenantID, year, employeeID)
	if err != nil {
		return nil, err
	}
	if len(cards) == 0 {
		return nil, refuse.Because("there is no pay on record for %d", year)
	}
	return &cards[0], nil
}

// ByID makes the cards behind stored rows.
func (s *Service) ByID(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) ([]Card, error) {
	rows, err := s.orm.TaxCard.Query().Where(taxcard.TenantID(tenantID), taxcard.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("tax cards: load: %w", err)
	}
	byYear := map[int][]uuid.UUID{}
	for _, r := range rows {
		byYear[r.Year] = append(byYear[r.Year], r.EmployeeID)
	}
	var out []Card
	for year, staff := range byYear {
		cards, err := s.Of(ctx, tenantID, year, staff...)
		if err != nil {
			return nil, err
		}
		out = append(out, cards...)
	}
	return out, nil
}

// scope narrows a query to some employees, given the column that holds the employee id.
type scope func(column string) func(*entsql.Selector)

func only(ids ...uuid.UUID) scope {
	list := make([]any, len(ids))
	for i, id := range ids {
		list[i] = id
	}
	return func(column string) func(*entsql.Selector) {
		return func(q *entsql.Selector) { q.Where(entsql.In(q.C(column), list...)) }
	}
}

func (s *Service) load(ctx context.Context, tenantID uuid.UUID, year int, who scope) ([]Card, error) {
	from := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	slips, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.DeleteStatus(false), payslip.PayrollStatus("complete"),
		payslip.PaymentPeriodGTE(from), payslip.PaymentPeriodLT(from.AddDate(1, 0, 0)), payslip.PayTypeNEQ(payroll.PayTypeConsultant),
		predicate.Payslip(who(payslip.FieldEmployeeID))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("tax cards: payslips: %w", err)
	}
	rows, err := s.orm.TaxCard.Query().Where(taxcard.TenantID(tenantID), taxcard.Year(year),
		predicate.TaxCard(who(taxcard.FieldEmployeeID))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("tax cards: load: %w", err)
	}
	var released []*ent.Payslip
	waiting := map[uuid.UUID]map[int]bool{}
	for _, p := range slips {
		if payroll.IsReleased(p) {
			released = append(released, p)
			continue
		}
		if waiting[p.EmployeeID] == nil {
			waiting[p.EmployeeID] = map[int]bool{}
		}
		waiting[p.EmployeeID][int(p.PaymentPeriod.UTC().Month())] = true
	}
	stored, entered := map[uuid.UUID]*ent.TaxCard{}, map[uuid.UUID]map[int]schema.TaxCardMonth{}
	for _, r := range rows {
		stored[r.EmployeeID] = r
		if len(r.Earlier) > 0 {
			entered[r.EmployeeID] = r.Earlier
		}
	}
	figures, err := Build(ctx, s.orm, s.rules, tenantID, year, released, entered)
	if err != nil {
		return nil, err
	}
	for id := range waiting {
		if figures[id] == nil {
			figures[id] = emptyYear()
		}
	}
	if len(figures) == 0 {
		return nil, nil
	}
	ids := slices.Collect(maps.Keys(figures))
	terms, err := s.terms(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	var employer string
	if s.employerPIN != nil {
		if employer, err = s.employerPIN(ctx, tenantID); err != nil {
			return nil, fmt.Errorf("tax cards: the company's tax PIN: %w", err)
		}
	}
	var out []Card
	for some := range slices.Chunk(ids, 1000) {
		staff, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(some...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("tax cards: employees: %w", err)
		}
		for _, e := range staff {
			c := Card{EmployeeID: e.ID, Name: people.FullName(e), LastName: strings.TrimSpace(e.LastName),
				TaxPIN: strings.ToUpper(strings.TrimSpace(e.PinNo)), EmployerPIN: employer, Year: year, Figures: *figures[e.ID]}
			if e.EmployeeNumber != nil {
				c.Number = *e.EmployeeNumber
			}
			c.FirstNames = strings.TrimSpace(strings.TrimSuffix(c.Name, c.LastName))
			if r := stored[e.ID]; r != nil {
				c.ID, c.FiledAt, c.RemindedDays = r.ID, r.FiledAt, r.RemindedDays
			}
			if c.TaxPIN == "" {
				c.Checks = append(c.Checks, "No KRA PIN on record: nobody can file without it")
			}
			c.complete(terms[e.ID], waiting[e.ID], s.now())
			if c.Ready && s.employerPIN != nil && employer == "" {
				c.Ready, c.NoEmployerPIN, c.NotReady = false, true, "The KRA PIN of the company is not set"
			}
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Card) int {
		if n := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); n != 0 {
			return n
		}
		return strings.Compare(a.Number, b.Number)
	})
	return out, nil
}

// term is when somebody worked for the company, as far as it is on record.
type term struct {
	joined, left *time.Time
	finalPay     bool // the final pay of somebody who left is calculated
}

func (s *Service) terms(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]term, error) {
	out := make(map[uuid.UUID]term, len(ids))
	for some := range slices.Chunk(ids, 1000) {
		jobs, err := s.orm.HRDetails.Query().Where(hrdetails.TenantID(tenantID), hrdetails.EmployeeIDIn(some...), hrdetails.DateJoinedNotNil()).
			Order(ent.Asc(hrdetails.FieldCreatedAt)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("tax cards: start dates: %w", err)
		}
		for _, j := range jobs {
			t := out[j.EmployeeID]
			t.joined = j.DateJoined
			out[j.EmployeeID] = t
		}
		exits, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeIDIn(some...),
			employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed)).Order(ent.Asc(employeeexit.FieldLastWorkingDay)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("tax cards: exits: %w", err)
		}
		for _, x := range exits {
			t := out[x.EmployeeID]
			if t.joined != nil && x.LastWorkingDay.Before(*t.joined) {
				continue // from an earlier employment
			}
			t.left, t.finalPay = &x.LastWorkingDay, x.FinalPayslipID != nil
			out[x.EmployeeID] = t
		}
	}
	return out, nil
}

// complete marks the months without figures and decides whether the card can go out. A month counts once
// it is over, from the start date to the last working day. Without a start date the whole year counts:
// HR then enters the pay, or says that the person was not employed.
func (c *Card) complete(t term, waiting map[int]bool, now time.Time) {
	c.Missing, c.Waiting = []int{}, []int{}
	over := !now.Before(time.Date(c.Year+1, 1, 1, 0, 0, 0, 0, time.UTC))
	if t.left != nil && t.left.Year() == c.Year && t.left.Before(now.AddDate(0, 0, -1)) && t.finalPay {
		over = true // somebody who left needs the card for the next employer, not only after the year
	}
	paid := false
	for i := range c.Months {
		m := &c.Months[i]
		start := time.Date(c.Year, time.Month(m.Month), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 1, 0)
		employed := (t.joined == nil || t.joined.Before(end)) && (t.left == nil || !t.left.Before(start))
		switch {
		case waiting[m.Month]:
			c.Waiting = append(c.Waiting, m.Month)
			if m.Source == None {
				m.Source = Waiting
			}
		case m.Source == None && employed && !now.Before(end):
			m.Source = Missing
			c.Missing = append(c.Missing, m.Month)
		}
		paid = paid || m.Source == FromPayslip || m.Source == Entered
	}
	switch {
	case len(c.Waiting) > 0:
		c.NotReady = "The payroll of " + monthNames(c.Waiting) + " is not approved yet"
	case len(c.Missing) > 0:
		c.NotReady = "The pay of " + monthNames(c.Missing) + " is missing"
	case !over:
		c.NotReady = "The year is not over yet"
	case !paid:
		c.NotReady = "Nothing was paid in " + strconv.Itoa(c.Year)
	default:
		c.Ready = true
	}
}

// monthNames writes months out: "January to March and May".
func monthNames(months []int) string {
	var parts []string
	for i := 0; i < len(months); {
		j := i
		for j+1 < len(months) && months[j+1] == months[j]+1 {
			j++
		}
		first, last := time.Month(months[i]).String(), time.Month(months[j]).String()
		switch j - i {
		case 0:
			parts = append(parts, first)
		case 1:
			parts = append(parts, first, last)
		default:
			parts = append(parts, first+" to "+last)
		}
		i = j + 1
	}
	if n := len(parts); n > 1 {
		return strings.Join(parts[:n-1], ", ") + " and " + parts[n-1]
	}
	return strings.Join(parts, "")
}

// Years are the years somebody can have a card for, newest first: from the first pay on record to now.
func (s *Service) Years(ctx context.Context, tenantID uuid.UUID, employeeID uuid.UUID) ([]int, error) {
	now := s.now().Year()
	first := now
	p, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.EmployeeID(employeeID), payslip.DeleteStatus(false),
		payslip.PayTypeNEQ(payroll.PayTypeConsultant), payslip.PaymentPeriodNotNil()).Order(ent.Asc(payslip.FieldPaymentPeriod)).First(ctx)
	if err == nil {
		first = min(first, p.PaymentPeriod.UTC().Year())
	} else if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("tax cards: first payslip: %w", err)
	}
	c, err := s.orm.TaxCard.Query().Where(taxcard.TenantID(tenantID), taxcard.EmployeeID(employeeID)).Order(ent.Asc(taxcard.FieldYear)).First(ctx)
	if err == nil {
		first = min(first, c.Year)
	} else if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("tax cards: first year: %w", err)
	}
	out := make([]int, 0, now-first+1)
	for y := now; y >= first; y-- {
		out = append(out, y)
	}
	return out, nil
}

// Ensure stores a row for each person's card where there is none, and returns the ids of the rows by
// employee. The e-mails about a card refer to its row.
func (s *Service) Ensure(ctx context.Context, tenantID uuid.UUID, year int, staff ...uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	out := make(map[uuid.UUID]uuid.UUID, len(staff))
	for some := range slices.Chunk(staff, 1000) {
		rows := make([]*ent.TaxCardCreate, len(some))
		for i, id := range some {
			rows[i] = s.orm.TaxCard.Create().SetTenantID(tenantID).SetEmployeeID(id).SetYear(year)
		}
		err := s.orm.TaxCard.CreateBulk(rows...).OnConflictColumns(taxcard.FieldTenantID, taxcard.FieldEmployeeID, taxcard.FieldYear).Ignore().Exec(ctx)
		if err != nil {
			return nil, fmt.Errorf("tax cards: store: %w", err)
		}
		found, err := s.orm.TaxCard.Query().Where(taxcard.TenantID(tenantID), taxcard.Year(year), taxcard.EmployeeIDIn(some...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("tax cards: load: %w", err)
		}
		for _, r := range found {
			out[r.EmployeeID] = r.ID
		}
	}
	return out, nil
}

// Entry is what HR enters about one person: figures by month (1 to 12). A month with null is removed.
type Entry struct {
	EmployeeID uuid.UUID                    `json:"employee_id"`
	Months     map[int]*schema.TaxCardMonth `json:"months"`
}

// firstYear is the oldest year that can be entered: KRA asks for records of five years, and this leaves room.
const firstYear = 2015

// SaveEarlier keeps the months of a year that were paid before the payroll was here. Nothing is stored
// when one of them cannot be right.
func (s *Service) SaveEarlier(ctx context.Context, tenantID uuid.UUID, year int, entries []Entry, by uuid.UUID) error {
	now := s.now()
	if year < firstYear || year > now.Year() {
		return refuse.Because("the year must be between %d and %d", firstYear, now.Year())
	}
	if len(entries) == 0 || len(entries) > 500 {
		return refuse.Because("send between 1 and 500 people at a time")
	}
	ids := make([]uuid.UUID, len(entries))
	for i, e := range entries {
		ids[i] = e.EmployeeID
	}
	staff, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(ids...), employee.Deleted(false)).All(ctx)
	if err != nil {
		return fmt.Errorf("tax cards: employees: %w", err)
	}
	names := make(map[uuid.UUID]string, len(staff))
	for _, e := range staff {
		names[e.ID] = people.FullName(e)
	}
	from := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	slips, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.DeleteStatus(false), payslip.PayrollStatus("complete"),
		payslip.EmployeeIDIn(ids...), payslip.PaymentPeriodGTE(from), payslip.PaymentPeriodLT(from.AddDate(1, 0, 0)),
		payslip.PayTypeNEQ(payroll.PayTypeConsultant)).All(ctx)
	if err != nil {
		return fmt.Errorf("tax cards: payslips: %w", err)
	}
	type month struct {
		who uuid.UUID
		n   int
	}
	paid := map[month]bool{}
	for _, p := range slips {
		paid[month{p.EmployeeID, int(p.PaymentPeriod.UTC().Month())}] = true
	}
	for _, e := range entries {
		name, ok := names[e.EmployeeID]
		if !ok {
			return refuse.Because("one of the people is not on the staff list; reload the page")
		}
		for n, m := range e.Months {
			if n < 1 || n > 12 {
				return refuse.Because("%d is not a month", n)
			}
			if m == nil {
				continue
			}
			label := time.Month(n).String()
			if time.Date(year, time.Month(n), 1, 0, 0, 0, 0, time.UTC).After(now) {
				return refuse.Because("%s %d has not started yet", label, year)
			}
			if paid[month{e.EmployeeID, n}] {
				return refuse.Because("%s has a payslip for %s: the card takes its figures from there", name, label)
			}
			if why := wrong(*m); why != "" {
				return refuse.Because("%s, %s: %s", name, label, why)
			}
		}
	}
	rows, err := s.Ensure(ctx, tenantID, year, ids...)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *ent.Tx) error {
		for _, e := range entries {
			row, err := tx.TaxCard.Query().Where(taxcard.ID(rows[e.EmployeeID])).ForUpdate().Only(ctx)
			if err != nil {
				return fmt.Errorf("tax cards: load: %w", err)
			}
			months := maps.Clone(row.Earlier)
			if months == nil {
				months = map[int]schema.TaxCardMonth{}
			}
			for n, m := range e.Months {
				switch {
				case m == nil:
					delete(months, n)
				case m.NotPaid:
					months[n] = schema.TaxCardMonth{NotPaid: true}
				default:
					months[n] = *m
				}
			}
			up := tx.TaxCard.UpdateOneID(row.ID).SetEarlier(months)
			if by != uuid.Nil {
				up = up.SetUpdatedBy(by)
			}
			if err := up.Exec(ctx); err != nil {
				return fmt.Errorf("tax cards: save: %w", err)
			}
		}
		return nil
	})
}

// most is above anything a month's pay can be, so a slip of the finger is caught.
var most = decimal.NewFromInt(100_000_000)

// wrong says why the figures of a month cannot be right.
func wrong(m schema.TaxCardMonth) string {
	if m.NotPaid {
		return ""
	}
	gross := m.Basic.Add(m.Benefits).Add(m.Quarters)
	taken := decimal.Zero
	for _, v := range []decimal.Decimal{m.Pension, m.HousingLevy, m.SHIF, m.Medical, m.Interest, m.PAYE} {
		taken = taken.Add(v)
	}
	for _, v := range []decimal.Decimal{m.Basic, m.Benefits, m.Quarters, m.Pension, m.HousingLevy, m.SHIF, m.Medical, m.Interest, m.InsuranceRelief, m.PAYE} {
		if v.IsNegative() {
			return "an amount cannot be below zero"
		}
		if v.GreaterThan(most) {
			return "an amount is too large"
		}
	}
	switch {
	case !gross.IsPositive():
		return "enter the pay, or mark the month as not paid"
	case taken.GreaterThan(gross):
		return "the deductions are more than the pay"
	}
	return ""
}

// SetFiled records that somebody filed their return, or takes it back. It stops the reminders.
func (s *Service) SetFiled(ctx context.Context, tenantID uuid.UUID, year int, employeeID uuid.UUID, filed bool) error {
	if _, err := s.One(ctx, tenantID, year, employeeID); err != nil {
		return err
	}
	rows, err := s.Ensure(ctx, tenantID, year, employeeID)
	if err != nil {
		return err
	}
	up := s.orm.TaxCard.UpdateOneID(rows[employeeID])
	if filed {
		up = up.SetFiledAt(s.now())
	} else {
		up = up.ClearFiledAt()
	}
	if err := up.Exec(ctx); err != nil {
		return fmt.Errorf("tax cards: filed: %w", err)
	}
	return nil
}

// ClaimReminder takes the reminder that goes out a number of days before the deadline. It returns false
// when somebody filed meanwhile or the reminder is out already, so two pods never remind twice.
func (s *Service) ClaimReminder(ctx context.Context, c Card, days int) (bool, error) {
	n, err := s.orm.TaxCard.Update().Where(taxcard.ID(c.ID), taxcard.FiledAtIsNil(),
		taxcard.Or(taxcard.RemindedDaysIsNil(), taxcard.RemindedDaysGT(days))).SetRemindedDays(days).Save(ctx)
	if err != nil {
		return false, fmt.Errorf("tax cards: take a reminder: %w", err)
	}
	return n > 0, nil
}

// ReturnReminder puts a reminder back that could not be sent.
func (s *Service) ReturnReminder(ctx context.Context, c Card, days int) error {
	up := s.orm.TaxCard.Update().Where(taxcard.ID(c.ID), taxcard.RemindedDays(days))
	if c.RemindedDays == nil {
		up = up.ClearRemindedDays()
	} else {
		up = up.SetRemindedDays(*c.RemindedDays)
	}
	if err := up.Exec(ctx); err != nil {
		return fmt.Errorf("tax cards: put a reminder back: %w", err)
	}
	return nil
}

func (s *Service) inTx(ctx context.Context, fn func(tx *ent.Tx) error) error {
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("tax cards: begin: %w", err)
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("tax cards: commit: %w", err)
	}
	return nil
}
