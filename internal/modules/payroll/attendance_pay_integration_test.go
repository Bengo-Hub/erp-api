package payroll

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancededuction"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/leaverequest"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

// The run pays what the month sheet says: absent days and unpaid leave come off at the pay divided by
// the days of the month, empty days are paid and named, and the company can change every part of it.
func TestIntegration_PayByAttendance(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	d := decimal.RequireFromString
	system := uuid.New()
	set := payrollsettings.NewService(client, system)
	seedPlatformPayroll(t, ctx, client, set)
	svc := NewService(client, set)
	tenant := uuid.New()
	oct := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC) // 31 days, 22 of them Monday to Friday
	day := func(n int) time.Time { return oct.AddDate(0, 0, n-1) }

	hire := func(name, kind, salary string, joined *time.Time) *ent.Employee {
		t.Helper()
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetLastName("Test").SaveX(ctx)
		client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetEmploymentType(kind).SetNillableDateJoined(joined).SaveX(ctx)
		client.SalaryDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetMonthlySalary(d(salary)).SaveX(ctx)
		return e
	}
	long, mid := oct.AddDate(-1, 0, 0), day(15)
	full := hire("Full", "permanent", "31000", &long)
	missed := hire("Missed", "casual", "31000", &long)
	joiner := hire("Joiner", "casual", "5000", &mid)
	away := hire("Away", "casual", "31000", &long)
	gaps := hire("Gaps", "casual", "31000", &long)
	hire("Fee", "consultant", "50000", &long)

	// The month sheet, filled in from Monday to Friday.
	sheet := attendance.NewService(client).WithSystemTenant(system)
	var marks []attendance.RegisterMark
	mark := func(e *ent.Employee, n int, m string) {
		marks = append(marks, attendance.RegisterMark{EmployeeID: e.ID, Date: day(n), Mark: m})
	}
	for n := 1; n <= 31; n++ {
		if wd := day(n).Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		mark(full, n, attendance.MarkPresent)
		if n == 6 || n == 7 || n == 8 {
			mark(missed, n, attendance.MarkAbsent)
		} else {
			mark(missed, n, attendance.MarkPresent)
		}
		if n >= 15 && n != 20 && n != 21 {
			mark(joiner, n, attendance.MarkPresent)
		}
		if n < 12 || n > 18 {
			mark(away, n, attendance.MarkPresent)
		}
		if n < 28 {
			mark(gaps, n, attendance.MarkPresent)
		}
	}
	mark(joiner, 20, attendance.MarkAbsent)
	mark(joiner, 21, attendance.MarkAbsent)
	if res, err := sheet.SaveRegister(ctx, tenant, marks, attendance.RegisterAuthor{}); err != nil || len(res.Skipped) > 0 {
		t.Fatalf("month sheet: %+v %v", res, err)
	}
	unpaid := client.LeaveCategory.Create().SetTenantID(system).SetName("Unpaid Leave").SetIsPaid(false).SaveX(ctx)
	client.LeaveRequest.Create().SetTenantID(tenant).SetEmployeeID(away.ID).SetCategoryID(unpaid.ID).
		SetStartDate(day(12)).SetEndDate(day(18)).SetStatus(leaverequest.StatusApproved).SaveX(ctx)
	// An absence HR approved under the old way does not come off a second time.
	client.AttendanceDeduction.Create().SetTenantID(tenant).SetEmployeeID(missed.ID).SetPeriod(oct).SetKind(attendancededuction.KindAbsence).
		SetOccurrences(3).SetBasis("3 days").SetAmount(d("4227.27")).SetStatus(attendancededuction.StatusApproved).SaveX(ctx)

	run := func(persist bool) map[string]LineResult {
		t.Helper()
		rep, err := svc.RunAll(ctx, RunParams{TenantID: tenant, Period: oct, Persist: persist, RecoverAdvances: true})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]LineResult{}
		for _, l := range rep.Lines {
			out[strings.TrimSuffix(l.EmployeeName, " Test")] = l
		}
		return out
	}
	check := func(when string, lines map[string]LineResult, gross map[string]string) {
		t.Helper()
		for name, want := range gross {
			if got := lines[name].Result.GrossPay; !got.Equal(d(want)) {
				t.Errorf("%s: %s gross = %s, want %s", when, name, got, want)
			}
		}
	}
	lines := run(false)
	check("calendar days", lines, map[string]string{
		"Full": "31000", "Missed": "28000", "Joiner": "2419.35", "Away": "24000", "Gaps": "31000", "Fee": "50000"})
	labels := ""
	for _, i := range append(lines["Missed"].Items(), lines["Away"].Items()...) {
		labels += i.Label + " " + i.Amount.String() + "; "
	}
	if !strings.Contains(labels, "Absent (3 days) -3000") || !strings.Contains(labels, "Unpaid leave (7 days) -7000") {
		t.Errorf("payslip lines = %s", labels)
	}
	rep, err := svc.RunAll(ctx, RunParams{TenantID: tenant, Period: oct})
	if err != nil {
		t.Fatal(err)
	}
	var empty []RunIssue
	for _, i := range rep.Issues {
		if i.Code == IssueEmptyDays {
			empty = append(empty, i)
		}
	}
	if len(empty) != 1 || empty[0].EmployeeID != gaps.ID || !strings.Contains(empty[0].Message, "28, 29 and 30 October") {
		t.Errorf("empty days = %+v, want only Gaps with 28, 29 and 30 October", empty)
	}

	// The payslips written are those of the preview, and nothing waits for HR in the deductions.
	check("written", run(true), map[string]string{"Missed": "28000", "Joiner": "2419.35"})
	if sum, err := svc.ComputeAttendanceDeductions(ctx, tenant, oct); err != nil || sum.Created != 0 {
		t.Errorf("deductions to review = %+v %v, want none", sum, err)
	}

	// A forgotten clock-out pays the whole day, so the preview and the approver of the open payroll hear of it.
	client.AttendanceRecord.Update().Where(attendancerecord.EmployeeID(full.ID), attendancerecord.Date(day(9))).
		SetCheckIn(day(9).Add(5 * time.Hour)).ExecX(ctx)
	check("no clock-out", run(false), map[string]string{"Full": "31000"})
	cov, err := svc.RunCoverage(ctx, tenant, oct, uuid.Nil, oct.AddDate(0, 1, 5))
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for _, i := range cov.Attendance {
		said[i.EmployeeName] += i.Code
	}
	if len(said) != 2 || said["Full Test"] != IssueAttendance || said["Gaps Test"] != IssueEmptyDays {
		t.Errorf("days the approver sees = %+v", cov.Attendance)
	}

	save := func(patch string) {
		t.Helper()
		if _, err := set.SaveAttendancePay(ctx, tenant, []byte(patch)); err != nil {
			t.Fatal(err)
		}
	}
	save(`{"empty_days":"block"}`)
	if l := run(false); len(l) != 5 || l["Gaps"].EmployeeID != uuid.Nil {
		t.Errorf("blocked: %d people on the run, want everybody but Gaps", len(l))
	}
	save(`{"empty_days":"unpaid","day_rate":"working_days"}`)
	// 22 planned days: three missed days cost 3/22, the leave week 5/22.
	check("working days", run(false), map[string]string{"Full": "31000", "Missed": "26772.73", "Away": "23954.55", "Gaps": "26772.73"})
	save(`{"basis":"fixed"}`)
	// Now only what HR approved comes off.
	check("fixed pay", run(false), map[string]string{"Full": "31000", "Missed": "26772.73", "Away": "31000", "Gaps": "31000", "Joiner": "2741.94"})
	if _, err := set.SaveAttendancePay(ctx, tenant, []byte(`{"days_per_month":5}`)); err == nil {
		t.Error("five days per month must be refused")
	}
}

