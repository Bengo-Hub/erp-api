package attendance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

func findPerson(t *testing.T, v *StationView, id uuid.UUID) *StationPerson {
	t.Helper()
	for i := range v.Staff {
		if v.Staff[i].ID == id {
			return &v.Staff[i]
		}
	}
	return nil
}

func noPhoto() string { return "" }

// A shared tablet from the first day: linked once, everyone at the outlet is listed by name, the
// first clock-in chooses the PIN, a wrong PIN is refused and locks after five, and the day shows
// in, then done.
func TestIntegration_ClockStation(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	svc := NewService(client)
	tenant, cafe, other := uuid.New(), uuid.New(), uuid.New()
	client.AuthTenant.Create().SetID(tenant).SetSlug("station-test").SetName("Station test").ExecX(ctx)
	for i, id := range []uuid.UUID{cafe, other} {
		client.AuthOutlet.Create().SetID(id).SetTenantID(tenant).SetCode([]string{"A", "B"}[i]).SetName([]string{"Cafe", "Hotel"}[i]).
			SetStatus("active").SetTimezone("Africa/Nairobi").ExecX(ctx)
	}
	add := func(name string, outlet *uuid.UUID) *ent.Employee {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetNillableOutletID(outlet).SaveX(ctx)
	}
	cook, roamer, elsewhere := add("Asha", &cafe), add("Baraka", nil), add("Chebet", &other)
	owner := add("Dola", &cafe).Update().SetMetadata(map[string]any{"attendance_mode": AttendanceModeNone}).SaveX(ctx)
	left := add("Ekai", &cafe).Update().SetTerminated(true).SaveX(ctx)

	if _, _, err := svc.CreateStation(ctx, tenant, "Kitchen tablet", ptr(uuid.New())); !isRefusal(err) {
		t.Fatalf("station for a foreign outlet: %v", err)
	}
	dev, token, err := svc.CreateStation(ctx, tenant, "Kitchen tablet", &cafe)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.StationByToken(ctx, token); err != nil || got.ID != dev.ID {
		t.Fatalf("station by token: %v %v", got, err)
	}
	for _, bad := range []string{"", dev.SerialNumber, dev.SerialNumber + ".x", token + "x"} {
		if _, err := svc.StationByToken(ctx, bad); !errors.Is(err, ErrUnknownStation) {
			t.Fatalf("token %q: %v", bad, err)
		}
	}
	// The secret never shows in what HR lists, and a station is no biometric terminal.
	view, err := svc.GetDevice(ctx, tenant, dev.ID)
	if err != nil || view.Metadata[metaStationKey] != nil {
		t.Fatalf("device view shows the station key: %v %v", view, err)
	}
	if _, err := svc.DeviceBySerial(ctx, dev.SerialNumber); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("station accepted as a terminal: %v", err)
	}

	st, err := svc.Station(ctx, dev)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Staff) != 2 || findPerson(t, st, cook.ID) == nil || findPerson(t, st, roamer.ID) == nil || st.Outlet != "Cafe" {
		t.Fatalf("staff on the station: %+v", st)
	}
	// No photo unless the company asks for one. This one does.
	if st.Photo || !st.AskPIN {
		t.Fatalf("built-in station settings: photo %v, PIN %v", st.Photo, st.AskPIN)
	}
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"station_photo":true}`)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{elsewhere.ID, left.ID} {
		if _, err := svc.StationClock(ctx, dev, StationClockInput{EmployeeID: id, NewPIN: "1234"}, noPhoto); !errors.Is(err, ErrEmployeeNotFound) {
			t.Fatalf("someone of another outlet or gone: %v", err)
		}
	}
	if findPerson(t, st, owner.ID) != nil {
		t.Fatal("someone whose hours are not followed is on the station")
	}

	in := StationClockInput{EmployeeID: cook.ID}
	if _, err := svc.StationClock(ctx, dev, in, noPhoto); !errors.Is(err, ErrPINNotSet) {
		t.Fatalf("no PIN yet: %v", err)
	}
	for _, weak := range []string{"12", "1111", "12a4", "1234567"} {
		in.NewPIN = weak
		if _, err := svc.StationClock(ctx, dev, in, noPhoto); !isRefusal(err) {
			t.Fatalf("PIN %q accepted: %v", weak, err)
		}
	}
	in.NewPIN = "4821"
	res, err := svc.StationClock(ctx, dev, in, func() string { return "photos/a.jpg" })
	if err != nil || res.Out || res.Name != "Asha" {
		t.Fatalf("first clock-in: %+v %v", res, err)
	}
	rec := client.AttendanceRecord.Query().Where(attendancerecord.EmployeeID(cook.ID)).OnlyX(ctx)
	if rec.CheckIn == nil || rec.Metadata["photo_in_url"] != "photos/a.jpg" || rec.Metadata["flagged"] == true {
		t.Fatalf("record %+v", rec)
	}
	punch := client.AttendancePunch.Query().Where(attendancepunch.EmployeeID(cook.ID)).OnlyX(ctx)
	if punch.Source != attendancepunch.SourceKiosk || punch.DeviceSn != dev.SerialNumber {
		t.Fatalf("punch %+v", punch)
	}

	// A photo is not taken before the PIN is right.
	in = StationClockInput{EmployeeID: cook.ID, PIN: "0000"}
	shots := 0
	shoot := func() string { shots++; return "photos/b.jpg" }
	if _, err := svc.StationClock(ctx, dev, in, shoot); !errors.Is(err, ErrPINWrong) || shots != 0 {
		t.Fatalf("wrong PIN: %v, photos %d", err, shots)
	}
	in.PIN = "4821"
	if _, err := svc.StationClock(ctx, dev, in, shoot); !errors.Is(err, ErrClockedIn) {
		t.Fatalf("second clock-in: %v", err)
	}
	in.Out = true
	if _, err := svc.StationClock(ctx, dev, in, shoot); !isRefusal(err) {
		t.Fatalf("clock-out right after clock-in: %v", err)
	}
	rec.Update().SetCheckIn(time.Now().Add(-4 * time.Hour)).ExecX(ctx)
	if res, err = svc.StationClock(ctx, dev, in, noPhoto); err != nil || !res.Out || res.Seconds < 4*3600-60 {
		t.Fatalf("clock-out: %+v %v", res, err)
	}
	st, err = svc.Station(ctx, dev)
	if err != nil {
		t.Fatal(err)
	}
	if p := findPerson(t, st, cook.ID); p.State != StationDone || !p.HasPIN || p.In == nil || p.Out == nil {
		t.Fatalf("after the day: %+v", p)
	}
	if rec = client.AttendanceRecord.GetX(ctx, rec.ID); rec.Metadata["photo_missing"] != true || rec.Metadata["flagged"] != true {
		t.Fatalf("a clock-out without a photo is not flagged: %v", rec.Metadata)
	}

	// Five wrong PINs lock the name; HR's reset opens it and the person chooses again.
	in.PIN = "9999"
	for i := 1; i <= clockPINMaxTries; i++ {
		_, err := svc.StationClock(ctx, dev, in, noPhoto)
		if want := map[bool]error{true: ErrPINLocked, false: ErrPINWrong}[i == clockPINMaxTries]; !errors.Is(err, want) {
			t.Fatalf("wrong PIN %d: %v, want %v", i, err, want)
		}
	}
	in.PIN = "4821"
	if _, err := svc.StationClock(ctx, dev, in, noPhoto); !errors.Is(err, ErrPINLocked) {
		t.Fatalf("right PIN while locked: %v", err)
	}
	if err := svc.ResetClockPIN(ctx, tenant, cook.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StationClock(ctx, dev, in, noPhoto); !errors.Is(err, ErrPINNotSet) {
		t.Fatalf("after the reset: %v", err)
	}
	if err := svc.ResetClockPIN(ctx, uuid.New(), cook.ID); !errors.Is(err, ErrEmployeeNotFound) {
		t.Fatalf("reset by another company: %v", err)
	}

	// A new link switches the old device off.
	_, fresh, err := svc.RelinkStation(ctx, tenant, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StationByToken(ctx, token); !errors.Is(err, ErrUnknownStation) {
		t.Fatalf("old link after a new one: %v", err)
	}
	if _, err := svc.StationByToken(ctx, fresh); err != nil {
		t.Fatal(err)
	}
}

// A shift started on the till clocks in whoever has not clocked in yet, and one ended there clocks
// them out; the company can turn that off, and somebody whose hours are not followed is left out.
func TestIntegration_TillShift(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	platform, tenant := uuid.New(), uuid.New()
	svc := NewService(client).WithSystemTenant(platform)
	add := func(name string) *ent.Employee {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SaveX(ctx)
	}
	waiter, barista, cook := add("Wafula"), add("Edda"), add("Asha")
	owner := add("Owner").Update().SetMetadata(map[string]any{"attendance_mode": AttendanceModeNone}).SaveX(ctx)
	start := time.Now().UTC().Truncate(time.Second).Add(-30 * time.Minute)
	till := func(e *ent.Employee, ended bool, at time.Time, want string) {
		t.Helper()
		got, err := svc.RecordTillShift(ctx, TillShift{Employee: e, Ended: ended, At: at, Outlet: "Cafe", Place: TillPlace{OwnTill: true}})
		if err != nil || got != want {
			t.Fatalf("%s ended=%v: %q %v, want %q", e.FirstName, ended, got, err, want)
		}
	}
	day := func(e *ent.Employee) *ent.AttendanceRecord {
		return client.AttendanceRecord.Query().Where(attendancerecord.EmployeeID(e.ID)).OnlyX(ctx)
	}

	till(owner, false, start, TillIgnored)
	till(waiter, true, start, TillIgnored) // ended without a clock-in
	till(waiter, false, start, TillRecorded)
	till(waiter, false, start, TillIgnored) // the event delivered again
	p := client.AttendancePunch.Query().Where(attendancepunch.EmployeeID(waiter.ID)).OnlyX(ctx)
	if p.Source != attendancepunch.SourcePos || p.Metadata["till"] != "Cafe" || p.Flagged || !p.PunchedAt.Equal(start) {
		t.Fatalf("punch %+v", p)
	}
	till(waiter, true, start.Add(20*time.Minute), TillRecorded)
	till(waiter, true, start.Add(10*time.Minute), TillIgnored) // an older end does not move the day back
	if r := day(waiter); r.CheckOut == nil || !r.CheckOut.Equal(start.Add(20*time.Minute)) {
		t.Fatalf("clock-out %v", r.CheckOut)
	}
	// Somebody who handed over the till and stayed can still clock out on the station.
	door, _, err := svc.CreateStation(ctx, tenant, "Door", nil)
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		view, err := svc.Station(ctx, door)
		if err != nil {
			t.Fatal(err)
		}
		return findPerson(t, view, waiter.ID).State
	}
	if got := state(); got != StationIn {
		t.Fatalf("after the till shift the station says %q", got)
	}
	if _, err := svc.StationClock(ctx, door, StationClockInput{EmployeeID: waiter.ID, NewPIN: "4821", Out: true}, noPhoto); err != nil {
		t.Fatal(err)
	}
	if r := day(waiter); !r.CheckOut.After(start.Add(20*time.Minute)) || state() != StationDone {
		t.Fatalf("the station did not end the day: %v, %q", r.CheckOut, state())
	}
	till(waiter, true, time.Now().Add(time.Minute), TillIgnored) // the station has the last word
	if got := state(); got != StationDone {
		t.Fatalf("a till shift ended after the clock-out reopened the day: %q", got)
	}
	// A clock-in made on the station earlier stays.
	client.AttendanceRecord.Create().SetTenantID(tenant).SetEmployeeID(barista.ID).SetDate(day(waiter).Date).
		SetCheckIn(start.Add(-10 * time.Minute)).SetStatus(attendancerecord.StatusPresent).ExecX(ctx)
	till(barista, false, start, TillIgnored)
	if r := day(barista); !r.CheckIn.Equal(start.Add(-10 * time.Minute)) {
		t.Fatalf("clock-in moved to %v", r.CheckIn)
	}

	// The platform's default reaches every company; the company's own choice wins and can go back.
	if _, err := svc.SaveSettings(ctx, platform, []byte(`{"till_clock":false,"station_photo":false}`)); err != nil {
		t.Fatal(err)
	}
	till(cook, false, start, TillIgnored)
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"till_clock":true,"auto_absent_enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.GetSettings(ctx, tenant); err != nil || !got.TillClock || got.StationPhoto {
		t.Fatalf("company settings %+v %v", got, err)
	}
	till(cook, false, start, TillRecorded)
	if got, err := svc.autoAbsentTenants(ctx); err != nil || len(got) != 1 || !got[tenant].AutoAbsentEnabled {
		t.Fatalf("companies that mark absences: %v %v", got, err)
	}
	if _, err := svc.ResetSettings(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.GetSettings(ctx, tenant); got.TillClock || got.AutoAbsentEnabled {
		t.Fatalf("after the reset: %+v", got)
	}
}

// A paper sheet is entered once and can be corrected; a day somebody clocked in is never touched.
func TestIntegration_MonthRegister(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	svc := NewService(client)
	tenant := uuid.New()
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	a := client.Employee.Create().SetTenantID(tenant).SetFirstName("Asha").SaveX(ctx)
	b := client.Employee.Create().SetTenantID(tenant).SetFirstName("Baraka").SaveX(ctx)
	gone := client.Employee.Create().SetTenantID(tenant).SetFirstName("Gone").SetTerminated(true).SetTerminatedAt(day(5)).SaveX(ctx)
	client.Employee.Create().SetTenantID(tenant).SetFirstName("Old").SetTerminated(true).SetTerminatedAt(day(1).AddDate(0, -2, 0)).ExecX(ctx)
	if _, err := svc.CheckIn(ctx, tenant, CheckInInput{EmployeeID: a.ID, Date: day(3), CheckIn: day(3).Add(5 * time.Hour), Source: "manual"}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.SaveRegister(ctx, tenant, []RegisterMark{
		{a.ID, day(1), MarkPresent}, {a.ID, day(2), MarkOff}, {a.ID, day(3), MarkAbsent}, {a.ID, day(4), MarkAbsent},
		{b.ID, day(1), MarkPresent}, {gone.ID, day(1), MarkPresent}, {uuid.New(), day(1), MarkPresent},
		{b.ID, time.Now().AddDate(1, 0, 0), MarkPresent},
	}, RegisterAuthor{})
	if err != nil || res.Saved != 5 || len(res.Skipped) != 3 {
		t.Fatalf("save: %+v %v", res, err)
	}
	// Baraka keeps the sheet, but not for Baraka.
	if res, err = svc.SaveRegister(ctx, tenant, []RegisterMark{{b.ID, day(8), MarkPresent}}, RegisterAuthor{EmployeeID: b.ID}); err != nil ||
		res.Saved != 0 || len(res.Skipped) != 1 {
		t.Fatalf("own day: %+v %v", res, err)
	}
	reg, err := svc.MonthRegister(ctx, tenant, day(15), nil)
	if err != nil || reg.Month != "2026-12" || reg.Days != 31 || len(reg.Rows) != 3 {
		t.Fatalf("register: %+v %v", reg, err)
	}
	row := reg.Rows[0]
	if row.Name != "Asha" || row.Days["2026-12-01"].Mark != MarkPresent || row.Days["2026-12-02"].Mark != MarkOff ||
		!row.Days["2026-12-03"].Clocked || row.Days["2026-12-04"].Mark != MarkAbsent || row.Totals[MarkPresent] != 2 {
		t.Fatalf("Asha's month: %+v", row)
	}

	// Corrections: absent to present, off to present, present to off, and a mark taken back.
	if res, err = svc.SaveRegister(ctx, tenant, []RegisterMark{
		{a.ID, day(4), MarkPresent}, {a.ID, day(2), MarkPresent}, {a.ID, day(1), MarkOff}, {b.ID, day(1), MarkClear},
	}, RegisterAuthor{}); err != nil || res.Saved != 4 {
		t.Fatalf("correct: %+v %v", res, err)
	}
	// Saving the same marks again changes nothing.
	if res, err = svc.SaveRegister(ctx, tenant, []RegisterMark{{a.ID, day(4), MarkPresent}, {a.ID, day(1), MarkOff}}, RegisterAuthor{}); err != nil || res.Saved != 2 {
		t.Fatalf("repeat: %+v %v", res, err)
	}
	if reg, err = svc.MonthRegister(ctx, tenant, day(1), nil); err != nil {
		t.Fatal(err)
	}
	row = reg.Rows[0]
	if row.Days["2026-12-01"].Mark != MarkOff || row.Days["2026-12-02"].Mark != MarkPresent || row.Days["2026-12-04"].Mark != MarkPresent || len(reg.Rows[1].Days) != 0 {
		t.Fatalf("after the corrections: %+v / %+v", row, reg.Rows[1])
	}
	if _, err := svc.SaveRegister(ctx, tenant, []RegisterMark{{a.ID, day(4), "X"}}, RegisterAuthor{}); !isRefusal(err) {
		t.Fatalf("unknown mark: %v", err)
	}
}

func isRefusal(err error) bool {
	var r *refuse.Error
	return errors.As(err, &r)
}
