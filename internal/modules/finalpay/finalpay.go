// Package finalpay works out what a person who leaves is still owed besides the salary for the days
// worked: unused leave, notice pay, severance and service pay, and what they owe for notice they did
// not give. It is pure arithmetic without a database; the exits module collects the facts, HR
// changes the proposal where needed, and the payroll run pays the confirmed lines.
//
// The rules follow the Kenyan Employment Act (Cap. 226): s.28(1)(b) leave earned for each completed
// month, s.35 notice and service pay, s.36 pay instead of notice (both ways), s.40(1)(e) to (g)
// redundancy. Every rate is a setting a company can change.
package finalpay

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Line codes. Each earning code is also a payroll component, so its levy treatment is configurable.
const (
	CodeLeave      = "final_leave_pay"
	CodeNotice     = "notice_pay"
	CodeSeverance  = "severance_pay"
	CodeService    = "service_pay"
	CodeOther      = "final_pay_other"
	CodeNoticeOwed = "notice_owed"
	CodeOtherOwed  = "final_deduction_other"
)

// IsEarning reports whether code is pay a person gets because the employment ends. Such pay is not
// a regular part of the salary, so by default only income tax counts it.
func IsEarning(code string) bool {
	switch code {
	case CodeLeave, CodeNotice, CodeSeverance, CodeService, CodeOther:
		return true
	}
	return false
}

// Kinds of exit.
const (
	KindResignation  = "resignation"
	KindTermination  = "termination"   // the employer ends it with notice
	KindDismissal    = "dismissal"     // summary dismissal
	KindRedundancy   = "redundancy"    // s.40
	KindContractEnd  = "contract_end"  // a fixed term that ran out
	KindProbationEnd = "probation_end" // ended during probation
	KindRetirement   = "retirement"
	KindMutual       = "mutual_agreement"
	KindDeath        = "death"
)

// Kinds lists every kind of exit in display order.
var Kinds = []string{KindResignation, KindTermination, KindDismissal, KindRedundancy, KindContractEnd,
	KindProbationEnd, KindRetirement, KindMutual, KindDeath}

// ValidKind reports whether k is a known kind of exit.
func ValidKind(k string) bool {
	for _, v := range Kinds {
		if v == k {
			return true
		}
	}
	return false
}

// How a line is taxed.
const (
	TaxMonth      = "month"       // with the salary of the month it is paid in
	TaxNextMonth  = "next_month"  // notice pay: as pay of the months after the exit
	TaxSpreadBack = "spread_back" // severance and service pay: over the years worked, at most five
	TaxNone       = "none"        // not taxed
)

// Settings are the rates a company can change; the platform's values apply until it does.
type Settings struct {
	// WorkingDaysPerMonth turns a monthly salary into a day's pay (leave, severance, service pay).
	WorkingDaysPerMonth decimal.Decimal `json:"working_days_per_month"`
	// LeaveDaysPerMonth is the leave earned for each completed month of the year when the person's
	// entitlement is not set (s.28: 1.75).
	LeaveDaysPerMonth decimal.Decimal `json:"leave_days_per_month"`
	// NoticeDays is the notice either side gives; 30 days are one month's pay.
	NoticeDays int `json:"notice_days"`
	// SeveranceDaysPerYear is paid for each completed year on redundancy (s.40: 15).
	SeveranceDaysPerYear decimal.Decimal `json:"severance_days_per_year"`
	// ServiceDaysPerYear is paid for each completed year to staff outside NSSF and any pension
	// scheme (s.35(5) leaves the terms to the contract; courts use 15).
	ServiceDaysPerYear decimal.Decimal `json:"service_days_per_year"`
}

// SixDayWeek reports whether the company's month of working days is that of a six day week (26)
// rather than a five day one (22).
func (s Settings) SixDayWeek() bool { return s.WorkingDaysPerMonth.GreaterThan(decimal.NewFromInt(24)) }

// How the month somebody joins or leaves in is paid (general HR setting partial_months).
const (
	PartMonthCalendar = "prorate_calendar"     // by calendar days employed
	PartMonthWorking  = "prorate_working_days" // by working days employed
	PartMonthFull     = "no_proration"         // the whole month
)

// ValidPartMonth reports whether v is a known way to pay part of a month.
func ValidPartMonth(v string) bool {
	return v == PartMonthCalendar || v == PartMonthWorking || v == PartMonthFull
}

// DefaultSettings are the platform's values.
func DefaultSettings() Settings {
	return Settings{
		WorkingDaysPerMonth:  decimal.NewFromInt(26),
		LeaveDaysPerMonth:    decimal.RequireFromString("1.75"),
		NoticeDays:           30,
		SeveranceDaysPerYear: decimal.NewFromInt(15),
		ServiceDaysPerYear:   decimal.NewFromInt(15),
	}
}

