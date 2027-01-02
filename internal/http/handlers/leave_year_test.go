package handlers

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent/leavebalance"
)

// TestLeaveDaysOfAYear: somebody who joins during the year gets annual leave by month and the other
// leave in full, a company changes that rule for itself, and the limit holds before the daily run has
// written a balance, for a new employee as well as for leave booked into next year.
func TestLeaveDaysOfAYear(t *testing.T) {
	e := newLeaveEnv(t)
	ctx := context.Background()
	hr := e.hr(e.tenant)
	year := time.Now().UTC().Year()
	annual := e.c.LeaveCategory.Create().SetTenantID(e.tenant).SetName("Annual Leave").SetDefaultAnnualDays(decimal.NewFromInt(21)).
		SetAllowCarryover(true).SetMaxCarryoverDays(decimal.NewFromInt(5)).SaveX(ctx).ID
	sick := e.c.LeaveCategory.Create().SetTenantID(e.tenant).SetName("Sick Leave").SetDefaultAnnualDays(decimal.NewFromInt(14)).SaveX(ctx).ID
	hire := func(first, number string, joined time.Time) uuid.UUID {
		id := hrmEmployee(ctx, e.c, e.tenant, first, "Otieno", number).ID
		e.c.HRDetails.Create().SetTenantID(e.tenant).SetEmployeeID(id).SetDateJoined(joined).SaveX(ctx)
		return id
	}
	july := hire("Asha", "Y-1", time.Date(year, time.July, 1, 0, 0, 0, 0, time.UTC))
	older := hire("Baraka", "Y-2", time.Date(year-3, time.May, 2, 0, 0, 0, 0, time.UTC))
	owner := hrmEmployee(ctx, e.c, e.tenant, "Chebet", "Otieno", "Y-3")
	owner.Update().SetIsDirector(true).ExecX(ctx)

	november := func(emp uuid.UUID, y int) map[string]any {
		t.Helper()
		code, b := hr(http.MethodGet, previewPath(emp, annual, fmt.Sprintf("%d-11-02", y), fmt.Sprintf("%d-11-27", y)), "")
		if code != http.StatusOK {
			t.Fatalf("preview: %d %v", code, b)
		}
		return b
	}
	// No balance written yet: most of November is more than half a year gives.
	if b := november(july, year); b["remaining_balance"] != "10.5" || b["refused"] != true {
		t.Fatalf("new employee before the daily run: %v", b)
	}
	if b := november(older, year); b["remaining_balance"] != "21" || b["refused"] != false {
		t.Fatalf("older employee before the daily run: %v", b)
	}
	if b := november(owner.ID, year); b["remaining_balance"] != nil || b["refused"] != false {
		t.Fatalf("a director outside the staff rules has no limit: %v", b)
	}

	entitled := func(emp, cat uuid.UUID) string {
		t.Helper()
		return e.c.LeaveBalance.Query().Where(leavebalance.EmployeeID(emp), leavebalance.CategoryID(cat), leavebalance.Year(year)).OnlyX(ctx).DaysEntitled.String()
	}
	accrue := func() {
		t.Helper()
		if code, b := hr(http.MethodPost, "/hrm/leave/accrue", ""); code != http.StatusOK || b["processed"] != float64(4) {
			t.Fatalf("accrue: %d %v", code, b)
		}
	}
	accrue()
	if entitled(july, annual) != "10.5" || entitled(july, sick) != "14" || entitled(older, annual) != "21" {
		t.Fatalf("days: %s annual, %s sick, %s for the older employee", entitled(july, annual), entitled(july, sick), entitled(older, annual))
	}
	// Next year: its own days and five of the ten and a half left.
	if b := november(july, year+1); b["remaining_balance"] != "26" {
		t.Fatalf("next year: %v", b)
	}

	// The rule is the platform's until the company changes it, and a change counts at once.
	path := "/hrm/leave/settings/days"
	if code, b := hr(http.MethodGet, path, ""); code != http.StatusOK || b["value"].(map[string]any)["first_year"] != "by_month" {
		t.Fatalf("rule: %d %v", code, b)
	}
	if code, _ := hr(http.MethodPut, path, `{"first_year":"some"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown rule: %d", code)
	}
	if code, _ := e.staff(july, "hrm.leave.view")(http.MethodPut, path, `{"first_year":"full"}`); code != http.StatusForbidden {
		t.Fatalf("staff must not change the rule: %d", code)
	}
	if code, b := hr(http.MethodPut, path, `{"first_year":"full"}`); code != http.StatusOK || entitled(july, annual) != "21" {
		t.Fatalf("full from the start: %d %v, %s days", code, b, entitled(july, annual))
	}
	if code, _ := hr(http.MethodDelete, path, ""); code != http.StatusOK || entitled(july, annual) != "10.5" {
		t.Fatalf("back to the platform's rule: %d, %s days", code, entitled(july, annual))
	}

	// Days HR sets for a person count as they are, and the daily run keeps them.
	body := fmt.Sprintf(`{"employee_id":%q,"category_id":%q,"year":%d,"days_entitled":"12"}`, july, annual, year)
	if code, b := hr(http.MethodPost, "/hrm/leave/entitlements", body); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("entitlement: %d %v", code, b)
	}
	accrue()
	if entitled(july, annual) != "12" {
		t.Fatalf("what HR set is gone: %s days", entitled(july, annual))
	}
}
