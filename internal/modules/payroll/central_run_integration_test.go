package payroll

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/outboxevent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/approvals"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// One run pays staff, casual workers and consultants by their own rules. Somebody without a salary is
// named and left out instead of stopping the run, a director paid by dividends is not on it at all,
// and a welfare contribution for everyone reaches all but the person left out of it.
func TestIntegration_CentralRun(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	d := decimal.RequireFromString
	set := payrollsettings.NewService(client, uuid.New())
	seedPlatformPayroll(t, ctx, client, set)
	svc := NewService(client, set)
	tenant := uuid.New()
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	hire := func(name, kind, salary string, meta map[string]any, director bool) *ent.Employee {
		t.Helper()
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetIsDirector(director).SetMetadata(meta).SaveX(ctx)
		if kind != "" {
			client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetEmploymentType(kind).SaveX(ctx)
		}
		if salary != "" {
			client.SalaryDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetMonthlySalary(d(salary)).SaveX(ctx)
		}
		return e
	}
	hire("Walter", "permanent", "30000", nil, false)
	out := hire("Lucas", "permanent", "30000", nil, false)
	hire("Ian", "casual", "15000", nil, false)
	hire("Connie", "consultant", "50000", nil, false)
	hire("Nosalary", "permanent", "", nil, false)
	hire("Dividends", "", "", nil, true)
	hire("Ceo", "", "40000", nil, true)
	hire("Switchedoff", "", "40000", map[string]any{"paid_through_payroll": "no"}, true)

	comps, err := set.ResolveComponents(ctx, tenant, "")
	if err != nil {
		t.Fatal(err)
	}
	var welfare payrollsettings.ResolvedComponent
	for _, c := range comps {
		if c.Code == "sacco" {
			welfare = c
		}
	}
	welfare.Active, welfare.Title, welfare.Amount, welfare.AppliesTo = true, "Welfare Contribution", d("500"), payrollsettings.AppliesToEveryone
	if _, err := set.SaveComponent(ctx, tenant, welfare); err != nil {
		t.Fatal(err)
	}
	no := false
	if _, err := set.SaveAssignment(ctx, tenant, out.ID, nil, payrollsettings.AssignmentInput{ComponentID: welfare.Component.ID, IsActive: &no}); err != nil {
		t.Fatalf("leave a person out: %v", err)
	}

	rep, err := svc.RunAll(ctx, RunParams{TenantID: tenant, Period: dec, RecoverAdvances: true})
	if err != nil {
		t.Fatalf("one person without a salary must not stop the run: %v", err)
	}
	lines := map[string]LineResult{}
	for _, l := range rep.Lines {
		lines[l.EmployeeName] = l
	}
	if len(lines) != 5 {
		t.Fatalf("on the run = %v, want Walter, Lucas, Ian, Connie and Ceo", lines)
	}
	if left := rep.LeftOut(); len(left) != 1 || left[0].EmployeeName != "Nosalary" || left[0].Code != IssueNoSalary {
		t.Errorf("left out = %+v, want only the employee without a salary", left)
	}
	for name, want := range map[string]string{"Walter": "500", "Lucas": "0", "Ian": "500", "Connie": "500", "Ceo": "500"} {
		if got := lines[name].OtherDeductions; !got.Equal(d(want)) {
			t.Errorf("%s welfare = %s, want %s", name, got, want)
		}
	}
	if w := lines["Walter"]; w.PayType != PayTypeStaff || !w.Result.NSSFEmployeeTier1.IsPositive() || !w.Result.SHIFOrNHIF.IsPositive() {
		t.Errorf("staff = %+v, want the statutory deductions", w.Result)
	}
	if i := lines["Ian"]; i.PayType != PayTypeCasual || !i.Result.NetPay.Equal(d("14500")) || !i.Result.PAYE.IsZero() || !i.Result.NSSFEmployer.IsZero() {
		t.Errorf("casual = %+v, want the full pay less the welfare contribution", i.Result)
	}
	if c := lines["Connie"]; c.PayType != PayTypeConsultant || !c.WithholdingTax.Equal(d("2500")) || !c.Result.NetPay.Equal(d("47000")) || !c.Result.PAYE.IsZero() {
		t.Errorf("consultant = %+v tax %s, want 5%% withheld and no PAYE", c.Result, c.WithholdingTax)
	}
}

