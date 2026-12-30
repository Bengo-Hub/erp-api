package attendance

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/shiftassignment"
	"github.com/Bengo-Hub/erp-api/internal/ent/shiftrosterslot"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// Directors and shareholders are not on the attendance lists, unless the platform or the company
// says so or the person also works here as staff.
func TestIntegration_DirectorsAreOutsideAttendance(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	platform, tenant := uuid.New(), uuid.New()
	svc := NewService(client).WithSystemTenant(platform)
	add := func(name string, director, shareholder bool, meta map[string]any) *ent.Employee {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetIsDirector(director).
			SetIsShareholder(shareholder).SetMetadata(meta).SaveX(ctx)
	}
	add("Asha", false, false, nil)
	add("Baraka", true, false, nil)
	add("Chebet", false, true, nil)
	cook := add("Dalmas", true, true, map[string]any{"works_as_staff": "true"})
	add("Edda", false, false, map[string]any{"attendance_mode": AttendanceModeNone})
	names := func() string {
		t.Helper()
		staff, err := svc.Staff(ctx, tenant, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, p := range staff {
			out = append(out, p.Name)
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "Asha Dalmas" {
		t.Fatalf("by default: %q", got)
	}
	if _, err := employees.OfficerPaySpec.Save(ctx, client, platform, platform, []byte(`{"follow_attendance": true}`)); err != nil {
		t.Fatal(err)
	}
	if got := names(); got != "Asha Baraka Chebet Dalmas" {
		t.Fatalf("the platform's choice: %q", got)
	}
	if _, err := employees.OfficerPaySpec.Save(ctx, client, platform, tenant, []byte(`{"follow_attendance": false}`)); err != nil {
		t.Fatal(err)
	}
	if got := names(); got != "Asha Dalmas" {
		t.Fatalf("the company's choice: %q", got)
	}
	// Everybody planned to work and not there is absent, the directors are not.
	st := DefaultSettings()
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	client.WorkShift.Create().SetTenantID(tenant).SetName("Day").SetStartTime("08:00").SetEndTime("17:00").SetIsDefault(true).ExecX(ctx)
	if n, err := svc.MarkAbsent(ctx, tenant, day, st); err != nil || n != 2 {
		t.Fatalf("absent %d %v, want Asha and Dalmas", n, err)
	}
	if !client.AttendanceRecord.Query().Where(attendancerecord.EmployeeID(cook.ID)).ExistX(ctx) {
		t.Fatal("a director who works as staff is followed")
	}
}

// The planner shows the roster and the standard shifts, not only what was changed by hand.
func TestIntegration_PlannerShowsRosterAndStandardShifts(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant, cafe, hotel := uuid.New(), uuid.New(), uuid.New()
	svc := NewService(client)
	monday := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	morning := client.WorkShift.Create().SetTenantID(tenant).SetName("Morning").SetStartTime("07:30").SetEndTime("15:30").SaveX(ctx)
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"default_working_days":["Monday","Tuesday","Wednesday","Thursday","Friday","Saturday","Sunday"]}`)); err != nil {
		t.Fatal(err)
	}
	add := func(name string, outlet uuid.UUID) *ent.Employee {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetOutletID(outlet).SaveX(ctx)
	}
	waiter, chef, guard := add("Wafula", cafe), add("Asha", cafe).Update().SetWorkShiftID(morning.ID).SaveX(ctx), add("Zed", hotel)
	if _, err := svc.SaveRoster(ctx, tenant, nil, RosterPlan{Name: "Weekly", CycleDays: 7, StartDate: "2026-12-28", People: []RosterPerson{{
		EmployeeID: waiter.ID, Days: []RosterDay{
			{CycleDay: 1, StartTime: "07:30", EndTime: "15:30"}, {CycleDay: 2, StartTime: "07:30", EndTime: "22:30"}, {CycleDay: 3, IsOff: true},
		},
	}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpsertPlannerCell(ctx, tenant, PlannerCellInput{EmployeeID: chef.ID, Date: monday}); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.ResolvePlanner(ctx, tenant, monday.AddDate(0, 0, 7), monday.AddDate(0, 0, 9), &cafe) // the next week
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Staff) != 2 || plan.Staff[0].Name != "Asha" || plan.Staff[1].Name != "Wafula" {
		t.Fatalf("staff of the cafe: %+v (the hotel has %s)", plan.Staff, guard.FirstName)
	}
	got := map[string]ResolvedCell{}
	for _, c := range plan.Cells {
		got[c.Employee.String()[:8]+c.Date] = c
	}
	w := waiter.ID.String()[:8]
	if c := got[w+"2027-01-04"]; c.ShiftName != "Morning" || c.WorkShiftID == nil || *c.WorkShiftID != morning.ID || c.Source != ShiftFromRoster {
		t.Fatalf("a roster slot with the times of a shift: %+v", c)
	}
	if c := got[w+"2027-01-05"]; c.ShiftName != "" || c.StartTime != "07:30" || c.EndTime != "22:30" {
		t.Fatalf("a roster slot with its own times: %+v", c)
	}
	if c := got[w+"2027-01-06"]; !c.IsOff || c.StartTime != "" {
		t.Fatalf("a roster day off: %+v", c)
	}
	if c := got[chef.ID.String()[:8]+"2027-01-04"]; c.ShiftName != "Morning" || c.Source != ShiftFromEmployee {
		t.Fatalf("a standard shift: %+v", c)
	}
	plan, err = svc.ResolvePlanner(ctx, tenant, monday, monday, &cafe)
	if err != nil || len(plan.Cells) != 2 || !plan.Cells[0].IsOff || plan.Cells[0].Source != ShiftFromOverride {
		t.Fatalf("a day taken off in the planner: %+v %v", plan, err)
	}
	// A straight day for one date has hours of its own, without a work shift.
	if _, err := svc.UpsertPlannerCell(ctx, tenant, PlannerCellInput{EmployeeID: chef.ID, Date: monday, StartTime: "07:30", EndTime: "22:30"}); err != nil {
		t.Fatal(err)
	}
	plan, err = svc.ResolvePlanner(ctx, tenant, monday, monday, &cafe)
	if err != nil || plan.Cells[0].IsOff || plan.Cells[0].StartTime != "07:30" || plan.Cells[0].EndTime != "22:30" || plan.Cells[0].Source != ShiftFromOverride {
		t.Fatalf("a straight day in the planner: %+v %v", plan, err)
	}
	if _, err := svc.UpsertPlannerCell(ctx, tenant, PlannerCellInput{EmployeeID: chef.ID, Date: monday, StartTime: "07:30"}); err == nil {
		t.Fatal("a start without an end must be refused")
	}
}

// A roster is saved whole: one person is on one roster at a time, and who is taken off keeps the
// days that are past.
func TestIntegration_SaveRoster(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant, other := uuid.New(), uuid.New()
	svc := NewService(client)
	today := dateOnly(time.Now())
	start, next := mondayOf(today).AddDate(0, 0, -14), mondayOf(today).AddDate(0, 0, 7)
	add := func(tenant uuid.UUID, name string) uuid.UUID {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SaveX(ctx).ID
	}
	asha, baraka, stranger := add(tenant, "Asha"), add(tenant, "Baraka"), add(other, "Zed")
	week := func(from, to string) []RosterDay {
		days := make([]RosterDay, 7)
		for i := range days {
			days[i] = RosterDay{CycleDay: i + 1, StartTime: from, EndTime: to}
		}
		return days
	}
	first, err := svc.SaveRoster(ctx, tenant, nil, RosterPlan{Name: "December", CycleDays: 7, StartDate: start.Format(time.DateOnly),
		People: []RosterPerson{{EmployeeID: asha, Days: week("08:00", "16:00")}, {EmployeeID: baraka, Days: week("14:00", "22:00")}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.People) != 2 || first.People[0].Name != "Asha" || len(first.People[0].Days) != 7 {
		t.Fatalf("saved roster: %+v", first)
	}
	hours := func(who uuid.UUID, day time.Time) string {
		t.Helper()
		m, err := svc.resolveShifts(ctx, tenant, []empDay{{who, day}}, DefaultSettings())
		if err != nil {
			t.Fatal(err)
		}
		return m[empDay{who, day}].Start
	}
	if got := hours(asha, start); got != "08:00" {
		t.Fatalf("a new roster counts from its first day, got %q", got)
	}

	// The next roster takes Asha over from its own first day.
	if _, err := svc.SaveRoster(ctx, tenant, nil, RosterPlan{Name: "January", CycleDays: 7, StartDate: next.Format(time.DateOnly),
		People: []RosterPerson{{EmployeeID: asha, Days: week("06:00", "14:00")}}}); err != nil {
		t.Fatal(err)
	}
	if a, b := hours(asha, next.AddDate(0, 0, -1)), hours(asha, next); a != "08:00" || b != "06:00" {
		t.Fatalf("before and after the change: %q %q", a, b)
	}

	// Baraka leaves the roster: the past stays, from today there is no plan.
	first.People = first.People[:1]
	if _, err := svc.SaveRoster(ctx, tenant, &first.ID, *first); err != nil {
		t.Fatal(err)
	}
	if a, b := hours(baraka, today.AddDate(0, 0, -1)), hours(baraka, today); a != "14:00" || b != "" {
		t.Fatalf("yesterday and today of somebody taken off: %q %q", a, b)
	}
	// Back on it later: from today, and the days between are not made up.
	first.People = append(first.People, RosterPerson{EmployeeID: baraka, Days: week("15:00", "23:00")})
	if got, err := svc.SaveRoster(ctx, tenant, &first.ID, *first); err != nil || len(got.People) != 2 {
		t.Fatalf("back on the roster: %+v %v", got, err)
	}
	if got := hours(baraka, today); got != "15:00" {
		t.Fatalf("back on the roster today: %q", got)
	}
	list, err := svc.ListRosters(ctx, tenant)
	if err != nil || len(list) != 2 || list[0].Name != "December" || list[0].People != 2 {
		t.Fatalf("roster list: %+v %v", list, err)
	}

	for what, bad := range map[string]RosterPlan{
		"twice":      {Name: "x", CycleDays: 7, StartDate: "2026-12-28", People: []RosterPerson{{EmployeeID: asha}, {EmployeeID: asha}}},
		"no end":     {Name: "x", CycleDays: 7, StartDate: "2026-12-28", People: []RosterPerson{{EmployeeID: asha, Days: []RosterDay{{CycleDay: 1, StartTime: "08:00"}}}}},
		"beyond":     {Name: "x", CycleDays: 7, StartDate: "2026-12-28", People: []RosterPerson{{EmployeeID: asha, Days: []RosterDay{{CycleDay: 8, IsOff: true}}}}},
		"other firm": {Name: "x", CycleDays: 7, StartDate: "2026-12-28", People: []RosterPerson{{EmployeeID: stranger}}},
		"no start":   {Name: "x", CycleDays: 7},
	} {
		if _, err := svc.SaveRoster(ctx, tenant, nil, bad); err == nil {
			t.Errorf("%s: must be refused", what)
		}
	}
	if err := svc.DeleteRoster(ctx, tenant, first.ID); err != nil {
		t.Fatal(err)
	}
	if n := client.ShiftRosterSlot.Query().Where(shiftrosterslot.RosterID(first.ID)).CountX(ctx) +
		client.ShiftAssignment.Query().Where(shiftassignment.RosterID(first.ID)).CountX(ctx); n != 0 {
		t.Fatalf("a deleted roster leaves %d rows", n)
	}
}

// The patterns are the platform's until a company keeps its own.
func TestShiftPatternDefaults(t *testing.T) {
	d := DefaultShiftPatterns()
	if err := d.Validate(); err != nil || len(d.Patterns) < 4 {
		t.Fatalf("defaults: %v", err)
	}
	for what, bad := range map[string]ShiftPattern{
		"no name":  {Steps: []PatternStep{{Kind: StepOff, Days: 1}}},
		"no shift": {Name: "x", Steps: []PatternStep{{Kind: StepShift, Days: 1}}},
		"no days":  {Name: "x", Steps: []PatternStep{{Kind: StepOff}}},
		"no steps": {Name: "x"},
		"kind":     {Name: "x", Steps: []PatternStep{{Kind: "nap", Days: 1}}},
	} {
		if err := (ShiftPatterns{Patterns: []ShiftPattern{bad}}).Validate(); err == nil {
			t.Errorf("%s: must be refused", what)
		}
	}
}

// Records are found by part of a name or staff number and by department.
func TestIntegration_RecordSearch(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	svc := NewService(client)
	day := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	kitchen := client.Department.Create().SetTenantID(tenant).SetTitle("Kitchen").SaveX(ctx)
	add := func(first, last, number string) uuid.UUID {
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(first).SetLastName(last).SetEmployeeNumber(number).SaveX(ctx)
		client.AttendanceRecord.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetDate(day).ExecX(ctx)
		return e.ID
	}
	asha := add("Asha", "Mwangi", "CAFE/2026/001")
	wafula := add("Wafula", "Mwangi", "CAFE/2026/002")
	// Both belong to the town outlet; one of them worked at the beach that day.
	town, beach := uuid.New(), uuid.New()
	client.Employee.Update().Where(employee.TenantID(tenant)).SetOutletID(town).ExecX(ctx)
	client.AttendanceRecord.Update().Where(attendancerecord.EmployeeID(wafula)).SetOutletID(beach).ExecX(ctx)
	client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(asha).SetDepartmentID(kitchen.ID).ExecX(ctx)
	for _, c := range []struct {
		name string
		f    people.Filter
		want int
	}{
		{"all", people.Filter{}, 2},
		{"last name", people.Filter{Search: "mwangi"}, 2},
		{"both names in any order", people.Filter{Search: "Mwangi ash"}, 1},
		{"number", people.Filter{Search: "2026/002"}, 1},
		{"nobody", people.Filter{Search: "Otieno"}, 0},
		{"department", people.Filter{DepartmentID: &kitchen.ID}, 1},
		{"department and name", people.Filter{DepartmentID: &kitchen.ID, Search: "Wafula"}, 0},
		{"one person", people.Only(&asha), 1},
		{"one person who does not match", people.Filter{EmployeeID: &asha, Search: "Wafula"}, 0},
		{"still employed", people.Filter{Status: people.StatusActive}, 2},
		{"left", people.Filter{Status: people.StatusLeft}, 0},
		{"record made at the outlet", people.Filter{OutletID: &beach}, 1},
		{"record without an outlet, person of the outlet", people.Filter{OutletID: &town}, 1},
	} {
		f := ListFilter{People: c.f, From: &day, To: &day}
		if _, total, err := svc.ListRecords(ctx, tenant, f, 20, 0); err != nil || total != c.want {
			t.Errorf("%s: %d %v, want %d", c.name, total, err, c.want)
		}
	}
	// The other lists take the same filter; dates pick days off and timesheets that touch the range.
	client.OffDay.Create().SetTenantID(tenant).SetEmployeeID(asha).SetDate(day).ExecX(ctx)
	client.Timesheet.Create().SetTenantID(tenant).SetEmployeeID(asha).SetPeriodStart(day).SetPeriodEnd(day.AddDate(0, 0, 6)).ExecX(ctx)
	next := day.AddDate(0, 0, 1)
	for what, c := range map[string]struct {
		f                   ListFilter
		offDays, timesheets int
	}{
		"her":       {ListFilter{People: people.Filter{Search: "asha"}}, 1, 1},
		"not her":   {ListFilter{People: people.Filter{Search: "wafula"}}, 0, 0},
		"day after": {ListFilter{From: &next}, 0, 1},
		"approved":  {ListFilter{Status: "approved", From: &next}, 0, 0},
	} {
		if _, n, err := svc.ListOffDays(ctx, tenant, c.f, 20, 0); err != nil || n != c.offDays {
			t.Errorf("%s: %d days off %v, want %d", what, n, err, c.offDays)
		}
		if _, n, err := svc.ListTimesheets(ctx, tenant, c.f, 20, 0); err != nil || n != c.timesheets {
			t.Errorf("%s: %d timesheets %v, want %d", what, n, err, c.timesheets)
		}
	}
}
