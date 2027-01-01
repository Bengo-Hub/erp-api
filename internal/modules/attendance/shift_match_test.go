package attendance

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

func workShift(name, start, end string, outlet *uuid.UUID) *ent.WorkShift {
	return &ent.WorkShift{ID: uuid.New(), Name: name, StartTime: &start, EndTime: &end, GraceMinutes: 30, OutletID: outlet}
}

// everyDay makes every day of the week a working day.
func everyDay() Settings {
	st := DefaultSettings()
	st.DefaultWorkingDays = []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
	return st
}

func TestWorkedShift(t *testing.T) {
	loc := nairobi(t)
	st := everyDay()
	day := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	morning, evening := workShift("Morning", "07:30", "15:30", nil), workShift("Evening", "13:00", "22:30", nil)
	cat := newShiftCatalog([]*ent.WorkShift{evening, morning})
	planned := func(source, start, end string) DayShift {
		ds := cat.identify(DayShift{Source: source, Start: start, End: end}, day, nil, st)
		ds.shifts = cat
		return ds
	}
	none := DayShift{Source: ShiftFromNone, shifts: cat}
	off := DayShift{Source: ShiftFromRoster, Off: true, shifts: cat}

	for _, tc := range []struct {
		name         string
		plan         DayShift
		at           string
		want, source string
		late         int
	}{
		{"on time", planned(ShiftFromRoster, "07:30", "15:30"), "07:24", "Morning", ShiftFromRoster, 0},
		{"within the grace", planned(ShiftFromRoster, "07:30", "15:30"), "07:58", "Morning", ShiftFromRoster, 0},
		{"late keeps the plan", planned(ShiftFromRoster, "07:30", "15:30"), "09:10", "Morning", ShiftFromRoster, 100},
		{"very late is not on time for the next shift", planned(ShiftFromRoster, "07:30", "15:30"), "12:55", "Morning", ShiftFromRoster, 325},
		{"planned for the evening, came in the morning", planned(ShiftFromRoster, "13:00", "22:30"), "07:30", "Morning", ShiftFromClockIn, 0},
		{"came for the other shift after its start", planned(ShiftFromRoster, "13:00", "22:30"), "08:36", "Morning", ShiftFromClockIn, 0},
		{"a little early for the evening", planned(ShiftFromRoster, "13:00", "22:30"), "11:30", "Evening", ShiftFromRoster, 0},
		{"a straight day", planned(ShiftFromRoster, "07:30", "22:30"), "07:20", "Morning and Evening", ShiftFromRoster, 0},
		{"late on a straight day", planned(ShiftFromRoster, "07:30", "22:30"), "13:00", "Morning and Evening", ShiftFromRoster, 330},
		{"no plan, morning", none, "09:06", "Morning", ShiftFromClockIn, 0},
		{"no plan, midday", none, "12:10", "Evening", ShiftFromClockIn, 0},
		{"no plan, middle of the night", none, "02:00", "", ShiftFromNone, 0},
		{"came on a day off", off, "13:10", "Evening", ShiftFromClockIn, 0},
		{"a plan made for that day", planned(ShiftFromOverride, "13:00", "22:30"), "07:30", "Evening", ShiftFromOverride, 0},
		{"named by HR", planned(ShiftForced, "13:00", "22:30"), "07:30", "Evening", ShiftForced, 0},
	} {
		in, ok := clockOn(day, tc.at, loc)
		if !ok {
			t.Fatal(tc.at)
		}
		res := evaluate(evalInput{CheckIn: &in, WorkDate: day, Shift: tc.plan, Loc: loc, Settings: st})
		if res.Shift.Name != tc.want || res.Shift.Source != tc.source || res.LateMinutes != tc.late {
			t.Errorf("%s: %q from %s, %d minutes late; want %q from %s, %d", tc.name, res.Shift.Name, res.Shift.Source, res.LateMinutes, tc.want, tc.source, tc.late)
		}
		if res.Shift.Off {
			t.Errorf("%s: a shift somebody works is no day off", tc.name)
		}
	}

	// Who came for the morning and left after it did not leave early, whatever the plan says.
	in, _ := clockOn(day, "07:28", loc)
	out, _ := clockOn(day, "16:24", loc)
	if res := evaluate(evalInput{CheckIn: &in, CheckOut: &out, WorkDate: day, Shift: planned(ShiftFromRoster, "13:00", "22:30"), Loc: loc, Settings: st}); res.EarlyLeaveMinutes != 0 {
		t.Errorf("left %d minutes early", res.EarlyLeaveMinutes)
	}
	st.MatchShift = false
	if res := evaluate(evalInput{CheckIn: &in, WorkDate: day, Shift: planned(ShiftFromRoster, "13:00", "22:30"), Loc: loc, Settings: st}); res.Shift.Name != "Evening" {
		t.Errorf("switched off: %q", res.Shift.Name)
	}
}

