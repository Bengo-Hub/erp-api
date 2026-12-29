package finalpay

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func d(y int, m time.Month, day int) time.Time { return time.Date(y, m, day, 0, 0, 0, 0, time.UTC) }

func ptr(t time.Time) *time.Time { return &t }

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func find(lines []Line, code string) *Line {
	for i := range lines {
		if lines[i].Code == code {
			return &lines[i]
		}
	}
	return nil
}

func wantLine(t *testing.T, lines []Line, code, amount string) Line {
	t.Helper()
	l := find(lines, code)
	if l == nil {
		t.Fatalf("no %s line in %+v", code, lines)
	}
	if !l.Amount.Equal(dec(amount)) {
		t.Fatalf("%s: got %s, want %s (%s)", code, l.Amount, amount, l.Note)
	}
	return *l
}

func TestCompletedYearsAndMonths(t *testing.T) {
	for _, c := range []struct {
		from, to time.Time
		years    int
	}{
		{d(2020, 3, 1), d(2026, 2, 28), 5},
		{d(2020, 3, 1), d(2026, 3, 1), 6},
		{d(2026, 3, 1), d(2025, 3, 1), 0},
		{d(2024, 2, 29), d(2025, 2, 28), 0},
	} {
		if got := CompletedYears(c.from, c.to); got != c.years {
			t.Errorf("years %s to %s: got %d, want %d", c.from, c.to, got, c.years)
		}
	}
	for _, c := range []struct {
		from, last time.Time
		months     int
	}{
		{d(2026, 1, 1), d(2026, 6, 30), 6},
		{d(2026, 1, 1), d(2026, 6, 29), 5},
		{d(2026, 1, 15), d(2026, 3, 14), 2},
		{d(2026, 1, 15), d(2026, 3, 13), 1},
		{d(2026, 1, 1), d(2026, 12, 31), 12},
		{d(2026, 5, 1), d(2026, 4, 1), 0},
	} {
		if got := CompletedMonths(c.from, c.last); got != c.months {
			t.Errorf("months %s to %s: got %d, want %d", c.from, c.last, got, c.months)
		}
	}
}

func TestEmployedDays(t *testing.T) {
	dec31 := d(2026, 12, 1)
	for name, c := range map[string]struct {
		joined, last *time.Time
		employed     int
	}{
		"whole month":            {nil, nil, 31},
		"joined on the 20th":     {ptr(d(2026, 12, 20)), nil, 12},
		"left on the 15th":       {nil, ptr(d(2026, 12, 15)), 15},
		"joined and left inside": {ptr(d(2026, 12, 10)), ptr(d(2026, 12, 12)), 3},
		"left the month before":  {nil, ptr(d(2026, 11, 30)), 0},
		"starts next month":      {ptr(d(2027, 1, 4)), nil, 0},
		"left on the last day":   {nil, ptr(d(2026, 12, 31)), 31},
	} {
		got, total := EmployedDays(dec31, c.joined, c.last)
		if got != c.employed || total != 31 {
			t.Errorf("%s: got %d of %d, want %d of 31", name, got, total, c.employed)
		}
	}
}

func TestEarnedLeave(t *testing.T) {
	s := DefaultSettings()
	// 21 days a year, 3 brought forward, six full months worked.
	if got := EarnedLeave(s, dec("21"), dec("3"), ptr(d(2020, 1, 1)), d(2026, 6, 30)); !got.Equal(dec("13.5")) {
		t.Errorf("got %s, want 13.5", got)
	}
	// No entitlement set: the law's 1.75 days for each completed month since joining.
	if got := EarnedLeave(s, decimal.Zero, decimal.Zero, ptr(d(2026, 3, 1)), d(2026, 6, 30)); !got.Equal(dec("7")) {
		t.Errorf("got %s, want 7", got)
	}
}

