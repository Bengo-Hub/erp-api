package attendance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
)

// A clock-in from a phone nobody can place waits for an answer, and the day is not paid when the answer
// is no. A forgotten clock-out is listed too, and HR fills gaps without writing over what is there.
func TestIntegration_DaysToReview(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	svc := NewService(client).WithSystemTenant(uuid.New())
	add := func(name string) *ent.Employee {
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SaveX(ctx)
	}
	asha, baraka := add("Asha"), add("Baraka")
	phone := SelfClockInput{Lat: -1.3021, Lng: 36.8219, AccuracyM: 10}

	// No work site is drawn.
	res, err := svc.SelfClock(ctx, tenant, asha.ID, false, phone)
	if err != nil || !res.Flagged || res.Fence.Checked {
		t.Fatalf("flag mode without a work site: %+v %v", res, err)
	}
	if _, err := svc.SaveSettings(ctx, tenant, []byte(`{"geo_mode":"block"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SelfClock(ctx, tenant, baraka.ID, false, phone); !errors.Is(err, ErrNoWorkSite) {
		t.Fatalf("block mode without a work site: %v", err)
	}

	// Baraka came three days ago and never clocked out.
	came := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -3)
	byHand := CheckInInput{EmployeeID: baraka.ID, CheckIn: came, Source: sourceManual}
	open, err := svc.CheckIn(ctx, tenant, byHand)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckIn(ctx, tenant, byHand); !isRefusal(err) {
		t.Fatalf("a typed check-in over a clock-in: %v", err)
	}
	list := func(review string) []RecordView {
		t.Helper()
		rows, total, err := svc.ListRecords(ctx, tenant, ListFilter{Review: review}, 20, 0)
		if err != nil || total != len(rows) {
			t.Fatalf("list %q: %d rows of %d, %v", review, len(rows), total, err)
		}
		return svc.RecordViews(ctx, tenant, rows)
	}
	if got := list(ReviewFlagged); len(got) != 1 || got[0].EmployeeID != asha.ID || len(got[0].Review) != 1 || got[0].Review[0] != ReviewFlagged {
		t.Fatalf("flagged: %+v", got)
	}
	if got := list(ReviewNoClockOut); len(got) != 1 || got[0].EmployeeID != baraka.ID || len(got[0].Review) != 1 || got[0].Review[0] != ReviewNoClockOut {
		t.Fatalf("no clock-out: %+v", got)
	}
	if got := list(reviewAny); len(got) != 2 {
		t.Fatalf("anything to look at: %d rows, want 2", len(got))
	}
	if _, _, err := svc.ListRecords(ctx, tenant, ListFilter{Review: "nonsense"}, 20, 0); !isRefusal(err) {
		t.Fatalf("unknown review: %v", err)
	}

	// Payroll hears about the same day, as long as the person was employed on it.
	day := dateOnly(open.Date)
	review := func(from, to time.Time) []time.Time {
		t.Helper()
		days, err := svc.MonthPayDays(ctx, tenant, day, map[uuid.UUID]DayRange{baraka.ID: {From: from, To: to}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return days[baraka.ID].Review[ReviewNoClockOut]
	}
	if got := review(day, day); len(got) != 1 || !got[0].Equal(day) {
		t.Fatalf("payroll sees %v, want %s", got, day)
	}
	if got := review(day.AddDate(0, 0, 1), day.AddDate(0, 0, 1)); len(got) != 0 {
		t.Fatalf("a day before the person joined: %v", got)
	}

	if _, err := svc.CheckOut(ctx, tenant, open.ID, came.Add(8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckOut(ctx, tenant, open.ID, came.Add(9*time.Hour)); !isRefusal(err) {
		t.Fatalf("a typed check-out over a clock-out: %v", err)
	}
	if got := list(ReviewNoClockOut); len(got) != 0 {
		t.Fatalf("after the clock-out: %+v", got)
	}

	// The answer is no: the day counts as absent, and the times stay on record.
	refused, err := svc.AnswerFlag(ctx, tenant, res.Record.ID, FlagAnswer{Note: "  At home  "})
	if err != nil || refused.Status != attendancerecord.StatusAbsent || refused.CheckIn != nil || refused.Metadata[metaFlagged] != false {
		t.Fatalf("not at work: %+v %v", refused, err)
	}
	kept, _ := refused.Metadata["corrections"].([]any)
	if len(kept) != 1 || kept[0].(map[string]any)["reason"] != "At home" || kept[0].(map[string]any)["before"].(map[string]any)["check_in"] == nil {
		t.Fatalf("the times are gone: %+v", refused.Metadata)
	}
	if _, err := svc.AnswerFlag(ctx, tenant, res.Record.ID, FlagAnswer{AtWork: true}); !isRefusal(err) {
		t.Fatalf("a second answer: %v", err)
	}
	if got := list(reviewAny); len(got) != 0 {
		t.Fatalf("still to look at: %+v", got)
	}

	// The answer is yes: the day stays as it was.
	flagged := client.AttendanceRecord.Create().SetTenantID(tenant).SetEmployeeID(asha.ID).SetDate(day).SetCheckIn(came).
		SetStatus(attendancerecord.StatusPresent).SetMetadata(map[string]any{metaFlagged: true}).SaveX(ctx)
	if got, err := svc.AnswerFlag(ctx, tenant, flagged.ID, FlagAnswer{AtWork: true}); err != nil || got.CheckIn == nil || got.Status != attendancerecord.StatusPresent {
		t.Fatalf("at work: %+v %v", got, err)
	}
	if _, err := svc.AnswerFlag(ctx, uuid.New(), flagged.ID, FlagAnswer{AtWork: true}); !ent.IsNotFound(err) {
		t.Fatalf("another company's record: %v", err)
	}
}