// Hours from a roster get the shift of the person's own outlet before one of every outlet, and never
// one of another outlet.
func TestIdentifyShift(t *testing.T) {
	st := everyDay()
	day := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	cafe, hotel := uuid.New(), uuid.New()
	shared, own, other := workShift("Day", "08:00", "17:00", nil), workShift("Cafe day", "08:00", "17:00", &cafe), workShift("Hotel night", "22:00", "06:00", &hotel)
	cat := newShiftCatalog([]*ent.WorkShift{shared, own, other})
	name := func(start, end string, outlet *uuid.UUID) string {
		return cat.identify(DayShift{Source: ShiftFromRoster, Start: start, End: end}, day, outlet, st).Name
	}
	for _, tc := range []struct {
		start, end string
		outlet     *uuid.UUID
		want       string
	}{
		{"08:00", "17:00", &cafe, "Cafe day"},
		{"08:00", "17:00", &hotel, "Day"},
		{"22:00", "06:00", &hotel, "Hotel night"},
		{"22:00", "06:00", &cafe, ""},
		{"09:00", "17:00", &cafe, ""},
	} {
		if got := name(tc.start, tc.end, tc.outlet); got != tc.want {
			t.Errorf("%s to %s: %q, want %q", tc.start, tc.end, got, tc.want)
		}
	}
}

