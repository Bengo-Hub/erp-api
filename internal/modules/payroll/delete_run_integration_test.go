package payroll

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancededuction"
	"github.com/Bengo-Hub/erp-api/internal/ent/payrollrunjob"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipaudit"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipline"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/modules/approvals"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// runFixture is a company with three people and a loss to recover, ready to run October 2026.
type runFixture struct {
	*testing.T
	ctx    context.Context
	c      *ent.Client
	svc    *Service
	tenant uuid.UUID
	month  time.Time
	people map[string]*ent.Employee
	late   uuid.UUID // an approved deduction of the first person
}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	client := testClient(t)
	f := &runFixture{T: t, ctx: context.Background(), c: client, tenant: uuid.New(), month: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), people: map[string]*ent.Employee{}}
	set := payrollsettings.NewService(client, uuid.New())
	seedPlatformPayroll(t, f.ctx, client, set)
	f.svc = NewService(client, set)
	f.svc.SetApprovals(approvals.NewService(client, nil))
	joined := f.month.AddDate(-1, 0, 0)
	for name, kind := range map[string]string{"Asha": "permanent", "Baraka": "casual", "Chebet": "casual"} {
		e := client.Employee.Create().SetTenantID(f.tenant).SetFirstName(name).SetLastName("Test").SaveX(f.ctx)
		client.HRDetails.Create().SetTenantID(f.tenant).SetEmployeeID(e.ID).SetEmploymentType(kind).SetDateJoined(joined).SaveX(f.ctx)
		client.SalaryDetails.Create().SetTenantID(f.tenant).SetEmployeeID(e.ID).SetMonthlySalary(decimal.NewFromInt(30000)).SaveX(f.ctx)
		f.people[name] = e
	}
	asha := f.people["Asha"].ID
	f.late = client.AttendanceDeduction.Create().SetTenantID(f.tenant).SetEmployeeID(asha).SetPeriod(f.month).SetKind(attendancededuction.KindLate).
		SetOccurrences(1).SetBasis("1 arrival").SetAmount(decimal.NewFromInt(200)).SetStatus(attendancededuction.StatusApproved).SaveX(f.ctx).ID
	client.LossAndDamage.Create().SetTenantID(f.tenant).SetEmployeeID(asha).SetDamageAmount(decimal.NewFromInt(500)).
		SetIssueDate(f.month.AddDate(0, 0, 9)).SetApproved(true).SetIsActive(true).SaveX(f.ctx)
	return f
}

func (f *runFixture) run(p RunParams) {
	f.Helper()
	p.TenantID, p.Period, p.Persist, p.RecoverAdvances = f.tenant, f.month, true, true
	if _, err := f.svc.RunAll(f.ctx, p); err != nil {
		f.Fatal(err)
	}
}

func (f *runFixture) slips() int {
	return f.c.Payslip.Query().Where(payslip.TenantID(f.tenant)).CountX(f.ctx)
}

func (f *runFixture) refused(what string, err error, want string) {
	f.Helper()
	var no *refuse.Error
	if !errors.As(err, &no) || !strings.Contains(no.Message, want) {
		f.Errorf("%s: %v, want a refusal that says %q", what, err, want)
	}
}

