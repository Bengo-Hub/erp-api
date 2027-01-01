package payroll

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/salarydetails"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

func TestRunReference(t *testing.T) {
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for want, n := range map[string][2]int{
		"Payroll Dec 2026, 3 payslips":                        {3, 0},
		"Payroll Dec 2026, 1 payslip, 1 person without one":   {1, 1},
		"Payroll Dec 2026, 7 payslips, 10 people without one": {7, 10},
	} {
		if got := runReference(month, "", n[0], n[1]); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// The comparison names who a part of a payroll leaves out, and whose pay changed since.
func TestIntegration_RunCoverage(t *testing.T) {
	f := newRunFixture(t)
	soon := f.month.AddDate(0, 1, 10)
	look := func(now time.Time) *RunCoverage {
		t.Helper()
		c, err := f.svc.RunCoverage(f.ctx, f.tenant, f.month, uuid.Nil, now)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := look(soon); c.Payslips != 0 || len(c.Missing) != 0 {
		t.Errorf("before the first run: %+v", c)
	}

	f.run(RunParams{EmploymentType: "casual"})
	c := look(soon)
	if c.Expected != 3 || c.Payslips != 2 || len(c.Missing) != 1 || c.Missing[0].EmployeeID != f.people["Asha"].ID || !c.Missing[0].NetPay.IsPositive() {
		t.Fatalf("only the casual workers: %+v", c)
	}
	ra, err := f.svc.SubmitRunForApproval(f.ctx, f.tenant, f.month, uuid.Nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ref := f.c.ApprovalRequest.GetX(f.ctx, *ra.RequestID).ObjectReference; ref != "Payroll Oct 2026, 2 payslips, 1 person without one" {
		t.Errorf("the approver reads %q", ref)
	}

	f.run(RunParams{})
	if c := look(soon); c.Expected != 3 || c.Payslips != 3 || len(c.Missing)+len(c.Changed)+len(c.Extra)+len(c.LeftOut) != 0 {
		t.Errorf("everybody is on it: %+v", c)
	}

	// One pay goes up, one person leaves the staff list and one has no salary yet.
	f.c.SalaryDetails.Update().Where(salarydetails.EmployeeID(f.people["Baraka"].ID)).SetMonthlySalary(decimal.NewFromInt(40000)).ExecX(f.ctx)
	f.c.Employee.UpdateOneID(f.people["Chebet"].ID).SetDeleted(true).ExecX(f.ctx)
	fresh := f.c.Employee.Create().SetTenantID(f.tenant).SetFirstName("Dalila").SetLastName("Test").SaveX(f.ctx)
	f.c.HRDetails.Create().SetTenantID(f.tenant).SetEmployeeID(fresh.ID).SetEmploymentType("permanent").SetDateJoined(f.month).SaveX(f.ctx)
	c = look(soon)
	if len(c.Changed) != 1 || c.Changed[0].EmployeeName != "Baraka Test" || !c.Changed[0].NetPay.GreaterThan(*c.Changed[0].PayslipNet) {
		t.Errorf("changed = %+v", c.Changed)
	}
	if len(c.Extra) != 1 || c.Extra[0].EmployeeID != f.people["Chebet"].ID || c.Extra[0].PayslipNet == nil {
		t.Errorf("extra = %+v", c.Extra)
	}
	if len(c.LeftOut) != 1 || c.LeftOut[0].EmployeeID != fresh.ID || c.LeftOut[0].Message == "" {
		t.Errorf("left out = %+v", c.LeftOut)
	}

	// In the books: the amounts are final, but somebody who is missing still shows for a month.
	f.c.Payslip.Delete().Where(payslip.EmployeeID(f.people["Asha"].ID)).ExecX(f.ctx)
	f.c.Payslip.Update().Where(payslip.TenantID(f.tenant)).SetApprovalStatus("approved").SetBatchRef("batch").ExecX(f.ctx)
	if c := look(soon); len(c.Missing) != 1 || len(c.Changed)+len(c.Extra) != 0 {
		t.Errorf("after posting: %+v", c)
	}
	if c := look(soon.AddDate(0, 2, 0)); len(c.Missing) != 0 || c.Expected != c.Payslips {
		t.Errorf("an old month: %+v", c)
	}
}

// Sending a salary to another account is a known way to steal it, so an account that changed since the
// last payroll is named before the next one.
func TestIntegration_RunNamesChangedAccounts(t *testing.T) {
	f := newRunFixture(t)
	asha := f.people["Asha"].ID
	f.c.SalaryDetails.Update().Where(salarydetails.EmployeeID(asha)).SetPreferredPayoutMethod("bank_transfer").ExecX(f.ctx)
	account := f.c.EmployeeBankAccount.Create().SetTenantID(f.tenant).SetEmployeeID(asha).SetBankName("Example Bank").
		SetAccountName("Asha Test").SetAccountNumber("111").SetIsPrimary(true).SaveX(f.ctx)
	f.run(RunParams{})
	named := func() (out []string) {
		t.Helper()
		rep, err := f.svc.RunAll(f.ctx, RunParams{TenantID: f.tenant, Period: f.month.AddDate(0, 1, 0)})
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range rep.Issues {
			if i.Code == IssueNewAccount {
				out = append(out, i.EmployeeName)
			}
		}
		return out
	}
	change := func(number string) {
		f.c.EmployeeBankAccount.UpdateOneID(account.ID).SetAccountNumber(number).ExecX(f.ctx)
	}
	f.c.Payslip.Update().Where(payslip.TenantID(f.tenant)).SetApprovalStatus("approved").ExecX(f.ctx)
	if got := named(); len(got) != 0 {
		t.Errorf("the account of the last payroll is named: %v", got)
	}
	change("222")
	if got := named(); len(got) != 1 || got[0] != "Asha Test" {
		t.Errorf("changed accounts = %v, want Asha", got)
	}
	// Without an earlier payroll every account is new, which says nothing.
	f.c.Payslip.Update().Where(payslip.TenantID(f.tenant)).SetApprovalStatus("draft").ExecX(f.ctx)
	if got := named(); len(got) != 0 {
		t.Errorf("before the first payroll: %v", got)
	}
}

// The list of months counts like the status of each run.
func TestIntegration_PayrollMonths(t *testing.T) {
	f := newRunFixture(t)
	f.run(RunParams{})
	first := f.month
	f.month = first.AddDate(0, 1, 0)
	f.run(RunParams{})
	slip := func(name string, month time.Time) uuid.UUID {
		return f.c.Payslip.Query().Where(payslip.EmployeeID(f.people[name].ID), payslip.PaymentPeriod(month)).OnlyIDX(f.ctx)
	}
	f.c.Payslip.UpdateOneID(slip("Asha", first)).SetPublished(true).SetApprovalStatus("approved").SetBatchRef("a").ExecX(f.ctx)
	f.c.Payslip.UpdateOneID(slip("Baraka", first)).SetApprovalStatus("approved").SetBatchRef("a").ExecX(f.ctx)
	f.c.Payslip.UpdateOneID(slip("Chebet", first)).SetApprovalStatus("approved").ExecX(f.ctx)
	f.c.Payslip.UpdateOneID(slip("Asha", f.month)).SetApprovalStatus("pending").ExecX(f.ctx)
	f.c.Payslip.UpdateOneID(slip("Baraka", f.month)).SetApprovalStatus("rejected").ExecX(f.ctx)

	months, err := f.svc.PayrollMonths(f.ctx, f.tenant, PayslipFilter{})
	if err != nil || len(months) != 2 || !months[0].Period.Equal(f.month) || !months[1].Period.Equal(first) {
		t.Fatalf("months = %+v, %v", months, err)
	}
	// In the first month Asha came late and lost 200 of the gross.
	gross := map[bool]int64{true: 89800, false: 90000}
	for _, m := range months {
		st, err := f.svc.GetRunStatus(f.ctx, f.tenant, m.Period, uuid.Nil)
		if err != nil || st.RunCounts != m.RunCounts || st.Payslips != m.Payslips || m.Payslips != 3 {
			t.Errorf("%s: %+v, the run says %+v, %v", m.Period.Format(yearMonth), m, st.RunCounts, err)
		}
		if !m.GrossPay.Equal(decimal.NewFromInt(gross[m.Period.Equal(first)])) || !m.NetPay.IsPositive() || !m.NetPay.LessThan(m.GrossPay) {
			t.Errorf("%s: sums %+v", m.Period.Format(yearMonth), m)
		}
	}
	if months[1].RunCounts != (RunCounts{Paid: 1, Posted: 1, Approved: 1}) || months[0].RunCounts != (RunCounts{Pending: 1, Rejected: 1, Draft: 1}) {
		t.Errorf("counts = %+v and %+v", months[1].RunCounts, months[0].RunCounts)
	}
	one, err := f.svc.PayrollMonths(f.ctx, f.tenant, PayslipFilter{People: people.Filter{Search: "asha"}, Period: &first})
	if err != nil || len(one) != 1 || one[0].Payslips != 1 || one[0].Paid != 1 {
		t.Errorf("one person, one month: %+v, %v", one, err)
	}
}