// Two records of one person, and a new record without a start date, are named before anybody is paid.
func TestIntegration_RunNamesDoubleAndNewRecords(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	set := payrollsettings.NewService(client, uuid.New())
	seedPlatformPayroll(t, ctx, client, set)
	svc := NewService(client, set)
	tenant := uuid.New()
	month := firstOfMonth(time.Now().AddDate(0, -1, 0)) // the records are newer than the month
	joined := month.AddDate(-1, 0, 0)
	hire := func(first, last, phone string, date *time.Time) uuid.UUID {
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(first).SetLastName(last).SaveX(ctx)
		client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetEmploymentType("casual").SetNillableDateJoined(date).SaveX(ctx)
		client.SalaryDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetMonthlySalary(decimal.NewFromInt(5000)).SetPayoutPhone(phone).SaveX(ctx)
		return e.ID
	}
	hire("Asha", "Mwangi", "0700000001", &joined)
	twice := hire("Mwangi", "Asha", "", nil)
	phone := hire("Baraka", "Otieno", "+254700000001", &joined)
	hire("Chebet", "Koech", "0700000002", &joined)

	rep, err := svc.RunAll(ctx, RunParams{TenantID: tenant, Period: month})
	if err != nil {
		t.Fatal(err)
	}
	got, named := map[string]int{}, 0
	for _, i := range rep.Issues {
		got[i.Code+" "+i.EmployeeID.String()]++
		if i.Code == IssueSamePerson || i.Code == IssueNoStartDate {
			named++
		}
	}
	for _, want := range []string{IssueSamePerson + " " + twice.String(), IssueSamePerson + " " + phone.String(), IssueNoStartDate + " " + twice.String()} {
		if got[want] != 1 {
			t.Errorf("issues = %+v, want %s once", rep.Issues, want)
		}
	}
	if named != 3 {
		t.Errorf("%d people named, want 3: %+v", named, rep.Issues)
	}
}
