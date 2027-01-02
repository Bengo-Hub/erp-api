package leave

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/leavebalance"
	"github.com/Bengo-Hub/erp-api/internal/ent/leaveentitlement"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// How many days of earned leave a person gets for the calendar year they join in.
const (
	FirstYearByMonth = "by_month" // a twelfth of the year's days for each completed month
	FirstYearFull    = "full"     // the whole year's days from the first day
)

// DaysRules is how a company gives leave days.
type DaysRules struct {
	FirstYear string `json:"first_year"`
}

// DefaultDaysRules follows section 28 of the Employment Act: 21 working days come after twelve months
// of service, and a shorter time earns one and three quarter days for each completed month.
func DefaultDaysRules() DaysRules { return DaysRules{FirstYear: FirstYearByMonth} }

// Validate checks the rules before they are saved.
func (r DaysRules) Validate() error {
	if r.FirstYear != FirstYearByMonth && r.FirstYear != FirstYearFull {
		return errors.New("first_year must be by_month or full")
	}
	return nil
}

// DaysRulesSpec layers the rules: the platform default, then what the company changed.
var DaysRulesSpec = inherited.Spec[DaysRules]{Key: "leave.days", Default: DefaultDaysRules, Validate: DaysRules.Validate}

// DaysRules returns a company's rules with the source of each.
func (s *Service) DaysRules(ctx context.Context, tenantID uuid.UUID) (inherited.Record[DaysRules], error) {
	return DaysRulesSpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
}

// SaveDaysRules stores a change and counts the company's days of this year again.
func (s *Service) SaveDaysRules(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[DaysRules], error) {
	rec, err := DaysRulesSpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
	if err != nil {
		return rec, err
	}
	return rec, s.recount(ctx, tenantID)
}

// ResetDaysRules goes back to the platform's rules and counts this year's days again.
func (s *Service) ResetDaysRules(ctx context.Context, tenantID uuid.UUID) (inherited.Record[DaysRules], error) {
	rec, err := DaysRulesSpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
	if err != nil {
		return rec, err
	}
	return rec, s.recount(ctx, tenantID)
}

// recount applies changed rules to the current year at once. A change of the platform's rules
// reaches the companies with the daily run.
func (s *Service) recount(ctx context.Context, tenantID uuid.UUID) error {
	if tenantID == s.systemTenant {
		return nil
	}
	_, err := s.AccrueYear(ctx, tenantID, time.Now().UTC().Year())
	return err
}

// earned reports whether the days of a type are earned month by month: paid leave that carries over,
// which is annual leave. Sick, maternity or compassionate leave is a right to be away from the start.
func earned(cat *ent.LeaveCategory) bool { return cat.IsPaid && cat.AllowCarryover }

// personType is one person's use of one leave type.
type personType struct{ employee, category uuid.UUID }

// yearBook holds what decides the leave days of a year, for one person or a whole company. It is read
// once, so a run over a company does not ask the database for every person and type.
type yearBook struct {
	year     int
	rules    DaysRules
	joined   map[uuid.UUID]time.Time
	given    map[int]map[personType]decimal.Decimal // days HR set for a person, per year
	balances map[int]map[personType]*ent.LeaveBalance
}

// openYear reads the days of a year and of the year before it. Without employees it reads the company.
func (s *Service) openYear(ctx context.Context, c *ent.Client, tenantID uuid.UUID, year int, employeeIDs ...uuid.UUID) (*yearBook, error) {
	rules, err := DaysRulesSpec.Effective(ctx, c, s.systemTenant, tenantID)
	if err != nil {
		return nil, fmt.Errorf("leave: rules for days: %w", err)
	}
	b := &yearBook{year: year, rules: rules.Value, joined: map[uuid.UUID]time.Time{},
		given:    map[int]map[personType]decimal.Decimal{year: {}, year - 1: {}},
		balances: map[int]map[personType]*ent.LeaveBalance{year: {}, year - 1: {}}}

	hrs := c.HRDetails.Query().Where(hrdetails.TenantID(tenantID), hrdetails.DateJoinedNotNil())
	sets := c.LeaveEntitlement.Query().Where(leaveentitlement.TenantID(tenantID), leaveentitlement.YearIn(year, year-1))
	rows := c.LeaveBalance.Query().Where(leavebalance.TenantID(tenantID), leavebalance.YearIn(year, year-1))
	if len(employeeIDs) > 0 {
		hrs = hrs.Where(hrdetails.EmployeeIDIn(employeeIDs...))
		sets = sets.Where(leaveentitlement.EmployeeIDIn(employeeIDs...))
		rows = rows.Where(leavebalance.EmployeeIDIn(employeeIDs...))
	}
	joins, err := hrs.Order(ent.Asc(hrdetails.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("leave: start dates: %w", err)
	}
	for _, h := range joins {
		b.joined[h.EmployeeID] = *h.DateJoined
	}
	given, err := sets.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("leave: entitlements: %w", err)
	}
	for _, e := range given {
		b.given[e.Year][personType{e.EmployeeID, e.CategoryID}] = e.DaysEntitled
	}
	balances, err := rows.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("leave: balances: %w", err)
	}
	for _, r := range balances {
		b.balances[r.Year][personType{r.EmployeeID, r.CategoryID}] = r
	}
	return b, nil
}

