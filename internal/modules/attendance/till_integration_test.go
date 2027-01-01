package attendance

import (
	"context"
	"testing"
	"time"

	"github.com/Bengo-Hub/httpware/geo"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
)

// The POS opens in any browser. A shift started on a phone at home must not clock anybody in, and one
// ended there must not stretch the day; the outlet's own till and a place inside the fence do count.
func TestIntegration_TillShiftPlace(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	svc := NewService(client).WithSystemTenant(uuid.New())
	add := func(name string, meta map[string]any) *ent.Employee {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetMetadata(meta).SaveX(ctx)
	}
	waiter, rider, owner := add("Wafula", nil), add("Rita", map[string]any{"attendance_mode": AttendanceModeField}),
		add("Owner", map[string]any{"attendance_mode": AttendanceModeNone})
	start := time.Now().UTC().Truncate(time.Second).Add(-40 * time.Minute)
	gate := geo.Point{Lat: -1.2921, Lng: 36.8219}
	near, far := geo.Point{Lat: -1.2925, Lng: 36.8219}, geo.Point{Lat: -1.3021, Lng: 36.8219}
	check := func(e *ent.Employee, place TillPlace, follows, counts bool, reason, state string) {
		t.Helper()
		a, err := svc.TillCheck(ctx, tenant, e.ID, place)
		if err != nil || a.Follows != follows || a.Counts != counts || a.Reason != reason || a.State != state {
			t.Fatalf("%s: %+v %v, want follows=%v counts=%v %q %q", e.FirstName, a, err, follows, counts, reason, state)
		}
	}
	till := func(e *ent.Employee, ended bool, at time.Time, place TillPlace, want string) {
		t.Helper()
		got, err := svc.RecordTillShift(ctx, TillShift{Employee: e, Ended: ended, At: at, Place: place})
		if err != nil || got != want {
			t.Fatalf("%s ended=%v: %q %v, want %q", e.FirstName, ended, got, err, want)
		}
	}
	days := func(e *ent.Employee) int {
		return client.AttendanceRecord.Query().Where(attendancerecord.EmployeeID(e.ID)).CountX(ctx)
	}

	// No fence drawn: a location proves nothing, so none is asked for.
	check(waiter, TillPlace{}, true, false, TillNoSite, StationOut)
	check(waiter, TillPlace{Location: &near}, true, false, TillNoSite, StationOut)
	check(owner, TillPlace{OwnTill: true}, false, false, "", "")
	till(waiter, false, start, TillPlace{Location: &near}, TillAway)

	client.WorkSite.Create().SetTenantID(tenant).SetName("Main gate").SetCenterLat(gate.Lat).SetCenterLng(gate.Lng).SetRadiusM(100).ExecX(ctx)
	check(waiter, TillPlace{}, true, false, TillNeedsLocation, StationOut)
	check(waiter, TillPlace{Location: &geo.Point{}}, true, false, TillNeedsLocation, StationOut)
	check(waiter, TillPlace{Location: &far, AccuracyM: 5000}, true, false, TillOutside, StationOut) // a poor fix earns no slack
	check(waiter, TillPlace{Location: &near, AccuracyM: 20}, true, true, "", StationOut)
	check(waiter, TillPlace{OwnTill: true}, true, true, "", StationOut)
	till(waiter, false, start, TillPlace{}, TillAway)
	till(waiter, false, start, TillPlace{Location: &far}, TillAway)
	if days(waiter) != 0 {
		t.Fatal("a shift started away from work left an attendance record")
	}

	till(waiter, false, start, TillPlace{Location: &near, AccuracyM: 20}, TillRecorded)
	check(waiter, TillPlace{}, true, false, TillNeedsLocation, StationIn)
	p := client.AttendancePunch.Query().Where(attendancepunch.EmployeeID(waiter.ID)).OnlyX(ctx)
	tag, _ := p.Metadata["geo"].(map[string]any)
	if p.Source != attendancepunch.SourcePos || p.Metadata["own_till"] != false || tag["inside"] != true || tag["site_name"] != "Main gate" {
		t.Fatalf("punch %+v", p.Metadata)
	}
	// Ending the shift from home leaves the day open for HR; ending it on the till closes it.
	till(waiter, true, start.Add(30*time.Minute), TillPlace{Location: &far}, TillAway)
	if r := client.AttendanceRecord.Query().Where(attendancerecord.EmployeeID(waiter.ID)).OnlyX(ctx); r.CheckOut != nil {
		t.Fatalf("clocked out from home at %v", r.CheckOut)
	}
	till(waiter, true, start.Add(20*time.Minute), TillPlace{OwnTill: true}, TillRecorded)

	// Field staff clock in anywhere, and a company that does not check locations keeps the old way.
	till(rider, false, start, TillPlace{}, TillRecorded)
	cook := add("Asha", nil)
	till(cook, false, start, TillPlace{}, TillAway)
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"geo_mode":"off"}`)); err != nil {
		t.Fatal(err)
	}
	till(cook, false, start, TillPlace{}, TillRecorded)
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"till_clock":false}`)); err != nil {
		t.Fatal(err)
	}
	check(cook, TillPlace{OwnTill: true}, false, false, "", "")
}
