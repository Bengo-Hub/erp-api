package leave

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

func days(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func testBook(year int, rule string) *yearBook {
	return &yearBook{year: year, rules: DaysRules{FirstYear: rule}, joined: map[uuid.UUID]time.Time{},
		given:    map[int]map[personType]decimal.Decimal{year: {}, year - 1: {}},
		balances: map[int]map[personType]*ent.LeaveBalance{year: {}, year - 1: {}}}
}

// TestDaysOfTheFirstYear: annual leave is earned month by month in the year somebody joins, other leave
// is there from the start, and what HR set for a person always counts.
func TestDaysOfTheFirstYear(t *testing.T) {
	annual := &ent.LeaveCategory{ID: uuid.New(), IsPaid: true, AllowCarryover: true, DefaultAnnualDays: days("21")}
	sick := &ent.LeaveCategory{ID: uuid.New(), IsPaid: true, DefaultAnnualDays: days("14")}
	p := personType{uuid.New(), annual.ID}
	for _, c := range []struct {
		name, joined, rule string
		cat                *ent.LeaveCategory
		want               string
	}{
		{"no start date", "", FirstYearByMonth, annual, "21"},
		{"joined before", "2025-12-31", FirstYearByMonth, annual, "21"},
		{"first of January", "2026-01-01", FirstYearByMonth, annual, "21"},
		{"first of April", "2026-04-01", FirstYearByMonth, annual, "15.75"},
		{"middle of June", "2026-06-15", FirstYearByMonth, annual, "10.5"},
		{"less than a month", "2026-12-02", FirstYearByMonth, annual, "0"},
		{"joins next year", "2027-02-01", FirstYearFull, annual, "0"},
		{"full from the start", "2026-12-02", FirstYearFull, annual, "21"},
		{"sick leave", "2026-12-02", FirstYearByMonth, sick, "14"},
	} {
		b := testBook(2026, c.rule)
		if c.joined != "" {
			b.joined[p.employee], _ = time.Parse(time.DateOnly, c.joined)
		}
		if got := b.ownDays(personType{p.employee, c.cat.ID}, c.cat, 2026); !got.Equal(days(c.want)) {
			t.Errorf("%s: %s days, want %s", c.name, got, c.want)
		}
		b.given[2026][personType{p.employee, c.cat.ID}] = days("8")
		if got := b.ownDays(personType{p.employee, c.cat.ID}, c.cat, 2026); !got.Equal(days("8")) {
			t.Errorf("%s: what HR set gives %s days", c.name, got)
		}
	}
}

// TestDaysBroughtForward: up to the limit, never more than the first year really gave, and never a
// debt.
func TestDaysBroughtForward(t *testing.T) {
	for _, c := range []struct {
		name, joined, left, taken, limit, want string
	}{
		{"up to the limit", "2024-03-01", "12", "9", "5", "5"},
		{"less than the limit", "2024-03-01", "3.5", "17.5", "5", "3.5"},
		{"no limit", "", "12", "9", "0", "12"},
		{"start date entered late", "2026-12-02", "21", "0", "5", "0"},
		{"first year, some taken", "2026-09-01", "18", "3", "5", "4"},
		{"took more than earned", "2026-11-01", "17", "4", "5", "0"},
		{"joined this year", "2027-01-04", "21", "0", "5", "0"},
	} {
		cat := &ent.LeaveCategory{ID: uuid.New(), IsPaid: true, AllowCarryover: true, DefaultAnnualDays: days("21"), MaxCarryoverDays: days(c.limit)}
		p := personType{uuid.New(), cat.ID}
		b := testBook(2027, FirstYearByMonth)
		if c.joined != "" {
			b.joined[p.employee], _ = time.Parse(time.DateOnly, c.joined)
		}
		b.balances[2026][p] = &ent.LeaveBalance{DaysRemaining: days(c.left), DaysTaken: days(c.taken)}
		if got := b.carried(p, cat); !got.Equal(days(c.want)) {
			t.Errorf("%s: %s days, want %s", c.name, got, c.want)
		}
		cat.AllowCarryover = false
		if got := b.carried(p, cat); !got.IsZero() {
			t.Errorf("%s: %s days although the type does not carry over", c.name, got)
		}
	}
}
