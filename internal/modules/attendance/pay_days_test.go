package attendance

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
)

// A week from Monday 5 to Sunday 11 January 2026, the weekend free. Each case changes single days.
func TestPayDays(t *testing.T) {
	id := uuid.New()
	day := func(n int) time.Time { return time.Date(2026, 1, n, 0, 0, 0, 0, time.UTC) }
	at := func(n int) empDay { return empDay{id, day(n)} }
	one, half := decimal.NewFromInt(1), decimal.NewFromFloat(0.5)
	plan := func(change map[int]PlannedDay) []PlannedDay {
		var out []PlannedDay
		for n := 5; n <= 11; n++ {
			d := PlannedDay{Date: day(n), Share: one}
			if n >= 10 {
				d.Share, d.Rest, d.Reason = decimal.Zero, true, DayReasonOff
			}
			if c, ok := change[n]; ok {
				d.Share, d.Rest, d.Reason = c.Share, c.Rest, c.Reason
			}
			out = append(out, d)
		}
		return out
	}
	const (
		present = attendancerecord.StatusPresent
		absent  = attendancerecord.StatusAbsent
		cut     = attendancerecord.StatusHalfDay
	)
	type marks map[empDay]attendancerecord.Status
	week := DayRange{day(5), day(11)}
	allWeek := marks{at(5): present, at(6): present, at(7): present, at(8): present, at(9): present}
	with := func(extra marks, drop ...int) marks {
		out := marks{}
		for k, v := range allWeek {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		for _, n := range drop {
			delete(out, at(n))
		}
		return out
	}

	for _, c := range []struct {
		name      string
		plan      []PlannedDay
		employed  DayRange
		off       map[empDay]bool
		leave     map[empDay]leaveDay
		marks     marks
		untracked bool
		today     time.Time
		want      PayDays
	}{
		{name: "a full week", want: PayDays{Planned: 5}},
		{name: "absent twice, once on a free day HR marked", marks: with(marks{at(6): absent, at(10): absent}),
			want: PayDays{Planned: 5, Absent: []time.Time{day(6), day(10)}}},
		{name: "empty days before today only", marks: with(nil, 6, 8, 9), today: day(8), want: PayDays{Planned: 5, Empty: []time.Time{day(6)}}},
		{name: "a day off on the sheet is neither planned nor empty", marks: with(nil, 7), off: map[empDay]bool{at(7): true}, want: PayDays{Planned: 4}},
		{name: "a public holiday nobody worked", plan: plan(map[int]PlannedDay{7: {Reason: DayReasonHoliday}}), marks: with(nil, 7), want: PayDays{Planned: 5}},
		{name: "paid leave covers an absent mark", marks: with(marks{at(6): absent}), leave: map[empDay]leaveDay{at(6): {paid: one}}, want: PayDays{Planned: 5}},
		{name: "unpaid leave over the weekend, worked on the first day", marks: with(nil, 9),
			leave: map[empDay]leaveDay{at(8): {unpaid: one}, at(9): {unpaid: one}, at(10): {unpaid: one}},
			want:  PayDays{Planned: 5, UnpaidLeave: []UnpaidLeaveDay{{day(9), one, true}, {day(10), one, false}}}},
		{name: "half a day of unpaid leave and half a day worked", leave: map[empDay]leaveDay{at(6): {unpaid: half}},
			want: PayDays{Planned: 5, UnpaidLeave: []UnpaidLeaveDay{{day(6), half, true}}}},
		{name: "a day cut short, but not one planned as a half day", plan: plan(map[int]PlannedDay{7: {Share: half, Reason: DayReasonHalf}}),
			marks: with(marks{at(6): cut, at(7): cut}), want: PayDays{Planned: 5, HalfDays: []time.Time{day(6)}}},
		{name: "joined on Thursday", employed: DayRange{day(8), day(11)}, marks: with(marks{at(6): absent, at(9): absent}),
			want: PayDays{Planned: 5, Absent: []time.Time{day(9)}}},
		{name: "nothing worked", marks: marks{at(5): absent, at(6): absent, at(7): absent, at(8): absent, at(9): absent},
			want: PayDays{Planned: 5, Absent: []time.Time{day(5), day(6), day(7), day(8), day(9)}, Idle: true}},
		{name: "nothing filled in", marks: marks{}, want: PayDays{Planned: 5, Empty: []time.Time{day(5), day(6), day(7), day(8), day(9)}, Idle: true}},
		{name: "hours not kept", marks: marks{}, untracked: true, want: PayDays{Planned: 5}},
	} {
		if c.plan == nil {
			c.plan = plan(nil)
		}
		if c.employed == (DayRange{}) {
			c.employed = week
		}
		if c.marks == nil {
			c.marks = allWeek
		}
		if c.today.IsZero() {
			c.today = day(20)
		}
		got := payDays(id, c.plan, c.employed, c.off, c.leave, c.marks, !c.untracked, c.today)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}
