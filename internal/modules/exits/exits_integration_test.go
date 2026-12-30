package exits

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipline"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/checklists"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/leave"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings/payrolltest"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

type utc struct{}

func (utc) TenantZone(context.Context, uuid.UUID) *time.Location { return time.UTC }

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func ptr[T any](v T) *T { return &v }

type fixture struct {
	client *ent.Client
	svc    *Service
	pay    *payroll.Service
	tenant uuid.UUID
}

// hire puts somebody on staff with a running contract.
func (f fixture) hire(t *testing.T, name string, salary string, joined time.Time) *ent.Employee {
	t.Helper()
	ctx := context.Background()
	e := f.client.Employee.Create().SetTenantID(f.tenant).SetFirstName(name).SetUserID(uuid.New()).SaveX(ctx)
	f.client.HRDetails.Create().SetTenantID(f.tenant).SetEmployeeID(e.ID).SetDateJoined(joined).SaveX(ctx)
	f.client.SalaryDetails.Create().SetTenantID(f.tenant).SetEmployeeID(e.ID).SetMonthlySalary(dec(salary)).SetIncomeTax("primary").SaveX(ctx)
	f.client.Contract.Create().SetTenantID(f.tenant).SetEmployeeID(e.ID).SetStartDate(joined).SetStatus("active").SaveX(ctx)
	return e
}

