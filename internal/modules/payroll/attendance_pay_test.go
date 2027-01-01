package payroll

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

func daysOf(month time.Month, ns ...int) []time.Time {
	out := make([]time.Time, len(ns))
	for i, n := range ns {
		out[i] = time.Date(2026, month, n, 0, 0, 0, 0, time.UTC)
	}
	return out
}

func TestUnpaidTimeOfTheMonth(t *testing.T) {
	d := decimal.RequireFromString
	one, half := d("1"), d("0.5")
	leave := func(planned, free int) (out []attendance.UnpaidLeaveDay) {
		for i := range planned + free {
			out = append(out, attendance.UnpaidLeaveDay{Share: one, Planned: i < planned})
		}
		return out
	}
	whole := employment{days: 31, total: 31, partMonth: true}
	joined15th := employment{days: 17, total: 31, partMonth: true}
	base := payrollsettings.DefaultAttendancePay()
	rule := func(change func(*payrollsettings.AttendancePay)) payrollsettings.AttendancePay {
		r := base
		change(&r)
		return r
	}
	for _, c := range []struct {
		name    string
		rule    payrollsettings.AttendancePay
		job     employment
		monthly string
		days    attendance.PayDays
		want    []string // "label amount"
	}{
		{"nothing missed", base, whole, "31000", attendance.PayDays{Planned: 26}, nil},
		{"three absent days of a 31 day month", base, whole, "31000", attendance.PayDays{Absent: daysOf(12, 4, 5, 6)}, []string{"Absent (3 days) 3000"}},
		// 5,000 x 17/31 = 2,741.94 for the days employed; two of them missed leaves 5,000 x 15/31 = 2,419.35.
		{"joined on the 15th and absent twice", base, joined15th, "5000", attendance.PayDays{Absent: daysOf(12, 20, 21)}, []string{"Absent (2 days) 322.59"}},
		{"several reasons round once", base, whole, "10000",
			attendance.PayDays{Absent: daysOf(12, 1), UnpaidLeave: []attendance.UnpaidLeaveDay{{Share: half, Planned: true}}, HalfDays: daysOf(12, 9, 10, 11)},
			[]string{"Absent (1 day) 322.58", "Unpaid leave (0.5 days) 161.29", "Half days (1.5 days) 483.87"}},
		{"unpaid leave counts its weekend in calendar days", base, whole, "31000", attendance.PayDays{Planned: 22, UnpaidLeave: leave(5, 2)}, []string{"Unpaid leave (7 days) 7000"}},
		{"unpaid leave counts working days", rule(func(r *payrollsettings.AttendancePay) { r.DayRate = payrollsettings.DayRateWorking }), whole, "22000",
			attendance.PayDays{Planned: 22, UnpaidLeave: leave(5, 2)}, []string{"Unpaid leave (5 days) 5000"}},
		{"26 days in every month", rule(func(r *payrollsettings.AttendancePay) { r.DayRate = payrollsettings.DayRateFixed }), whole, "26000",
			attendance.PayDays{Planned: 22, Absent: daysOf(12, 1, 2)}, []string{"Absent (2 days) 2000"}},
		{"never more than the pay", rule(func(r *payrollsettings.AttendancePay) { r.DayRate, r.DaysPerMonth = payrollsettings.DayRateFixed, 20 }), whole, "20000",
			attendance.PayDays{Absent: daysOf(12, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22)}, []string{"Absent (22 days) 20000"}},
		{"nobody is paid for days off around a month of absence", base, whole, "31000", attendance.PayDays{Absent: daysOf(12, 1, 2), Idle: true}, []string{"No day worked this month 31000"}},
		{"empty days are paid", base, whole, "31000", attendance.PayDays{Empty: daysOf(12, 27, 28), Idle: true}, nil},
		{"empty days are not paid", rule(func(r *payrollsettings.AttendancePay) { r.EmptyDays = payrollsettings.EmptyDaysUnpaid }), whole, "31000",
			attendance.PayDays{Empty: daysOf(12, 27, 28)}, []string{"Days not filled in (2 days) 2000"}},
		{"a fixed pay", rule(func(r *payrollsettings.AttendancePay) { r.Basis = payrollsettings.PayFixed }), whole, "31000", attendance.PayDays{Absent: daysOf(12, 4)}, nil},
		{"left before the month", base, employment{days: 0, total: 31, partMonth: true}, "31000", attendance.PayDays{Absent: daysOf(12, 4)}, nil},
	} {
		if err := c.rule.Validate(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		id := uuid.New()
		pay := attendancePay{rule: c.rule, monthDays: 31, days: map[uuid.UUID]attendance.PayDays{id: c.days}}
		var got []string
		for _, a := range pay.unpaidTime(id, c.job, d(c.monthly)) {
			got = append(got, a.Label+" "+a.Amount.String())
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestEmptyDaysMessage(t *testing.T) {
	id := uuid.New()
	msg := func(empty string, days []time.Time) string {
		r := payrollsettings.DefaultAttendancePay()
		r.EmptyDays = empty
		return attendancePay{rule: r, days: map[uuid.UUID]attendance.PayDays{id: {Empty: days}}}.emptyMessage(id)
	}
	if got := msg(payrollsettings.EmptyDaysPaid, nil); got != "" {
		t.Errorf("no empty days = %q", got)
	}
	for _, c := range []struct {
		empty string
		days  []time.Time
		want  string
	}{
		{payrollsettings.EmptyDaysPaid, daysOf(12, 27, 28, 29), "empty for 27, 28 and 29 December. These days are paid."},
		{payrollsettings.EmptyDaysUnpaid, daysOf(12, 27), "empty for 27 December. These days are not paid."},
		{payrollsettings.EmptyDaysBlock, daysOf(12, 1, 2, 3, 4, 5, 6, 7, 8, 9), "empty for 9 days from 1 December to 9 December. Fill it in"},
	} {
		if got := msg(c.empty, c.days); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q does not say %q", c.empty, got, c.want)
		}
	}
}

func TestReviewMessage(t *testing.T) {
	id := uuid.New()
	msg := func(basis string, review map[string][]time.Time) string {
		r := payrollsettings.DefaultAttendancePay()
		r.Basis = basis
		return attendancePay{rule: r, days: map[uuid.UUID]attendance.PayDays{id: {Review: review}}}.reviewMessage(id)
	}
	both := map[string][]time.Time{attendance.ReviewFlagged: daysOf(12, 3), attendance.ReviewNoClockOut: daysOf(12, 4, 5)}
	want := "Flagged clock-ins nobody has answered: 3 December. No clock-out: 4 and 5 December. These days are paid in full."
	if got := msg(payrollsettings.PayByAttendance, both); !strings.HasPrefix(got, want) {
		t.Errorf("%q does not start with %q", got, want)
	}
	if got := msg(payrollsettings.PayFixed, both); got != "" {
		t.Errorf("a fixed pay does not follow the days: %q", got)
	}
	if got := msg(payrollsettings.PayByAttendance, nil); got != "" {
		t.Errorf("nothing to look at: %q", got)
	}
}

func TestLastDigits(t *testing.T) {
	if a, b := lastDigits("+254 700 000 001", 9), lastDigits("0700000001", 9); a != b || a != "700000001" {
		t.Errorf("the same phone written two ways: %q and %q", a, b)
	}
	if got := lastDigits("12345", 9); got != "" {
		t.Errorf("too short = %q", got)
	}
}
