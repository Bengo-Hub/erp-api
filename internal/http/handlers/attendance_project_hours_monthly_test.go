package handlers

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The monthly read validates its query before touching the database.
func TestProjectHoursMonthlyValidation(t *testing.T) {
	tenant := uuid.New()
	h := selfRouter(t, nil, serviceClaims(), nil)
	path := "/hrm/attendance/timesheets/project-hours/monthly"
	id := uuid.NewString()
	if code, _ := selfCall(h, http.MethodGet, path+"?project_ids="+id+"&from=2026-10&to=2026-11", "", uuid.Nil); code != http.StatusBadRequest {
		t.Fatalf("service call without X-Tenant-ID: %d, want 400", code)
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = uuid.NewString()
	}
	// No project, not a UUID, a date instead of a month, from missing, 101 projects.
	for _, q := range []string{
		"?from=2026-10&to=2026-11",
		"?project_ids=nope&from=2026-10&to=2026-11",
		"?project_ids=" + id + "&from=2026-10-01&to=2026-11",
		"?project_ids=" + id + "&to=2026-11",
		"?project_ids=" + strings.Join(many, ",") + "&from=2026-10&to=2026-11",
	} {
		if code, _ := selfCall(h, http.MethodGet, path+q, "", tenant); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, code)
		}
	}
}

// Against Postgres: a reversed or too long range is 400; a valid one answers every month.
func TestProjectHoursMonthlyShape(t *testing.T) {
	client := handlersTestClient(t)
	tenant := uuid.New()
	h := selfRouter(t, client, serviceClaims(), nil)
	path := "/hrm/attendance/timesheets/project-hours/monthly?project_ids=" + uuid.NewString()
	for _, r := range [][2]string{{"2026-11", "2026-10"}, {"2025-01", "2027-01"}} {
		if code, _ := selfCall(h, http.MethodGet, path+"&from="+r[0]+"&to="+r[1], "", tenant); code != http.StatusBadRequest {
			t.Errorf("range %v: %d, want 400", r, code)
		}
	}
	code, out := selfCall(h, http.MethodGet, path+"&from=2026-10&to=2026-12", "", tenant)
	if code != http.StatusOK {
		t.Fatalf("monthly: %d %v", code, out)
	}
	data, _ := out["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("data = %v, want one project", out["data"])
	}
	months, _ := data[0].(map[string]any)["months"].([]any)
	if len(months) != 3 {
		t.Fatalf("months = %v, want three", months)
	}
	first, _ := months[0].(map[string]any)
	if first["month"] != "2026-10" || first["approved_hours"] != "0" || first["billable_hours"] != "0" || first["unbilled_billable_hours"] != "0" {
		t.Fatalf("first month = %v", first)
	}
}