// Deleting a run leaves nothing of it but one entry that says who did it, and the next run is fresh.
func TestIntegration_DeleteRun(t *testing.T) {
	f := newRunFixture(t)
	by := uuid.New()
	f.run(RunParams{})
	if _, err := f.svc.SubmitRunForApproval(f.ctx, f.tenant, f.month, uuid.Nil, &by); err != nil {
		t.Fatal(err)
	}
	f.c.PayrollRunJob.Create().SetTenantID(f.tenant).SetPeriod(f.month).SetStatus(payrollrunjob.StatusCompleted).SaveX(f.ctx)
	if st, err := f.svc.GetRunStatus(f.ctx, f.tenant, f.month, uuid.Nil); err != nil || !st.CanDelete || st.Pending != 3 {
		t.Fatalf("status = %+v %v, want three pending payslips that can be deleted", st, err)
	}
	if n := f.c.RecoveryLine.Query().Where(recoveryline.TenantID(f.tenant)).CountX(f.ctx); n != 1 {
		t.Fatalf("%d recovery lines before, want the loss", n)
	}
	// Another company's run of the month is not touched.
	other := f.c.Payslip.Create().SetTenantID(uuid.New()).SetEmployeeID(uuid.New()).SetPaymentPeriod(f.month).SetPayrollStatus("complete").SaveX(f.ctx)

	gone, err := f.svc.DeleteRun(f.ctx, f.tenant, f.month, uuid.Nil, by)
	if err != nil || gone.Payslips != 3 || !gone.NetPay.IsPositive() {
		t.Fatalf("delete = %+v %v", gone, err)
	}
	left := map[string]int{
		"payslips":         f.slips(),
		"payslip lines":    f.c.PayslipLine.Query().Where(payslipline.TenantID(f.tenant)).CountX(f.ctx),
		"recovery lines":   f.c.RecoveryLine.Query().Where(recoveryline.TenantID(f.tenant)).CountX(f.ctx),
		"requests":         f.c.ApprovalRequest.Query().Where(approvalrequest.TenantID(f.tenant)).CountX(f.ctx),
		"progress records": f.c.PayrollRunJob.Query().Where(payrollrunjob.TenantID(f.tenant)).CountX(f.ctx),
	}
	for what, n := range left {
		if n != 0 {
			t.Errorf("%d %s left", n, what)
		}
	}
	if d := f.c.AttendanceDeduction.GetX(f.ctx, f.late); d.Status != attendancededuction.StatusApproved || d.PayslipID != nil {
		t.Errorf("the late arrival = %s on %v, want it open again", d.Status, d.PayslipID)
	}
	f.c.Payslip.GetX(f.ctx, other.ID)
	entry := f.c.PayslipAudit.Query().Where(payslipaudit.TenantID(f.tenant)).OnlyX(f.ctx)
	if entry.Action != auditRunDeleted || entry.ActionBy == nil || *entry.ActionBy != by || !strings.Contains(*entry.Remarks, "October 2026 deleted: 3 payslips") {
		t.Errorf("entry = %+v", entry)
	}
	_, err = f.svc.DeleteRun(f.ctx, f.tenant, f.month, uuid.Nil, by)
	f.refused("deleting nothing", err, "no payroll run for October 2026")

	f.run(RunParams{})
	if n := f.slips(); n != 3 {
		t.Errorf("%d payslips after a fresh run, want 3", n)
	}
}

// Money that left, or may have left, keeps its run.
func TestIntegration_DeleteRunRefuses(t *testing.T) {
	f := newRunFixture(t)
	f.run(RunParams{})
	slip := f.c.Payslip.Query().Where(payslip.TenantID(f.tenant)).FirstX(f.ctx)
	try := func() error {
		_, err := f.svc.DeleteRun(f.ctx, f.tenant, f.month, uuid.Nil, uuid.Nil)
		return err
	}

	job := f.c.PayrollRunJob.Create().SetTenantID(f.tenant).SetPeriod(f.month).SetStatus(payrollrunjob.StatusRunning).SetActiveLock("active").SaveX(f.ctx)
	f.refused("a run at work", try(), "still being worked out")
	f.c.PayrollRunJob.DeleteOne(job).ExecX(f.ctx)

	approved := slip.Update().SetApprovalStatus("approved").SaveX(f.ctx)
	file := f.c.PayslipAudit.Create().SetTenantID(f.tenant).SetPayslipID(slip.ID).SetAction(AuditBankFile).SaveX(f.ctx)
	f.refused("in a bank file", try(), "bank payment file")
	f.c.PayslipAudit.DeleteOne(file).ExecX(f.ctx)

	posted := approved.Update().SetBatchRef("PAY-1").SaveX(f.ctx)
	f.refused("posted", try(), "reverse it first")
	f.refused("one posted payslip", f.svc.SoftDeletePayslip(f.ctx, f.tenant, slip.ID), "has to stay")

	posted.Update().SetPublished(true).ExecX(f.ctx)
	f.refused("paid", try(), "already paid")
	if st, err := f.svc.GetRunStatus(f.ctx, f.tenant, f.month, uuid.Nil); err != nil || st.CanDelete {
		t.Errorf("a paid run is offered for deletion: %+v %v", st, err)
	}
	if n := f.slips(); n != 3 {
		t.Errorf("%d payslips left, want all 3", n)
	}
	if err := f.svc.SoftDeletePayslip(f.ctx, uuid.New(), slip.ID); !ent.IsNotFound(err) {
		t.Errorf("another company's payslip: %v, want not found", err)
	}
}

// A run for one group leaves the others alone, but drops the payslip of a staff record that is gone.
func TestIntegration_RunDropsRemovedStaff(t *testing.T) {
	f := newRunFixture(t)
	f.run(RunParams{})
	f.people["Chebet"].Update().SetDeleted(true).ExecX(f.ctx)
	f.run(RunParams{EmploymentType: "permanent"})
	var names []string
	for _, name := range []string{"Asha", "Baraka", "Chebet"} {
		if f.c.Payslip.Query().Where(payslip.EmployeeID(f.people[name].ID), payslip.DeleteStatus(false)).ExistX(f.ctx) {
			names = append(names, name)
		}
	}
	if got := strings.Join(names, " "); got != "Asha Baraka" {
		t.Errorf("payslips of %q, want Asha and Baraka", got)
	}
}
