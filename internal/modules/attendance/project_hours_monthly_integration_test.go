package attendance

import (
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent/timesheet"
)

// Approved hours are summed per project and calendar month: billable and unbilled split out,
// drafts, submitted sheets, other projects and other tenants left out, every month of the range
// present, and the range bounded.
func TestIntegration_ProjectHoursMonthly(t *testing.T) {
	f := newBillingFixture(t)
	project, quiet, other := uuid.New(), uuid.New(), uuid.New()
	approved := f.sheet(f.employee.ID, timesheet.StatusApproved, "2026-10-26")
	submitted := f.sheet(f.employee.ID, timesheet.StatusSubmitted, "2026-11-02")
	draft := f.sheet(f.employee.ID, timesheet.StatusDraft, "2026-11-09")

	f.entry(approved, project, "2026-10-01", true, "8", "0")
	f.entry(approved, project, "2026-10-31", true, "2", "1.5") // last day of October
	f.entry(approved, project, "2026-10-15", false, "3", "0")  // approved, not billable
	f.entry(approved, project, "2026-11-01", true, "6", "0")   // first day of November
	f.entry(approved, project, "2026-11-20", true, "4", "0")   // reserved below
	f.entry(approved, project, "2026-12-01", true, "9", "0")   // after the range
	f.entry(approved, project, "2026-09-30", true, "9", "0")   // before the range
	f.entry(submitted, project, "2026-11-03", true, "5", "0")  // timesheet not approved
	f.entry(draft, project, "2026-11-10", true, "7", "0")      // drafts never count
	f.entry(approved, other, "2026-11-04", true, "8", "0")     // another project

	// A billing run took 20 November, so it is billable but no longer unbilled.
	if _, err := f.svc.ReserveBillableEntries(f.ctx, f.tenant, project, day("2026-11-20"), day("2026-11-20"), uuid.New()); err != nil {
		t.Fatal(err)
	}

	got, err := f.svc.ProjectHoursMonthly(f.ctx, f.tenant, []uuid.UUID{project, quiet}, day("2026-10-01"), day("2026-11-01"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ProjectID != project || got[1].ProjectID != quiet {
		t.Fatalf("projects = %+v, want both in the order asked", got)
	}
	want := []struct{ month, approved, billable, unbilled string }{
		{"2026-10", "14.5", "11.5", "11.5"},
		{"2026-11", "10", "10", "6"},
	}
	if len(got[0].Months) != len(want) {
		t.Fatalf("months = %+v, want %d", got[0].Months, len(want))
	}
	for i, w := range want {
		m := got[0].Months[i]
		if m.Month != w.month || !m.ApprovedHours.Equal(decimal.RequireFromString(w.approved)) ||
			!m.BillableHours.Equal(decimal.RequireFromString(w.billable)) || !m.UnbilledBillableHours.Equal(decimal.RequireFromString(w.unbilled)) {
			t.Errorf("month %d = %s %s/%s/%s, want %+v", i, m.Month, m.ApprovedHours, m.BillableHours, m.UnbilledBillableHours, w)
		}
	}
	for _, m := range got[1].Months {
		if !m.ApprovedHours.IsZero() || !m.BillableHours.IsZero() || !m.UnbilledBillableHours.IsZero() {
			t.Errorf("quiet project month %s = %+v, want zeros", m.Month, m)
		}
	}

	// Another tenant sees none of it.
	if theirs, err := f.svc.ProjectHoursMonthly(f.ctx, uuid.New(), []uuid.UUID{project}, day("2026-10-01"), day("2026-11-01")); err != nil {
		t.Fatal(err)
	} else if !theirs[0].Months[0].ApprovedHours.IsZero() || !theirs[0].Months[1].ApprovedHours.IsZero() {
		t.Fatalf("another tenant read %+v", theirs[0].Months)
	}

	// Ranges: reversed and longer than 24 months are refused; exactly 24 is fine.
	if _, err := f.svc.ProjectHoursMonthly(f.ctx, f.tenant, []uuid.UUID{project}, day("2026-11-01"), day("2026-10-01")); err != ErrMonthRange {
		t.Fatalf("reversed range = %v, want ErrMonthRange", err)
	}
	if _, err := f.svc.ProjectHoursMonthly(f.ctx, f.tenant, []uuid.UUID{project}, day("2025-01-01"), day("2027-01-01")); err != ErrMonthRange {
		t.Fatalf("25 months = %v, want ErrMonthRange", err)
	}
	if full, err := f.svc.ProjectHoursMonthly(f.ctx, f.tenant, []uuid.UUID{project}, day("2025-01-01"), day("2026-12-01")); err != nil || len(full[0].Months) != MaxProjectHoursMonths {
		t.Fatalf("24 months = %v, %v", full, err)
	}
	if _, err := f.svc.ProjectHoursMonthly(f.ctx, f.tenant, make([]uuid.UUID, MaxProjectHoursBatch+1), day("2026-10-01"), day("2026-11-01")); err == nil {
		t.Fatal("oversized batch must be refused")
	}
}
