package payroll

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

// Whatever is recorded for a person comes off the month's pay, for staff, casual workers and
// consultants alike: an advance and a loss without a repayment plan in full, a staff purchase without
// installments, a loan effective during the month and the welfare contribution of the company. What
// does not come off is named with the reason.
func TestIntegration_EveryRecordedItemOnThePay(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	d := decimal.RequireFromString
	set := payrollsettings.NewService(client, uuid.New())
	seedPlatformPayroll(t, ctx, client, set)
	svc := NewService(client, set)
	tenant := uuid.New()
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mid, next := dec.AddDate(0, 0, 14), dec.AddDate(0, 1, 4)

	hire := func(name, kind, salary string) *ent.Employee {
		t.Helper()
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SaveX(ctx)
		client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetEmploymentType(kind).SaveX(ctx)
		client.SalaryDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetMonthlySalary(d(salary)).SaveX(ctx)
		return e
	}
	welfareLoan := client.LoanType.Create().SetTenantID(tenant).SetTitle("Welfare loan").SetIsActive(true).SaveX(ctx)
	if welfareLoan.FringeBenefit {
		t.Error("fringe benefit tax must be off until somebody switches it on")
	}
	comps, err := set.ResolveComponents(ctx, tenant, "")
	if err != nil {
		t.Fatal(err)
	}
	byCode := map[string]payrollsettings.ResolvedComponent{}
	for _, c := range comps {
		byCode[c.Code] = c
	}
	welfare := byCode["sacco"]
	welfare.Active, welfare.Title, welfare.Amount, welfare.AppliesTo = true, "Welfare Contribution", d("500"), payrollsettings.AppliesToEveryone
	if _, err := set.SaveComponent(ctx, tenant, welfare); err != nil {
		t.Fatal(err)
	}

	kinds := map[string]string{"Victor": "permanent", "Felix": "casual", "Connie": "consultant"}
	for name, kind := range kinds {
		e := hire(name, kind, "30000")
		client.Advance.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetIsActive(true).SetApproved(true).
			SetAmountIssued(d("5000")).SetIssueDate(mid).SaveX(ctx)
		client.LossAndDamage.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetIsActive(true).SetApproved(true).
			SetDamageAmount(d("2100")).SetIssueDate(mid).SetDescription("Broken glasses").SaveX(ctx)
		client.StaffPurchaseDeduction.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetIsActive(true).
			SetOrigin(staffpurchasededuction.OriginManual).SetSourceKey("hr:" + name).SetDescription("Pizza").
			SetPrincipal(d("1500")).SetPurchasedOn(mid).SaveX(ctx)
		client.EmployeeLoan.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetIsActive(true).SetLoanTypeID(welfareLoan.ID).
			SetPrincipalAmount(d("3000")).SetMonthlyInstallment(d("1000")).SetStartDate(mid).SaveX(ctx)
	}

	stuck := hire("Stuck", "casual", "30000")
	client.Advance.Create().SetTenantID(tenant).SetEmployeeID(stuck.ID).SetIsActive(true).SetAmountIssued(d("4000")).SaveX(ctx)
	client.LossAndDamage.Create().SetTenantID(tenant).SetEmployeeID(stuck.ID).SetIsActive(true).
		SetDamageAmount(d("700")).SetIssueDate(next).SaveX(ctx) // next month's business
	client.EmployeeLoan.Create().SetTenantID(tenant).SetEmployeeID(stuck.ID).SetIsActive(true).SetPrincipalAmount(d("900")).
		SetMonthlyInstallment(d("300")).SetStartDate(dec.AddDate(0, -3, 0)).SetEndDate(dec.AddDate(0, 0, -1)).SaveX(ctx)
	client.EmployeeLoan.Create().SetTenantID(tenant).SetEmployeeID(stuck.ID).SetIsActive(true).SetPrincipalAmount(d("800")).
		SetStartDate(dec).SaveX(ctx)
	house := byCode["house_allowance"].Component.ID
	if _, err := set.SetComponentActive(ctx, tenant, house, true); err != nil {
		t.Fatal(err)
	}
	amount := d("2000")
	if _, err := set.SaveAssignment(ctx, tenant, stuck.ID, nil, payrollsettings.AssignmentInput{ComponentID: house, Amount: &amount}); err != nil {
		t.Fatal(err)
	}
	if _, err := set.SetComponentActive(ctx, tenant, house, false); err != nil {
		t.Fatal(err)
	}

	deep := hire("Deep", "casual", "8000")
	client.EmployeeLoan.Create().SetTenantID(tenant).SetEmployeeID(deep.ID).SetIsActive(true).SetLoanTypeID(welfareLoan.ID).
		SetPrincipalAmount(d("7000")).SetMonthlyInstallment(d("7000")).SetStartDate(dec).SaveX(ctx)

	rep, err := svc.RunAll(ctx, RunParams{TenantID: tenant, Period: dec, RecoverAdvances: true})
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]LineResult{}
	for _, l := range rep.Lines {
		lines[l.EmployeeName] = l
	}
	for name, kind := range kinds {
		l := lines[name]
		for _, c := range []struct {
			what string
			got  decimal.Decimal
			want string
		}{{"advance", l.Advances, "5000"}, {"loss", l.LossDamages, "2100"}, {"staff purchase", l.StaffPurchases, "1500"},
			{"loan", l.Loans, "1000"}, {"welfare", l.OtherDeductions, "500"}} {
			if !c.got.Equal(d(c.want)) {
				t.Errorf("%s (%s) %s = %s, want %s", name, kind, c.what, c.got, c.want)
			}
		}
		// The items are the payslip: what is earned less what is deducted is the net pay.
		net, columns := decimal.Zero, map[string]decimal.Decimal{}
		for _, i := range l.Items() {
			columns[i.Column] = i.Amount
			switch i.Section {
			case secEarningCash, secReimbursement:
				net = net.Add(i.Amount)
			case secBeforeTax, secTax, secAfterPaye:
				net = net.Sub(i.Amount)
			}
		}
		if !net.Equal(l.Result.NetPay) {
			t.Errorf("%s: the items add up to %s, the net pay is %s", name, net, l.Result.NetPay)
		}
		for column, want := range map[string]string{"Basic Pay": "30000", "Salary Advance": "5000", "Losses & Damages": "2100",
			"Staff Purchases": "1500", "Welfare loan": "1000", "Welfare Contribution": "500"} {
			if !columns[column].Equal(d(want)) {
				t.Errorf("%s: column %s = %s, want %s", name, column, columns[column], want)
			}
		}
		if _, ok := columns["Fringe Benefit Tax"]; ok {
			t.Errorf("%s: fringe benefit tax on a loan nobody marked for it", name)
		}
	}

	if l := lines["Stuck"]; !l.Advances.IsZero() || !l.LossDamages.IsZero() || !l.Loans.IsZero() {
		t.Errorf("Stuck = %+v, want nothing recovered", l)
	}
	codes := map[string]map[string]int{}
	for _, i := range rep.Issues {
		if codes[i.EmployeeName] == nil {
			codes[i.EmployeeName] = map[string]int{}
		}
		codes[i.EmployeeName][i.Code]++
	}
	for code, want := range map[string]int{IssueWaiting: 1, IssueLoanStuck: 2, IssueItemOff: 1, IssueLimited: 0} {
		if got := codes["Stuck"][code]; got != want {
			t.Errorf("Stuck: %d %s, want %d (%+v)", got, code, want, rep.Issues)
		}
	}
	if codes["Deep"][IssueLimited] != 1 || lines["Deep"].Loans.GreaterThanOrEqual(d("7000")) {
		t.Errorf("Deep = %s off for the loan, issues %v; want it cut to the legal limit and named", lines["Deep"].Loans, codes["Deep"])
	}
}