func TestRedundancyWithoutNotice(t *testing.T) {
	lines := Propose(DefaultSettings(), Facts{Kind: KindRedundancy, MonthlySalary: dec("52000"),
		JoinedOn: ptr(d(2020, 1, 1)), LastDay: d(2026, 6, 30), UnusedLeave: dec("10.5"), PensionCovered: true})
	// A day is 52,000 / 26 = 2,000.
	leave := wantLine(t, lines, CodeLeave, "21000")
	notice := wantLine(t, lines, CodeNotice, "52000")
	severance := wantLine(t, lines, CodeSeverance, "180000") // 15 days x 6 years x 2,000
	if leave.Tax != TaxMonth || notice.Tax != TaxNextMonth || severance.Tax != TaxSpreadBack {
		t.Errorf("tax: leave %s, notice %s, severance %s", leave.Tax, notice.Tax, severance.Tax)
	}
	if find(lines, CodeService) != nil {
		t.Error("severance and service pay must not both be paid")
	}
}

func TestResignation(t *testing.T) {
	f := Facts{Kind: KindResignation, MonthlySalary: dec("30000"), JoinedOn: ptr(d(2023, 5, 10)),
		NoticeOn: ptr(d(2026, 6, 1)), LastDay: d(2026, 6, 16), PensionCovered: true}
	lines := Propose(DefaultSettings(), f)
	owed := wantLine(t, lines, CodeNoticeOwed, "15000") // 15 of 30 days served
	if !owed.Deduct || !owed.Optional {
		t.Errorf("notice a leaver owes must be a deduction HR adds on purpose: %+v", owed)
	}
	if len(lines) != 1 {
		t.Errorf("only the notice line expected: %+v", lines)
	}

	// Full notice given: nothing owed either way.
	f.NoticeOn = ptr(d(2026, 5, 1))
	if lines = Propose(DefaultSettings(), f); len(lines) != 0 {
		t.Errorf("no lines expected: %+v", lines)
	}

	// Outside NSSF and any pension scheme: service pay for three full years.
	f.PensionCovered = false
	wantLine(t, Propose(DefaultSettings(), f), CodeService, "51923.08") // 15 x 3 x 30,000/26
}

func TestDismissalAndMissingSalary(t *testing.T) {
	f := Facts{Kind: KindDismissal, MonthlySalary: dec("30000"), JoinedOn: ptr(d(2020, 5, 10)),
		LastDay: d(2026, 6, 16), UnusedLeave: dec("2")}
	lines := Propose(DefaultSettings(), f)
	if len(lines) != 1 || lines[0].Code != CodeLeave {
		t.Errorf("a summary dismissal pays the earned leave only: %+v", lines)
	}
	f.MonthlySalary = decimal.Zero
	if lines = Propose(DefaultSettings(), f); len(lines) != 0 {
		t.Errorf("without a salary nothing can be proposed: %+v", lines)
	}
	f.MonthlySalary, f.UnusedLeave = dec("30000"), dec("-4")
	if lines = Propose(DefaultSettings(), f); len(lines) != 0 {
		t.Errorf("leave taken in advance is not paid: %+v", lines)
	}
}

func TestValidate(t *testing.T) {
	if err := DefaultSettings().Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	low := DefaultSettings()
	low.SeveranceDaysPerYear = dec("10")
	if low.Validate() == nil {
		t.Error("severance below the legal minimum accepted")
	}
	if ValidateLines([]Line{{Code: CodeOther, Label: "Bonus", Amount: dec("10"), Tax: TaxMonth}}) != nil {
		t.Error("a good line was refused")
	}
	for name, l := range map[string]Line{
		"no name":   {Amount: dec("1"), Tax: TaxMonth},
		"no amount": {Label: "x", Tax: TaxMonth},
		"no tax":    {Label: "x", Amount: dec("1")},
	} {
		if ValidateLines([]Line{l}) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if ValidateLines([]Line{{Label: "Laptop", Amount: dec("1"), Deduct: true}}) != nil {
		t.Error("a deduction needs no tax treatment")
	}
}