// fullDays is what a person gets for a whole year of a type, and whether HR set it for them.
func (b *yearBook) fullDays(p personType, cat *ent.LeaveCategory, year int) (decimal.Decimal, bool) {
	if days, ok := b.given[year][p]; ok {
		return days, true
	}
	return cat.DefaultAnnualDays, false
}

// ownDays is what a person gets for the year itself, without days brought forward. Days HR set count
// as they are. Somebody without a start date counts as employed all year.
func (b *yearBook) ownDays(p personType, cat *ent.LeaveCategory, year int) decimal.Decimal {
	full, set := b.fullDays(p, cat, year)
	joined, known := b.joined[p.employee]
	if set || !known || joined.Year() < year {
		return full
	}
	if joined.Year() > year {
		return decimal.Zero
	}
	if b.rules.FirstYear == FirstYearFull || !earned(cat) {
		return full
	}
	months := finalpay.CompletedMonths(joined, time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC))
	return full.Mul(decimal.NewFromInt(int64(months))).Div(decimal.NewFromInt(12)).Round(2)
}

// carried is what a person brings into the year: the days left of the year before, up to the type's
// limit. A start date entered late lowers what the first year really gave, so the days left are
// counted again for somebody who joined in that year.
func (b *yearBook) carried(p personType, cat *ent.LeaveCategory) decimal.Decimal {
	last := b.balances[b.year-1][p]
	if !cat.AllowCarryover || last == nil {
		return decimal.Zero
	}
	left := last.DaysRemaining
	if joined, known := b.joined[p.employee]; known && joined.Year() >= b.year-1 {
		left = decimal.Min(left, b.ownDays(p, cat, b.year-1).Sub(last.DaysTaken))
	}
	if cat.MaxCarryoverDays.IsPositive() {
		left = decimal.Min(left, cat.MaxCarryoverDays)
	}
	return decimal.Max(left, decimal.Zero)
}

// entitled is everything a person may take in the year.
func (b *yearBook) entitled(p personType, cat *ent.LeaveCategory) decimal.Decimal {
	return b.ownDays(p, cat, b.year).Add(b.carried(p, cat))
}

// remaining is what a person may still take of a type in the year, and false when nobody set a limit:
// the type gives no days by itself and HR gave the person none. Before the daily run has written a
// row, as for a new employee or for leave booked into next year, it is counted the way the run would.
func (s *Service) remaining(ctx context.Context, c *ent.Client, tenantID, employeeID uuid.UUID, cat *ent.LeaveCategory, year int) (decimal.Decimal, bool, error) {
	b, err := s.openYear(ctx, c, tenantID, year, employeeID)
	if err != nil {
		return decimal.Zero, false, err
	}
	p := personType{employeeID, cat.ID}
	row := b.balances[year][p]
	if row != nil && !row.DaysEntitled.IsZero() {
		return row.DaysRemaining, true, nil
	}
	full, set := b.fullDays(p, cat, year)
	if !set && full.IsZero() {
		return decimal.Zero, false, nil
	}
	if !set {
		// Directors and shareholders the staff rules leave out have no days, and no limit.
		follows, err := s.followsLeave(ctx, c, tenantID, employeeID)
		if err != nil || !follows {
			return decimal.Zero, false, err
		}
	}
	left := b.entitled(p, cat)
	if row != nil {
		left = left.Sub(row.DaysTaken)
	}
	return left, true, nil
}

// followsLeave reports whether the leave rules give this person days.
func (s *Service) followsLeave(ctx context.Context, c *ent.Client, tenantID, employeeID uuid.UUID) (bool, error) {
	officers, err := employees.OfficerPaySpec.Effective(ctx, c, s.systemTenant, tenantID)
	if err != nil {
		return false, fmt.Errorf("leave: rules for directors: %w", err)
	}
	ok, err := c.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(employeeID),
		employees.UnderStaffRules(officers.Value.FollowLeave)).Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("leave: rules for directors: %w", err)
	}
	return ok, nil
}

// writeBalance brings one balance to the days a person is entitled to. Days taken stay, and the days
// left never go below zero. Nothing is written when nothing changed. A row somebody takes leave from at
// the same moment is left for the next run.
func (b *yearBook) writeBalance(ctx context.Context, c *ent.Client, tenantID uuid.UUID, p personType, entitled decimal.Decimal) error {
	row := b.balances[b.year][p]
	if row == nil {
		if err := newBalance(c, tenantID, p, b.year, entitled).Exec(ctx); err != nil {
			return fmt.Errorf("leave: create balance: %w", err)
		}
		return nil
	}
	left := decimal.Max(entitled.Sub(row.DaysTaken), decimal.Zero)
	if row.DaysEntitled.Equal(entitled) && row.DaysRemaining.Equal(left) {
		return nil
	}
	err := c.LeaveBalance.Update().Where(leavebalance.ID(row.ID), leavebalance.DaysTaken(row.DaysTaken)).
		SetDaysEntitled(entitled).SetDaysRemaining(left).Exec(ctx)
	if err != nil {
		return fmt.Errorf("leave: update balance: %w", err)
	}
	return nil
}

func newBalance(c *ent.Client, tenantID uuid.UUID, p personType, year int, entitled decimal.Decimal) *ent.LeaveBalanceCreate {
	return c.LeaveBalance.Create().SetTenantID(tenantID).SetEmployeeID(p.employee).SetCategoryID(p.category).
		SetYear(year).SetDaysEntitled(entitled).SetDaysTaken(decimal.Zero).SetDaysRemaining(entitled)
}