func (f fixture) run(t *testing.T, month time.Time) map[uuid.UUID]payroll.LineResult {
	t.Helper()
	rows, err := f.pay.Run(context.Background(), payroll.RunParams{TenantID: f.tenant, Period: month, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	out := map[uuid.UUID]payroll.LineResult{}
	for _, r := range rows {
		out[r.EmployeeID] = r
	}
	return out
}

func TestIntegration_Exits(t *testing.T) {
	client := testdb.Client(t)
	ctx := context.Background()
	system := uuid.New()
	set := payrollsettings.NewService(client, system)
	payrolltest.SeedPlatform(ctx, t, client, set)
	pay := payroll.NewService(client, set)
	leaveSvc := leave.NewService(client, nil).WithSystemTenant(system)
	svc := NewService(client, Deps{Employees: employees.NewService(client), Payroll: pay, Rates: set, Leave: leaveSvc,
		Checklists: checklists.NewService(client, system), Zones: utc{}})
	company := func() fixture { return fixture{client: client, svc: svc, pay: pay, tenant: uuid.New()} }

	t.Run("redundancy to the last payslip", func(t *testing.T) {
		f := company()
		asha := f.hire(t, "Asha", "52000", day(2023, 11, 10))
		baraka := f.hire(t, "Baraka", "30000", day(2024, 1, 1))
		annual := client.LeaveCategory.Create().SetTenantID(f.tenant).SetName("Annual").SetIsPaid(true).SetAllowCarryover(true).
			SetDefaultAnnualDays(dec("21")).SaveX(ctx)
		client.LeaveBalance.Create().SetTenantID(f.tenant).SetEmployeeID(asha.ID).SetCategoryID(annual.ID).SetYear(2026).
			SetDaysEntitled(dec("21")).SetDaysTaken(dec("7.5")).SetDaysRemaining(dec("13.5")).SaveX(ctx)

		x, err := svc.Open(ctx, f.tenant, Input{EmployeeID: asha.ID, Kind: finalpay.KindRedundancy, LastWorkingDay: day(2026, 11, 15)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := len(checklists.DefaultExit().For(finalpay.KindRedundancy)); x.ClearanceTotal != want || x.ClearanceDone != 0 {
			t.Errorf("clearance %d of %d, want 0 of %d", x.ClearanceDone, x.ClearanceTotal, want)
		}
		if _, err := svc.Open(ctx, f.tenant, Input{EmployeeID: asha.ID, Kind: finalpay.KindMutual, LastWorkingDay: day(2026, 11, 20)}, nil); err == nil {
			t.Error("a second exit was opened")
		}
		if _, err := svc.Get(ctx, uuid.New(), x.ID); !ent.IsNotFound(err) {
			t.Errorf("another company reads the exit: %v", err)
		}

		// Nothing is confirmed yet: the month pays the days worked and no more.
		if r := f.run(t, day(2026, 11, 1))[asha.ID]; !r.Result.GrossPay.Equal(dec("26000")) {
			t.Errorf("gross before the final pay = %s, want 26,000 for 15 of 30 days", r.Result.GrossPay)
		}

		p, err := svc.Propose(ctx, f.tenant, x.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, l := range p.Lines {
			got[l.Code] = l.Amount.StringFixed(2)
		}
		for code, want := range map[string]string{
			finalpay.CodeLeave:     "20000.00", // 17.5 days for ten full months, 7.5 taken, 2,000 a day
			finalpay.CodeNotice:    "52000.00",
			finalpay.CodeSeverance: "90000.00", // 15 days for each of three years
		} {
			if got[code] != want {
				t.Errorf("%s = %q, want %s (%+v)", code, got[code], want, p.Lines)
			}
		}
		if len(p.Lines) != 3 || p.CompletedYears != 3 || p.Month != "2026-11" || len(p.Warnings) != 0 {
			t.Errorf("proposal: %+v", p)
		}

		in := PayInput{Lines: p.Lines}
		pre, err := svc.PreviewPay(ctx, f.tenant, x.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		// Severance: 30,000 a year on top of 624,000 in 2024 and 2025 costs 30%; 2023 stays under the
		// relief. Notice pay: a month of 52,000.
		if !pre.LumpSumTax.Equal(dec("25983.35")) {
			t.Errorf("tax on severance and notice = %s (%s), want 25,983.35", pre.LumpSumTax, pre.LumpSumTaxNote)
		}
		if n := client.Payslip.Query().Where(payslip.EmployeeID(asha.ID), payslip.DeleteStatus(false)).CountX(ctx); n != 1 {
			t.Errorf("the preview wrote a payslip: %d", n)
		}
		by := uuid.New()
		if x, err = svc.Confirm(ctx, f.tenant, x.ID, in, &by); err != nil || x.FinalPayState != PayConfirmed {
			t.Fatalf("confirm: %+v %v", x, err)
		}
		if _, err := svc.Confirm(ctx, f.tenant, x.ID, in, &by); err == nil {
			t.Error("confirmed twice")
		}

		rows := f.run(t, day(2026, 11, 1))
		slip := rows[asha.ID]
		if !slip.Result.GrossPay.Equal(dec("188000")) || !slip.Result.LumpSumTax.Equal(dec("25983.35")) {
			t.Errorf("last payslip: gross %s, lump sum tax %s, want 188,000 and 25,983.35", slip.Result.GrossPay, slip.Result.LumpSumTax)
		}
		// The levies count the salary, not what is paid because the employment ended.
		if !slip.Result.HousingLevy.Equal(dec("390")) {
			t.Errorf("housing levy = %s, want 1.5%% of 26,000", slip.Result.HousingLevy)
		}
		if g := rows[baraka.ID].Result.GrossPay; !g.Equal(dec("30000")) {
			t.Errorf("a colleague's pay changed: %s", g)
		}
		label := client.PayslipLine.Query().Where(payslipline.PayslipID(*slip.PayslipID), payslipline.Code("basic")).OnlyX(ctx).Label
		if label != "Basic Pay (15 of 30 days)" {
			t.Errorf("basic pay line: %q", label)
		}
		if x, err = svc.Get(ctx, f.tenant, x.ID); err != nil || x.FinalPayState != PayOnPayslip || *x.FinalPayslipID != *slip.PayslipID {
			t.Fatalf("after the run: %+v %v", x, err)
		}
		// The next month has nothing for them, and running November again pays the same once.
		if _, on := f.run(t, day(2026, 12, 1))[asha.ID]; on {
			t.Error("still on the payroll a month after leaving")
		}
		if again := f.run(t, day(2026, 11, 1))[asha.ID]; !again.Result.GrossPay.Equal(dec("188000")) {
			t.Errorf("running the month again: gross %s", again.Result.GrossPay)
		}

		if x, err = svc.Close(ctx, f.tenant, x.ID); err != nil || x.Status != "closed" {
			t.Fatalf("close: %+v %v", x, err)
		}
		if e := client.Employee.GetX(ctx, asha.ID); !e.Terminated || e.TerminatedAt == nil || !e.TerminatedAt.Equal(day(2026, 11, 15)) {
			t.Errorf("after closing: %+v", e)
		}
		if again := f.run(t, day(2026, 11, 1))[asha.ID]; !again.Result.GrossPay.Equal(dec("188000")) {
			t.Errorf("a closed exit drops the last payslip: gross %s", again.Result.GrossPay)
		}
		// Posted for payment: nothing about the final pay may move any more, and a reinstatement
		// leaves the paid exit as it is.
		x, _ = svc.Get(ctx, f.tenant, x.ID)
		client.Payslip.UpdateOneID(*x.FinalPayslipID).SetPublished(true).ExecX(ctx)
		if _, err := svc.Reopen(ctx, f.tenant, x.ID); err == nil {
			t.Error("a paid final pay was reopened")
		}
		if err := svc.Reinstate(ctx, f.tenant, asha.ID); err != nil {
			t.Fatal(err)
		}
		if row := client.EmployeeExit.GetX(ctx, x.ID); row.Status != employeeexit.StatusClosed {
			t.Errorf("the paid exit became %s", row.Status)
		}
		if g := f.run(t, day(2026, 12, 1))[asha.ID].Result.GrossPay; !g.Equal(dec("52000")) {
			t.Errorf("back on staff: gross %s, want the whole salary", g)
		}
	})

	t.Run("final pay confirmed late goes on the next month", func(t *testing.T) {
		f := company()
		e := f.hire(t, "Chege", "26000", day(2025, 1, 1))
		x, err := svc.Open(ctx, f.tenant, Input{EmployeeID: e.ID, Kind: finalpay.KindMutual, LastWorkingDay: day(2026, 10, 31)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		slip := f.run(t, day(2026, 10, 1))[e.ID]
		client.Payslip.UpdateOneID(*slip.PayslipID).SetPublished(true).ExecX(ctx)
		lines := []finalpay.Line{{Label: "Goodbye bonus", Amount: dec("5000"), Tax: finalpay.TaxMonth},
			{Label: "Lost keys", Amount: dec("700"), Deduct: true}}
		if _, err := svc.Confirm(ctx, f.tenant, x.ID, PayInput{Lines: lines}, nil); err != nil {
			t.Fatal(err)
		}
		if p, err := svc.Propose(ctx, f.tenant, x.ID); err != nil || p.Month != "2026-11" {
			t.Errorf("month = %+v %v, want November", p, err)
		}
		nov, on := f.run(t, day(2026, 11, 1))[e.ID]
		if !on || !nov.Result.GrossPay.Equal(dec("5000")) {
			t.Errorf("November: %+v, want the final pay alone", nov.Result)
		}
		if _, on := f.run(t, day(2026, 12, 1))[e.ID]; on {
			t.Error("paid again in December")
		}
	})

	t.Run("reinstated", func(t *testing.T) {
		f := company()
		e := f.hire(t, "Dalila", "40000", day(2025, 1, 1))
		if _, err := svc.Open(ctx, f.tenant, Input{EmployeeID: e.ID, Kind: finalpay.KindTermination, LastWorkingDay: day(2026, 11, 20)}, nil); err != nil {
			t.Fatal(err)
		}
		if n, err := svc.CloseDue(ctx); err != nil || n < 1 {
			t.Fatalf("close job: %d %v", n, err)
		}
		state := func() (gone bool, contracted, exit string) {
			t.Helper()
			return client.Employee.GetX(ctx, e.ID).Terminated,
				client.Contract.Query().Where(contract.EmployeeID(e.ID)).OnlyX(ctx).Status,
				string(client.EmployeeExit.Query().Where(employeeexit.EmployeeID(e.ID)).OnlyX(ctx).Status)
		}
		if gone, contracted, exit := state(); !gone || contracted != "terminated" || exit != "closed" {
			t.Errorf("after the job: left %v, contract %s, exit %s", gone, contracted, exit)
		}
		if err := svc.Reinstate(ctx, f.tenant, e.ID); err != nil {
			t.Fatal(err)
		}
		if gone, contracted, exit := state(); gone || contracted != "active" || exit != "cancelled" {
			t.Errorf("after reinstating: left %v, contract %s, exit %s", gone, contracted, exit)
		}
	})

	t.Run("resignation in self-service", func(t *testing.T) {
		f := company()
		e := f.hire(t, "Esther", "40000", day(2025, 1, 1))
		last := time.Now().UTC().AddDate(0, 1, 0)
		x, err := svc.Resign(ctx, f.tenant, Input{EmployeeID: e.ID, LastWorkingDay: last, Reason: "New job"}, e.UserID)
		if err != nil || x.Status != "requested" {
			t.Fatalf("resign: %+v %v", x, err)
		}
		if _, err := svc.Resign(ctx, f.tenant, Input{EmployeeID: e.ID, LastWorkingDay: last}, e.UserID); err == nil {
			t.Error("resigned twice")
		}
		if _, err := svc.Propose(ctx, f.tenant, x.ID); err == nil {
			t.Error("final pay before the resignation is accepted")
		}
		if err := svc.Withdraw(ctx, f.tenant, e.ID); err != nil {
			t.Fatal(err)
		}
		if x, err = svc.Resign(ctx, f.tenant, Input{EmployeeID: e.ID, LastWorkingDay: last}, e.UserID); err != nil {
			t.Fatal(err)
		}
		later := last.AddDate(0, 0, 10)
		if x, err = svc.Accept(ctx, f.tenant, x.ID, &later); err != nil || x.Status != "open" || x.LastWorkingDay != later.Format(isoDay) || x.ClearanceTotal == 0 {
			t.Fatalf("accept: %+v %v", x, err)
		}
		if err := svc.Withdraw(ctx, f.tenant, e.ID); err == nil {
			t.Error("an accepted resignation was withdrawn")
		}
		if _, err := svc.Close(ctx, f.tenant, x.ID); err == nil {
			t.Error("closed before the last working day")
		}

		// What HR writes stays with HR.
		hr := f.hire(t, "Halima", "40000", day(2025, 1, 1))
		if x, err = svc.SaveInterview(ctx, f.tenant, x.ID, schema.ExitInterview{HeldBy: &hr.ID, Note: "Unhappy with the manager"}); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(x.Interviewer, "Halima") {
			t.Errorf("interviewer = %q", x.Interviewer)
		}
		own, err := svc.Own(ctx, f.tenant, e.ID)
		if err != nil || own == nil || own.Interview != nil || own.Interviewer != "" || own.FinalPay != nil {
			t.Errorf("own view: %+v %v", own, err)
		}
	})

	t.Run("clearance", func(t *testing.T) {
		f := company()
		e, helper := f.hire(t, "Faraji", "40000", day(2025, 1, 1)), f.hire(t, "Gathoni", "40000", day(2025, 1, 1))
		x, err := svc.Open(ctx, f.tenant, Input{EmployeeID: e.ID, Kind: finalpay.KindResignation, LastWorkingDay: day(2026, 11, 30)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		point := x.Clearance[0]
		if _, err := svc.UpdatePoint(ctx, f.tenant, point.ID, PointChange{ResponsibleID: &helper.ID}, nil); err != nil {
			t.Fatal(err)
		}
		if mine, err := svc.MyPoints(ctx, f.tenant, helper.ID); err != nil || len(mine) != 1 || mine[0].ID != point.ID || mine[0].EmployeeID != e.ID {
			t.Errorf("the helper's points: %+v %v", mine, err)
		}
		if ok, err := svc.Clears(ctx, f.tenant, helper.ID, e.ID); err != nil || !ok {
			t.Errorf("the helper clears the leaver: %v %v", ok, err)
		}
		if ok, _ := svc.Clears(ctx, f.tenant, e.ID, helper.ID); ok {
			t.Error("somebody without a point clears nobody")
		}
		if err := svc.AnswerPoint(ctx, f.tenant, point.ID, e.ID, "cleared", "", nil); err == nil {
			t.Error("somebody else answered the point")
		}
		if err := svc.AnswerPoint(ctx, f.tenant, point.ID, helper.ID, "cleared", "All here", nil); err != nil {
			t.Fatal(err)
		}
		if ok, _ := svc.Clears(ctx, f.tenant, helper.ID, e.ID); ok {
			t.Error("a cleared point still opens the leaver's assets")
		}
		hr := uuid.New()
		if x, err = svc.Charge(ctx, f.tenant, x.Clearance[1].ID, dec("1500"), "Lost", &hr); err != nil {
			t.Fatal(err)
		}
		if x.ClearanceDone != 2 {
			t.Errorf("done = %d, want 2", x.ClearanceDone)
		}
		if _, err := svc.Charge(ctx, f.tenant, x.Clearance[1].ID, dec("1500"), "", nil); err == nil {
			t.Error("charged twice for one point")
		}
		if _, err := svc.RemovePoint(ctx, f.tenant, x.Clearance[1].ID); err == nil {
			t.Error("a charged point was removed")
		}
		// The charge is approved by whoever raised it, so it comes off the pay of the month like every
		// approved loss, and the confirmed final pay does not take it a second time.
		charged := func() int {
			slip := f.run(t, day(2026, 11, 1))[e.ID]
			return client.PayslipLine.Query().Where(payslipline.PayslipID(*slip.PayslipID), payslipline.CashAmount(dec("1500"))).CountX(ctx)
		}
		if n := charged(); n != 1 {
			t.Errorf("charged %d times before the final pay is confirmed, want once", n)
		}
		if _, err := svc.Confirm(ctx, f.tenant, x.ID, PayInput{}, nil); err != nil {
			t.Fatal(err)
		}
		if n := charged(); n != 1 {
			t.Errorf("the last payslip recovers the charge %d times, want once", n)
		}
		if _, err := svc.Reopen(ctx, f.tenant, x.ID); err != nil {
			t.Fatal(err)
		}
		// The kind changes: points of the old kind nobody worked on go, those of the new kind come.
		x, err = svc.Update(ctx, f.tenant, x.ID, Input{Kind: finalpay.KindTermination, LastWorkingDay: day(2026, 11, 30)})
		if want := len(checklists.DefaultExit().For(finalpay.KindTermination)); err != nil || x.ClearanceTotal != want {
			t.Errorf("after the change: %+v %v, want %d points", x, err, want)
		}
	})

	t.Run("nobody approves a charge on their own exit", func(t *testing.T) {
		f := company()
		e := f.hire(t, "Hawa", "40000", day(2025, 1, 1))
		x, err := svc.Open(ctx, f.tenant, Input{EmployeeID: e.ID, Kind: finalpay.KindResignation, LastWorkingDay: day(2026, 11, 30)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		hr := uuid.New()
		for i, by := range []*uuid.UUID{&hr, e.UserID} {
			if x, err = svc.Charge(ctx, f.tenant, x.Clearance[i].ID, dec("900"), "", by); err != nil {
				t.Fatal(err)
			}
			charge := client.LossAndDamage.GetX(ctx, *x.Clearance[i].ChargeID)
			if want := by == &hr; charge.Approved != want {
				t.Errorf("charge %d approved = %v, want %v", i, charge.Approved, want)
			}
		}
	})
}
