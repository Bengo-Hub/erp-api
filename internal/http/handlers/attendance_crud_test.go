package handlers

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
)

// TestAttendanceRuleRosterOffDayUpdates: PUT and PATCH edit rules, rosters and off-days with the
// create validation, another tenant's row answers 404, and the list views carry employee names.
func TestAttendanceRuleRosterOffDayUpdates(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant, other := uuid.New(), uuid.New()
	svc := attendance.NewService(client)
	h := hrmRouter(tenant, NewAttendanceHandler(zap.NewNop(), svc).RegisterRoutes)
	call := func(method, path, body string) (int, map[string]any) { return selfCall(h, method, path, body, tenant) }
	ho := hrmRouter(other, NewAttendanceHandler(zap.NewNop(), svc).RegisterRoutes)
	callOther := func(method, path, body string) (int, map[string]any) { return selfCall(ho, method, path, body, other) }

	// Rules.
	code, rule := call(http.MethodPost, "/hrm/attendance/rules", `{"name":"Grace","rule_type":"late_policy","late_threshold_minutes":10}`)
	if code != http.StatusCreated {
		t.Fatalf("create rule: %d %v", code, rule)
	}
	ruleID := rule["id"].(string)
	code, body := call(http.MethodPut, "/hrm/attendance/rules/"+ruleID,
		`{"name":"Overtime","rule_type":"overtime_policy","overtime_threshold_hours":"9","overtime_rate_multiplier":"1.5","is_active":false}`)
	// Ent's JSON omits a false bool, so an inactive rule has no is_active key; it must not be true.
	if code != http.StatusOK || body["name"] != "Overtime" || body["rule_type"] != "overtime_policy" || body["is_active"] == true {
		t.Fatalf("update rule: %d %v", code, body)
	}
	if code, body := call(http.MethodPatch, "/hrm/attendance/rules/"+ruleID, `{"name":"x","rule_type":"nope"}`); code != http.StatusBadRequest || body["error"] != "invalid value for rule type" {
		t.Fatalf("bad rule_type must be a readable 400, got %d %v", code, body)
	}
	if code, _ := call(http.MethodPut, "/hrm/attendance/rules/"+ruleID, `{"name":"x","rule_type":"late_policy","late_penalty_value":"-1"}`); code != http.StatusBadRequest {
		t.Fatalf("negative penalty must be refused, got %d", code)
	}
	if code, _ := callOther(http.MethodPut, "/hrm/attendance/rules/"+ruleID, `{"name":"x","rule_type":"late_policy"}`); code != http.StatusNotFound {
		t.Fatalf("other tenant's rule must be 404, got %d", code)
	}

	jane := hrmEmployee(ctx, client, tenant, "Jane", "Wanjiru", "S-1001")
	peter := hrmEmployee(ctx, client, tenant, "Peter", "Otieno", "S-1002")

	// Rosters are read and saved whole.
	kitchen := fmt.Sprintf(`{"name":" Kitchen ","cycle_days":7,"start_date":"2026-11-02","people":[{"employee_id":%q,"days":[{"cycle_day":1,"start_time":"08:00","end_time":"17:00"},{"cycle_day":2,"is_off_day":true}]}]}`, jane.ID)
	code, roster := call(http.MethodPost, "/hrm/attendance/rosters", kitchen)
	if code != http.StatusCreated || roster["name"] != "Kitchen" {
		t.Fatalf("create roster: %d %v", code, roster)
	}
	rosterPath := "/hrm/attendance/rosters/" + roster["id"].(string)
	if code, got := call(http.MethodGet, rosterPath, ""); code != http.StatusOK || len(got["people"].([]any)) != 1 {
		t.Fatalf("read roster: %d %v", code, got)
	}
	if code, got := call(http.MethodPut, rosterPath, `{"name":"Kitchen","cycle_days":7,"start_date":"2026-11-02","people":[]}`); code != http.StatusOK || len(got["people"].([]any)) != 0 {
		t.Fatalf("empty roster: %d %v", code, got)
	}
	if code, got := call(http.MethodPut, rosterPath, `{"name":"","cycle_days":7,"start_date":"2026-11-02"}`); code != http.StatusBadRequest || got["error"] != "Give the roster a name." {
		t.Fatalf("a refused roster says why: %d %v", code, got)
	}
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if code, _ := callOther(m, rosterPath, `{"name":"x","cycle_days":7,"start_date":"2026-11-02"}`); code != http.StatusNotFound {
			t.Fatalf("other tenant's roster must be 404 on %s, got %d", m, code)
		}
	}
	if code, got := call(http.MethodGet, "/hrm/attendance/shift-patterns", ""); code != http.StatusOK || len(got["value"].(map[string]any)["patterns"].([]any)) == 0 {
		t.Fatalf("shift patterns have defaults: %d %v", code, got)
	}

	// Off days.
	code, off := call(http.MethodPost, "/hrm/attendance/off-days", fmt.Sprintf(`{"employee_id":%q,"date":"2026-11-20","reason":"Family event"}`, jane.ID))
	if code != http.StatusCreated {
		t.Fatalf("create off-day: %d %v", code, off)
	}
	offID := off["id"].(string)
	code, body = call(http.MethodPut, "/hrm/attendance/off-days/"+offID, fmt.Sprintf(`{"employee_id":%q,"date":"2026-11-21","reason":""}`, peter.ID))
	if code != http.StatusOK || body["employee_id"] != peter.ID.String() || body["reason"] != nil {
		t.Fatalf("update off-day: %d %v", code, body)
	}
	if code, _ := call(http.MethodPut, "/hrm/attendance/off-days/"+offID, `{"employee_id":"nope","date":"2026-11-21"}`); code != http.StatusBadRequest {
		t.Fatalf("bad employee_id must be 400, got %d", code)
	}
	if code, _ := callOther(http.MethodPut, "/hrm/attendance/off-days/"+offID, fmt.Sprintf(`{"employee_id":%q,"date":"2026-11-21"}`, peter.ID)); code != http.StatusNotFound {
		t.Fatalf("other tenant's off-day must be 404, got %d", code)
	}
	_, list := call(http.MethodGet, "/hrm/attendance/off-days", "")
	if _, rows := listTotal(t, list); len(rows) != 1 || rows[0].(map[string]any)["employee_name"] != "Peter Otieno" {
		t.Fatalf("off-day list must carry the employee name: %v", list)
	}

	// Overrides written by the planner carry the shift hours and the planner marker.
	night := client.WorkShift.Create().SetTenantID(tenant).SetName("Night").SetStartTime("20:00").SetEndTime("05:00").SaveX(ctx)
	if _, err := svc.UpsertPlannerCell(ctx, tenant, attendance.PlannerCellInput{EmployeeID: jane.ID, Date: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), WorkShiftID: &night.ID}); err != nil {
		t.Fatal(err)
	}
	_, list = call(http.MethodGet, "/hrm/attendance/overrides", "")
	_, rows := listTotal(t, list)
	if len(rows) != 1 {
		t.Fatalf("overrides: %v", list)
	}
	o := rows[0].(map[string]any)
	if o["shift_name"] != "Night" || o["shift_start_time"] != "20:00" || o["shift_end_time"] != "05:00" ||
		o["from_planner"] != true || o["reason"] != attendance.PlannerReason || o["employee_name"] != "Jane Wanjiru" {
		t.Fatalf("planner override view: %v", o)
	}

	// Timesheets list carries the employee name.
	if code, body := call(http.MethodPost, "/hrm/attendance/timesheets", fmt.Sprintf(`{"employee_id":%q,"period_start":"2026-11-01","period_end":"2026-11-30"}`, jane.ID)); code != http.StatusCreated {
		t.Fatalf("create timesheet: %d %v", code, body)
	}
	_, list = call(http.MethodGet, "/hrm/attendance/timesheets", "")
	if _, rows := listTotal(t, list); len(rows) != 1 || rows[0].(map[string]any)["employee_name"] != "Jane Wanjiru" || rows[0].(map[string]any)["employee_number"] != "S-1001" {
		t.Fatalf("timesheet list must carry the employee name and number: %v", list)
	}
	_, list = call(http.MethodGet, "/hrm/attendance/timesheets?status=submitted", "")
	if total, _ := listTotal(t, list); total != 0 {
		t.Fatalf("approvals queue must hold only submitted timesheets: %v", list)
	}
}