// Validate refuses rates that cannot be meant.
func (s Settings) Validate() error {
	switch {
	case s.WorkingDaysPerMonth.LessThan(decimal.NewFromInt(20)) || s.WorkingDaysPerMonth.GreaterThan(decimal.NewFromInt(31)):
		return errors.New("working days per month must be between 20 and 31")
	case s.NoticeDays < 0 || s.NoticeDays > 180:
		return errors.New("notice days must be between 0 and 180")
	case s.LeaveDaysPerMonth.IsNegative() || s.LeaveDaysPerMonth.GreaterThan(decimal.NewFromInt(10)):
		return errors.New("leave days per month must be between 0 and 10")
	case s.SeveranceDaysPerYear.LessThan(decimal.NewFromInt(15)) || s.SeveranceDaysPerYear.GreaterThan(decimal.NewFromInt(90)):
		return errors.New("severance must be between 15 days (the legal minimum) and 90 days a year")
	case s.ServiceDaysPerYear.IsNegative() || s.ServiceDaysPerYear.GreaterThan(decimal.NewFromInt(90)):
		return errors.New("service pay must be between 0 and 90 days a year")
	}
	return nil
}

// Facts is what the proposal needs to know about the person.
type Facts struct {
	Kind           string
	MonthlySalary  decimal.Decimal
	JoinedOn       *time.Time
	NoticeOn       *time.Time // when notice was given
	LastDay        time.Time
	UnusedLeave    decimal.Decimal // days earned and not taken; negative when taken in advance
	PensionCovered bool            // in NSSF or a registered pension or provident fund
}

// Line is one amount on the final pay.
type Line struct {
	Code   string          `json:"code"`
	Label  string          `json:"label"`
	Amount decimal.Decimal `json:"amount"`
	// Deduct takes the amount off instead of paying it.
	Deduct bool `json:"deduct,omitempty"`
	// Tax says how the line is taxed (Tax* constants); empty for a deduction.
	Tax string `json:"tax,omitempty"`
	// Note shows how the amount was worked out.
	Note string `json:"note,omitempty"`
	// Optional marks a proposal HR has to add on purpose (money the leaver would owe).
	Optional bool `json:"optional,omitempty"`
}

// Statement is the final pay kept on an exit.
type Statement struct {
	Lines []Line `json:"lines"`
	// LumpSumTax is the PAYE on the lines that are not taxed with the month's salary.
	LumpSumTax decimal.Decimal `json:"lump_sum_tax"`
	// LumpSumTaxNote shows how the tax was worked out, or that a person entered it.
	LumpSumTaxNote string     `json:"lump_sum_tax_note,omitempty"`
	ConfirmedAt    *time.Time `json:"confirmed_at,omitempty"`
	ConfirmedBy    *uuid.UUID `json:"confirmed_by,omitempty"`
}

// Confirmed reports whether HR released the statement to payroll.
func (s *Statement) Confirmed() bool { return s != nil && s.ConfirmedAt != nil }

// ValidateLines checks the lines HR sends: a known tax treatment, a label and a positive amount.
func ValidateLines(lines []Line) error {
	if len(lines) > 30 {
		return errors.New("a final pay can have at most 30 lines")
	}
	for i, l := range lines {
		if strings.TrimSpace(l.Label) == "" {
			return fmt.Errorf("line %d has no name", i+1)
		}
		if !l.Amount.IsPositive() {
			return fmt.Errorf("%s: the amount must be above zero", l.Label)
		}
		if l.Deduct {
			continue
		}
		switch l.Tax {
		case TaxMonth, TaxNextMonth, TaxSpreadBack, TaxNone:
		default:
			return fmt.Errorf("%s: choose how it is taxed", l.Label)
		}
	}
	return nil
}

// CompletedYears counts the full years between two dates.
func CompletedYears(from, to time.Time) int {
	if to.Before(from) {
		return 0
	}
	y := to.Year() - from.Year()
	if to.Month() < from.Month() || (to.Month() == from.Month() && to.Day() < from.Day()) {
		y--
	}
	return max(y, 0)
}

// CompletedMonths counts the full months between two dates; the last day worked counts as worked.
func CompletedMonths(from, lastDay time.Time) int {
	end := day(lastDay).AddDate(0, 0, 1)
	from = day(from)
	if !end.After(from) {
		return 0
	}
	m := (end.Year()-from.Year())*12 + int(end.Month()) - int(from.Month())
	if end.Day() < from.Day() && end.AddDate(0, 0, 1).Month() == end.Month() {
		m-- // the month is not full, unless end is the month's last day (31 January to 28 February)
	}
	return max(m, 0)
}

// EmployedDays returns how many of the month's calendar days a person was employed, and the days in
// the month. joined and lastDay are inclusive; nil means open.
func EmployedDays(month time.Time, joined, lastDay *time.Time) (employed, total int) {
	return countDays(month, joined, lastDay, func(time.Weekday) bool { return true })
}

