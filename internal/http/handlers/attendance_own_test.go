package handlers

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/timesheet"
)

// A typed-in day is a paid day. Whoever keeps the attendance does it for others; for themselves it takes
// somebody else, like every other request.
func TestNobodyKeepsTheirOwnAttendance(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant, user := uuid.New(), uuid.NewString()
	me := hrmEmployee(ctx, client, tenant, "Halima", "Mfano", "S-1")
	other := hrmEmployee(ctx, client, tenant, "Peter", "Mfano", "S-2")
	claims := serviceClaims()
	claims.TenantID, claims.Subject = tenant.String(), user
	h := selfRouter(t, client, claims, map[string]uuid.UUID{user: me.ID})
	came := time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC)
	day := came.Truncate(24 * time.Hour)

	type call struct{ method, path, body string }
	calls := func(e *ent.Employee) []call {
		rec := client.AttendanceRecord.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetDate(day).SetCheckIn(came).
			SetStatus(attendancerecord.StatusPresent).SetMetadata(map[string]any{"flagged": true}).SaveX(ctx)
		off := client.OffDay.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetDate(day.AddDate(0, 0, 9)).SaveX(ctx)
		sheet := client.Timesheet.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetPeriodStart(day).SetPeriodEnd(day.AddDate(0, 0, 6)).
			SetStatus(timesheet.StatusSubmitted).SaveX(ctx)
		who := e.ID.String()
		return []call{
			{http.MethodPost, "records/" + rec.ID.String() + "/answer-flag", `{"at_work":true}`},
			{http.MethodPost, "records/" + rec.ID.String() + "/check-out", `{"check_out":"2026-12-03T13:00:00Z"}`},
			{http.MethodPost, "records/check-in", fmt.Sprintf(`{"employee_id":%q,"date":"2026-12-04","check_in":"2026-12-04T05:00:00Z"}`, who)},
			{http.MethodPost, "off-days", fmt.Sprintf(`{"employee_id":%q,"date":"2026-12-10"}`, who)},
			{http.MethodPut, "off-days/" + off.ID.String(), fmt.Sprintf(`{"employee_id":%q,"date":"2026-12-13"}`, who)},
			{http.MethodDelete, "off-days/" + off.ID.String(), ""},
			{http.MethodPost, "timesheets/" + sheet.ID.String() + "/approve", "{}"},
		}
	}
	for _, c := range calls(me) {
		if code, body := selfCall(h, c.method, "/hrm/attendance/"+c.path, c.body, tenant); code != http.StatusForbidden || body["code"] != "own_request" {
			t.Errorf("my own %s %s: %d %v", c.method, c.path, code, body)
		}
	}
	for _, c := range calls(other) {
		if code, body := selfCall(h, c.method, "/hrm/attendance/"+c.path, c.body, tenant); code >= 300 {
			t.Errorf("for somebody else %s %s: %d %v", c.method, c.path, code, body)
		}
	}

	marks := fmt.Sprintf(`{"marks":[{"employee_id":%q,"date":"2026-12-07","mark":"P"},{"employee_id":%q,"date":"2026-12-07","mark":"P"}]}`, me.ID, other.ID)
	code, body := selfCall(h, http.MethodPut, "/hrm/attendance/register", marks, tenant)
	if skipped, _ := body["skipped"].([]any); code != http.StatusOK || body["saved"] != float64(1) || len(skipped) != 1 {
		t.Errorf("the month sheet: %d %v", code, body)
	}

	if code, body := selfCall(h, http.MethodPost, "/hrm/attendance/records/"+uuid.NewString()+"/answer-flag", `{"at_work":true}`, tenant); code != http.StatusNotFound {
		t.Errorf("a record that is not there: %d %v", code, body)
	}
	unreadable := fmt.Sprintf(`{"employee_id":%q,"check_in":"eight"}`, other.ID)
	if code, body := selfCall(h, http.MethodPost, "/hrm/attendance/records/check-in", unreadable, tenant); code != http.StatusBadRequest {
		t.Errorf("a check-in nobody can read: %d %v", code, body)
	}
	if code, body := selfCall(h, http.MethodGet, "/hrm/attendance/records?review=nonsense", "", tenant); code != http.StatusBadRequest {
		t.Errorf("an unknown filter: %d %v", code, body)
	}
}