// From the clock-in to the record, the staff page and the public holiday.
func TestIntegration_ShiftOfAPerson(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	svc := NewService(client)
	loc := nairobi(t)
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"default_working_days":["Monday","Tuesday","Wednesday","Thursday","Friday","Saturday","Sunday"]}`)); err != nil {
		t.Fatal(err)
	}
	shift := func(name, start, end string) uuid.UUID {
		return client.WorkShift.Create().SetTenantID(tenant).SetName(name).SetStartTime(start).SetEndTime(end).SetGraceMinutes(30).SaveX(ctx).ID
	}
	morning, evening := shift("Morning", "07:30", "15:30"), shift("Evening", "13:00", "22:30")
	waiter := client.Employee.Create().SetTenantID(tenant).SetFirstName("Wafula").SetWorkShiftID(evening).SaveX(ctx)
	helper := client.Employee.Create().SetTenantID(tenant).SetFirstName("Asha").SaveX(ctx)
	// Evening from Monday to Wednesday, then a week in the morning.
	days := make([]RosterDay, 14)
	for i := range days {
		days[i] = RosterDay{CycleDay: i + 1, StartTime: "13:00", EndTime: "22:30"}
		if i >= 3 {
			days[i].StartTime, days[i].EndTime = "07:30", "15:30"
		}
	}
	if _, err := svc.SaveRoster(ctx, tenant, nil, RosterPlan{Name: "Turns", CycleDays: 14, StartDate: "2027-01-04",
		People: []RosterPerson{{EmployeeID: waiter.ID, Days: days}}}); err != nil {
		t.Fatal(err)
	}
	at := func(day int, hhmm string) time.Time {
		when, ok := clockOn(time.Date(2027, 1, day, 0, 0, 0, 0, time.UTC), hhmm, loc)
		if !ok {
			t.Fatal(hhmm)
		}
		return when
	}
	now := func(id uuid.UUID, when time.Time) *CurrentShift {
		t.Helper()
		got, err := svc.ShiftNow(ctx, tenant, id, when)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := now(waiter.ID, at(4, "06:00")); got.Name != "Evening" || got.Source != ShiftFromRoster || got.Date != "2027-01-04" ||
		got.ShiftID == nil || *got.ShiftID != evening || got.Next == nil || got.Next.Name != "Morning" || got.Next.Date != "2027-01-07" {
		t.Fatalf("before the clock-in: %+v, next %+v", got, got.Next)
	}
	// The roster turns by itself.
	if got := now(waiter.ID, at(7, "06:00")); got.Name != "Morning" || got.Planned != nil {
		t.Fatalf("after the turn: %+v", got)
	}
	if got := now(helper.ID, at(4, "06:00")); got.Source != ShiftFromNone || got.Name != "" || got.Next != nil {
		t.Fatalf("nothing planned, never came: %+v", got)
	}

	// Both come in the morning: the waiter for another shift than planned, the helper without a plan.
	recs := map[uuid.UUID]*ent.AttendanceRecord{}
	for _, id := range []uuid.UUID{waiter.ID, helper.ID} {
		rec, err := svc.CheckIn(ctx, tenant, CheckInInput{EmployeeID: id, CheckIn: at(4, "09:05")})
		if err != nil {
			t.Fatal(err)
		}
		if rec.WorkShiftID == nil || *rec.WorkShiftID != morning || rec.Status != "present" || rec.Metadata["shift_name"] != "Morning" {
			t.Fatalf("record %+v %v", rec, rec.Metadata)
		}
		recs[id] = rec
	}
	if m := recs[waiter.ID].Metadata; m["planned_shift_name"] != "Evening" || m["planned_shift_start"] != "13:00" {
		t.Fatalf("the plan is kept next to it: %v", m)
	}
	if got := now(waiter.ID, at(4, "10:00")); got.Name != "Morning" || got.Planned == nil || got.Planned.Name != "Evening" {
		t.Fatalf("clocked in: %+v", got)
	}
	// Still known on a later day, until they come for another shift.
	if got := now(helper.ID, at(6, "06:00")); got.Name != "Morning" || got.Date != "2027-01-04" || got.Source != ShiftFromClockIn {
		t.Fatalf("the last shift of somebody without a plan: %+v", got)
	}
	// Clocking out must not turn the shift from the clock-in into a plan to be late for.
	out, err := svc.CheckOut(ctx, tenant, recs[helper.ID].ID, at(4, "16:00"))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := keptLateMinutes(out); out.Status != "present" || m != 0 || out.WorkShiftID == nil || *out.WorkShiftID != morning {
		t.Fatalf("clocked out: %s %v", out.Status, out.Metadata)
	}
	late, err := LateMinutes(ctx, client, tenant, client.AttendanceRecord.Query().AllX(ctx))
	if err != nil || len(late) != 0 {
		t.Fatalf("payroll sees them late: %v %v", late, err)
	}

	// Late for the plan stays late, in the record and for payroll.
	rec, err := svc.CheckIn(ctx, tenant, CheckInInput{EmployeeID: waiter.ID, CheckIn: at(7, "11:30")})
	if err != nil {
		t.Fatal(err)
	}
	late, err = LateMinutes(ctx, client, tenant, []*ent.AttendanceRecord{client.AttendanceRecord.GetX(ctx, rec.ID)})
	if err != nil || rec.Status != "late" || late[rec.ID] != 240 {
		t.Fatalf("late: %s %v %v", rec.Status, late, err)
	}

	// A public holiday: nobody is missed, and who has a shift is no surprise.
	client.PublicHoliday.Create().SetTenantID(tenant).SetName("Founders Day").SetDate(time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC)).SetIsNational(true).ExecX(ctx)
	exp, err := svc.ExpectedOn(ctx, tenant, time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC), nil)
	if err != nil || len(exp.Due) != 0 || exp.Holiday != "Founders Day" || len(exp.OnHoliday) != 1 || exp.OnHoliday[0] != waiter.ID {
		t.Fatalf("on a holiday: %+v %v", exp, err)
	}
}