// EmployedWorkingDays is EmployedDays counted in working days: Monday to Saturday in a six day
// week, else Monday to Friday.
func EmployedWorkingDays(month time.Time, joined, lastDay *time.Time, sixDayWeek bool) (employed, total int) {
	return countDays(month, joined, lastDay, func(d time.Weekday) bool {
		return d != time.Sunday && (sixDayWeek || d != time.Saturday)
	})
}

func countDays(month time.Time, joined, lastDay *time.Time, counts func(time.Weekday) bool) (employed, total int) {
	first := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	for d := first; d.Month() == first.Month(); d = d.AddDate(0, 0, 1) {
		if !counts(d.Weekday()) {
			continue
		}
		total++
		if (joined == nil || !d.Before(day(*joined))) && (lastDay == nil || !d.After(day(*lastDay))) {
			employed++
		}
	}
	return employed, total
}

// EarnedLeave returns the leave earned in the exit year up to the last day: what was brought
// forward, plus the year's entitlement for the completed months. perYear zero uses the setting.
func EarnedLeave(s Settings, perYear, broughtForward decimal.Decimal, joined *time.Time, lastDay time.Time) decimal.Decimal {
	start := time.Date(lastDay.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	if joined != nil && day(*joined).After(start) {
		start = day(*joined)
	}
	months := decimal.NewFromInt(int64(min(CompletedMonths(start, lastDay), 12)))
	rate := s.LeaveDaysPerMonth
	if perYear.IsPositive() {
		rate = perYear.Div(decimal.NewFromInt(12))
	}
	return broughtForward.Add(rate.Mul(months)).Round(2)
}

// NoticeDaysServed returns the days between the notice and the last day, at most the notice due.
func NoticeDaysServed(notice *time.Time, lastDay time.Time, due int) int {
	if notice == nil {
		return 0
	}
	d := int(day(lastDay).Sub(day(*notice)).Hours() / 24)
	return min(max(d, 0), due)
}

// Propose works out the lines for an exit. The salary for the days worked is not among them:
// payroll pays it from the salary with the days not employed taken off.
func Propose(s Settings, f Facts) []Line {
	var out []Line
	salary := f.MonthlySalary
	if !salary.IsPositive() || !s.WorkingDaysPerMonth.IsPositive() {
		return out
	}
	daily := salary.Div(s.WorkingDaysPerMonth)
	years := 0
	if f.JoinedOn != nil {
		years = CompletedYears(*f.JoinedOn, f.LastDay.AddDate(0, 0, 1))
	}

	if f.UnusedLeave.IsPositive() {
		out = append(out, Line{Code: CodeLeave, Label: "Unused leave", Tax: TaxMonth,
			Amount: daily.Mul(f.UnusedLeave).Round(2),
			Note:   fmt.Sprintf("%s days at %s a day", trim(f.UnusedLeave), daily.StringFixed(2))})
	}

	if missing := s.NoticeDays - NoticeDaysServed(f.NoticeOn, f.LastDay, s.NoticeDays); missing > 0 {
		amt := salary.Mul(decimal.NewFromInt(int64(missing))).Div(decimal.NewFromInt(30)).Round(2)
		note := fmt.Sprintf("%d of %d notice days not served", missing, s.NoticeDays)
		switch f.Kind {
		case KindTermination, KindRedundancy:
			out = append(out, Line{Code: CodeNotice, Label: "Pay instead of notice", Tax: TaxNextMonth, Amount: amt, Note: note})
		case KindResignation:
			out = append(out, Line{Code: CodeNoticeOwed, Label: "Notice not served", Deduct: true, Optional: true, Amount: amt, Note: note})
		}
	}

	yearsDec := decimal.NewFromInt(int64(years))
	perYear := func(days decimal.Decimal) (decimal.Decimal, string) {
		return daily.Mul(days).Mul(yearsDec).Round(2),
			fmt.Sprintf("%s days for each of %d completed years at %s a day", trim(days), years, daily.StringFixed(2))
	}
	if years > 0 && f.Kind == KindRedundancy && s.SeveranceDaysPerYear.IsPositive() {
		amt, note := perYear(s.SeveranceDaysPerYear)
		out = append(out, Line{Code: CodeSeverance, Label: "Severance pay", Tax: TaxSpreadBack, Amount: amt, Note: note})
	}
	if years > 0 && servicePayApplies(f) && s.ServiceDaysPerYear.IsPositive() {
		amt, note := perYear(s.ServiceDaysPerYear)
		out = append(out, Line{Code: CodeService, Label: "Service pay", Tax: TaxSpreadBack, Amount: amt, Note: note + "; not in NSSF or a pension scheme"})
	}
	return out
}

// servicePayApplies: s.35(5) and (6), a contract ended by notice for a person outside NSSF and any
// pension scheme. Redundancy has severance instead, and a summary dismissal has no notice.
func servicePayApplies(f Facts) bool {
	if f.PensionCovered {
		return false
	}
	switch f.Kind {
	case KindTermination, KindResignation, KindRetirement, KindMutual, KindDeath:
		return true
	}
	return false
}

func day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func trim(d decimal.Decimal) string { return d.Round(2).String() }