// A run started again while the first one waits for approval changes the same payslips, takes the old
// request back and can be sent for approval again. Somebody no longer paid loses the payslip.
func TestIntegration_RerunAsksAgain(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	set := payrollsettings.NewService(client, uuid.New())
	seedPlatformPayroll(t, ctx, client, set)
	svc := NewService(client, set)
	engine := approvals.NewService(client, nil)
	svc.SetApprovals(engine)
	tenant, first, second := uuid.New(), uuid.New(), uuid.New()
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	hire := func(name, kind string) *ent.Employee {
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SaveX(ctx)
		client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetEmploymentType(kind).SaveX(ctx)
		client.SalaryDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetMonthlySalary(decimal.NewFromInt(30000)).SaveX(ctx)
		return e
	}
	staff, leaving, casual := hire("Staff", "permanent"), hire("Leaving", "permanent"), hire("Casual", "casual")
	run := func(p RunParams) {
		t.Helper()
		p.TenantID, p.Period, p.Persist = tenant, dec, true
		if _, err := svc.RunAll(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	slip := func(e *ent.Employee) *ent.Payslip {
		s, err := client.Payslip.Query().Where(payslip.EmployeeID(e.ID), payslip.DeleteStatus(false)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			t.Fatal(err)
		}
		return s
	}
	submit := func() uuid.UUID {
		t.Helper()
		ra, err := svc.SubmitRunForApproval(ctx, tenant, dec, uuid.Nil, &first)
		if err != nil || ra.Status != "pending" || ra.RequestID == nil {
			t.Fatalf("submit = %+v, %v", ra, err)
		}
		return *ra.RequestID
	}

	run(RunParams{EmploymentType: "permanent", CreatedBy: first})
	before, asked := slip(staff), submit()
	if again := submit(); again != asked {
		t.Error("submitting an unchanged run twice asks the approver twice")
	}

	client.Employee.UpdateOne(leaving).SetIsDirector(true).SetMetadata(map[string]any{"paid_through_payroll": "no"}).ExecX(ctx)
	run(RunParams{CreatedBy: second})
	if r := client.ApprovalRequest.GetX(ctx, asked); r.Status != approvalrequest.StatusCancelled {
		t.Errorf("the request for the old figures = %s, want cancelled", r.Status)
	}
	after := slip(staff)
	if after.ID != before.ID || after.ApprovalStatus != "draft" || after.CreatedBy == nil || *after.CreatedBy != second {
		t.Errorf("payslip after the second run = %s, %s, by %v; want %s as a draft of the second person", after.ID, after.ApprovalStatus, after.CreatedBy, before.ID)
	}
	if slip(leaving) != nil {
		t.Error("somebody taken off the payroll still has a payslip")
	}
	if slip(casual) == nil {
		t.Error("the casual worker has no payslip")
	}
	if st, err := svc.GetRunStatus(ctx, tenant, dec, uuid.Nil); err != nil || !st.CanSubmit || st.Payslips != 2 {
		t.Fatalf("status = %+v, %v; want two payslips to submit", st, err)
	}
	if anew := submit(); anew == asked {
		t.Error("the changed run was not sent for approval again")
	}

	// A run of one group leaves the others' payslips alone.
	run(RunParams{EmploymentType: "casual", CreatedBy: second})
	if slip(staff) == nil {
		t.Error("a run of the casual workers removed a payslip of the staff")
	}
}

// Somebody paid for a piece of work needs no employee record, and a payment in the books stays as it is.
func TestIntegration_CasualPaymentByName(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	svc, tenant := NewService(client, nil), uuid.New()
	in := CasualPaymentInput{WageType: "lump_sum", Rate: decimal.NewFromInt(3500)}
	if _, err := svc.CreateCasualPayment(ctx, tenant, in); err == nil {
		t.Fatal("a payment to nobody was saved")
	}
	in.WorkerName, in.TaskDescription = "Demo Collector", "Rubbish collection"
	c, err := svc.CreateCasualPayment(ctx, tenant, in)
	if err != nil || !c.Amount.Equal(in.Rate) {
		t.Fatalf("payment by name = %+v, %v", c, err)
	}
	in.WorkerPhone, in.Quantity, in.Rate = "0700000000", decimal.NewFromInt(1), decimal.NewFromInt(4000)
	if c, err = svc.UpdateCasualPayment(ctx, tenant, c.ID, in); err != nil || c.WorkerPhone != in.WorkerPhone || !c.Amount.Equal(in.Rate) {
		t.Fatalf("change = %+v, %v", c, err)
	}
	if _, err := svc.ApproveCasualPayment(ctx, tenant, c.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
	// Approved, not paid yet: the day of payment and the phone can be put right, the cost cannot.
	day := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	in.PaymentDate, in.WorkerPhone, in.PaymentOption = &day, "0700000001", "mobile_money"
	if c, err = svc.UpdateCasualPayment(ctx, tenant, c.ID, in); err != nil || c.PaymentDate == nil || !c.PaymentDate.Equal(day) || c.WorkerPhone != "0700000001" || c.Status != "approved" {
		t.Errorf("payment date of an approved payment = %+v, %v", c, err)
	}
	for what, change := range map[string]func(*CasualPaymentInput){
		"amount": func(i *CasualPaymentInput) { i.Rate = decimal.NewFromInt(5000) },
		"person": func(i *CasualPaymentInput) { i.WorkerName = "Somebody Else" },
	} {
		other := in
		change(&other)
		if _, err := svc.UpdateCasualPayment(ctx, tenant, c.ID, other); err == nil {
			t.Errorf("the %s of an approved payment was changed", what)
		}
	}
	client.CasualPayment.UpdateOneID(c.ID).SetStatus("paid").ExecX(ctx)
	if _, err := svc.UpdateCasualPayment(ctx, tenant, c.ID, in); err == nil {
		t.Error("a paid payment was changed")
	}
	if err := svc.DeleteCasualPayment(ctx, tenant, c.ID); err == nil {
		t.Error("an approved payment was deleted")
	}
}

// An edit saves the whole form, so a payment moved to somebody else no longer goes to the first
// person. What the form does not show stays.
func TestIntegration_CasualPaymentMoved(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	svc, tenant := NewService(client, nil), uuid.New()
	worker := client.Employee.Create().SetTenantID(tenant).SetFirstName("Demo").SaveX(ctx)
	float := client.Advance.Create().SetTenantID(tenant).SetEmployeeID(worker.ID).SaveX(ctx)
	one, day := decimal.NewFromInt(1), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	in := CasualPaymentInput{EmployeeID: &worker.ID, ImprestAdvanceID: &float.ID, Quantity: one, Rate: one, PayrollMonth: &day, PaymentOption: "bank_transfer"}
	c, err := svc.CreateCasualPayment(ctx, tenant, in)
	if err != nil {
		t.Fatal(err)
	}
	named := CasualPaymentInput{WorkerName: " Demo Collector ", WorkerPhone: "0700000000", Quantity: one, Rate: one, PayrollMonth: &day}
	c, err = svc.UpdateCasualPayment(ctx, tenant, c.ID, named)
	if err != nil {
		t.Fatal(err)
	}
	if c = client.CasualPayment.GetX(ctx, c.ID); c.EmployeeID != nil || c.WorkerName != "Demo Collector" || c.PaymentOption != "" || c.PayrollMonth == nil {
		t.Errorf("moved to a named person = %+v", c)
	}
	if c.ImprestAdvanceID == nil || *c.ImprestAdvanceID != float.ID {
		t.Error("the edit lost the advance the payment was made from")
	}
	refund := CasualPaymentInput{SettlementMode: "reimburse_engager", WorkerName: "Demo Collector", EngagedByEmployeeID: &worker.ID, Quantity: one, Rate: one}
	if c, err = svc.UpdateCasualPayment(ctx, tenant, c.ID, refund); err != nil || c.EngagedByEmployeeID == nil || c.SettlementMode != "reimburse_engager" {
		t.Errorf("made a refund = %+v, %v", c, err)
	}
	refund.Rate = decimal.Zero
	if _, err = svc.UpdateCasualPayment(ctx, tenant, c.ID, refund); err == nil {
		t.Error("a payment of nothing was saved")
	}
}

// Only the person the company named approves the payroll. They are told by e-mail, a run that waits
// already goes to them, and nobody else's approval counts.
func TestIntegration_PayrollApprover(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant, period := uuid.New(), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	notices := events.NewNotifications(events.NewPublisher(client, "erp")).WithDirectory(employees.NewService(client), "https://erp.example.com")
	engine := approvals.NewService(client, approvals.NewNoticeEmitter(client, notices, nil))
	svc := NewService(client, nil)
	svc.SetApprovals(engine)

	login := func(name string) (*ent.Employee, uuid.UUID) {
		t.Helper()
		u := client.CustomUser.Create().SetTenantID(tenant).SetExternalID(uuid.NewString()).SetEmail(name + "@example.com").SaveX(ctx)
		return client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetUserID(u.ID).SaveX(ctx), u.ID
	}
	director, directorLogin := login("director")
	client.ContactDetails.Create().SetTenantID(tenant).SetEmployeeID(director.ID).SetPhone("0712345678").SaveX(ctx)
	_, hrLogin := login("hr")
	worker := client.Employee.Create().SetTenantID(tenant).SetFirstName("Worker").SaveX(ctx)
	client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(worker.ID).SetPaymentPeriod(period).SetPayrollStatus("complete").
		SetGrossPay(decimal.NewFromInt(50000)).SetNetPay(decimal.NewFromInt(40000)).SaveX(ctx)

	if err := svc.SetApprover(ctx, tenant, &worker.ID); err == nil {
		t.Error("somebody without a login cannot open the payroll, so cannot approve it")
	}
	ra, err := svc.SubmitRunForApproval(ctx, tenant, period, uuid.Nil, &hrLogin)
	if err != nil {
		t.Fatal(err)
	}
	if waits, err := engine.WaitsFor(ctx, tenant, *ra.RequestID, directorLogin); err != nil || waits {
		t.Fatalf("before anybody is named = %v, %v", waits, err)
	}
	if err := svc.SetApprover(ctx, tenant, &director.ID); err != nil {
		t.Fatal(err)
	}
	if a, err := svc.GetApprover(ctx, tenant); err != nil || a.EmployeeID == nil || *a.EmployeeID != director.ID || a.Name != "director" {
		t.Fatalf("approver = %+v, %v", a, err)
	}
	if waits, err := engine.WaitsFor(ctx, tenant, *ra.RequestID, directorLogin); err != nil || !waits {
		t.Fatalf("the waiting run must go to the new approver: %v, %v", waits, err)
	}

	told := false
	for _, ev := range client.OutboxEvent.Query().Where(outboxevent.TenantID(tenant), outboxevent.EventType("notification.requested")).AllX(ctx) {
		var event struct {
			Payload struct {
				Name     string         `json:"name"`
				Email    string         `json:"email"`
				Phone    string         `json:"phone"`
				Channels []string       `json:"channels"`
				Data     map[string]any `json:"data"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(ev.Payload, &event); err != nil {
			t.Fatal(err)
		}
		p := event.Payload
		told = told || p.Name == "director" && p.Email == "director@example.com" && p.Phone == "0712345678" &&
			slices.Contains(p.Channels, "whatsapp") && p.Data["reference"] == "Payroll Dec 2026, 1 payslip"
	}
	if !told {
		t.Error("the approver was not told by e-mail and WhatsApp")
	}

	mine, total, err := engine.ListRequests(ctx, tenant, approvals.Viewer{User: directorLogin}, approvals.RequestFilter{Mine: true}, 10, 0)
	if err != nil || total != 1 || !mine[0].CanDecide || mine[0].WaitingFor != "director" || mine[0].Page != "/payroll/process?month=2026-12&step=approve" {
		t.Fatalf("the approver's list = %+v, %d, %v", mine, total, err)
	}
	theirs, _, err := engine.ListRequests(ctx, tenant, approvals.Viewer{User: hrLogin, Decides: true}, approvals.RequestFilter{}, 10, 0)
	if err != nil || len(theirs) != 1 || theirs[0].CanDecide {
		t.Fatalf("HR's list = %+v, %v: the request is shown but is not theirs to decide", theirs, err)
	}

	approve := approvals.DecisionInput{RequestID: *ra.RequestID, Approve: true, ActedBy: &hrLogin}
	if _, err := engine.DecideAndApply(ctx, tenant, approve); err == nil {
		t.Fatal("HR approved a payroll the director has to approve")
	}
	approve.ActedBy = &directorLogin
	if dec, err := engine.DecideAndApply(ctx, tenant, approve); err != nil || dec.ApplyErr != nil {
		t.Fatalf("the director's approval = %v", err)
	}
	if st, err := svc.GetRunStatus(ctx, tenant, period, uuid.Nil); err != nil || st.Approved != 1 || !st.CanDisburse {
		t.Fatalf("status = %+v, %v", st, err)
	}

	// The approver who sends a run themselves has approved it.
	january := period.AddDate(0, 1, 0)
	client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(worker.ID).SetPaymentPeriod(january).SetPayrollStatus("complete").
		SetGrossPay(decimal.NewFromInt(50000)).SetNetPay(decimal.NewFromInt(40000)).SaveX(ctx)
	if ra, err := svc.SubmitRunForApproval(ctx, tenant, january, uuid.Nil, &directorLogin); err != nil || ra.Status != "approved" {
		t.Fatalf("a run sent by its approver = %+v, %v", ra, err)
	}
	if st, err := svc.GetRunStatus(ctx, tenant, january, uuid.Nil); err != nil || st.Approved != 1 {
		t.Fatalf("status of a run sent by its approver = %+v, %v", st, err)
	}
}

// A purchase HR wrote down is settled by the payroll like the others, but the till never made it, so
// the till is not told.
func TestIntegration_ManualPurchaseNotSentToTill(t *testing.T) {
	f := newDisburseFixture(t)
	buy := func(origin staffpurchasededuction.Origin, slip *ent.Payslip) *ent.StaffPurchaseDeduction {
		t.Helper()
		amount := decimal.NewFromInt(1200)
		p := f.client.StaffPurchaseDeduction.Create().SetTenantID(f.tenant).SetEmployeeID(slip.EmployeeID).SetOrigin(origin).
			SetSourceKey(uuid.NewString()).SetPrincipal(amount).SetInstallmentAmount(amount).SaveX(f.context)
		f.client.RecoveryLine.Create().SetTenantID(f.tenant).SetPayslipID(slip.ID).SetEmployeeID(slip.EmployeeID).
			SetRecoverableType(recoveryline.RecoverableTypeStaffPurchase).SetRecoverableID(p.ID).SetAmount(amount).SaveX(f.context)
		return p
	}
	manual := buy(staffpurchasededuction.OriginManual, f.slips[0])
	till := buy(staffpurchasededuction.OriginCreditSale, f.slips[1])
	f.approveRun(t)
	if _, err := f.d.Disburse(f.context, f.params); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*ent.StaffPurchaseDeduction{manual, till} {
		if got := f.client.StaffPurchaseDeduction.GetX(f.context, p.ID); got.Status != staffpurchasededuction.StatusSettled {
			t.Errorf("%s purchase = %s, want settled", got.Origin, got.Status)
		}
	}
	if n := f.events(t, "staff_purchase.recovered"); n != 1 {
		t.Errorf("events for the till = %d, want one, for its own sale", n)
	}
}
