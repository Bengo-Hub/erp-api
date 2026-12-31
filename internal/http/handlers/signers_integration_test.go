package handlers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/exits"
)

// On 31 December 2026 support ran a company's payroll again, and every payslip lost its "Prepared
// By": the login of support has no name and no staff record in the company.
func TestIntegration_PreparedByIsTheCompanysOwnRunner(t *testing.T) {
	client, ctx := handlersTestClient(t), context.Background()
	tenant, runner, support := uuid.New(), uuid.New(), uuid.New()
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	client.Employee.Create().SetTenantID(tenant).SetFirstName("Ann").SetLastName("Doe").SetUserID(runner).
		SetMetadata(map[string]any{"middle_name": "Wanjiru"}).SaveX(ctx)
	run := func(by uuid.UUID, at time.Time, status string) {
		job := client.PayrollRunJob.Create().SetTenantID(tenant).SetPeriod(month).SetCreatedBy(by).SetCreatedAt(at)
		job.Mutation().SetStatus("completed")
		if status != "completed" {
			job.Mutation().SetStatus("failed")
		}
		job.SaveX(ctx)
	}
	run(runner, month.AddDate(0, 0, 28), "completed")
	run(support, month.AddDate(0, 0, 30), "completed")

	h := &DocumentsHandler{log: zap.NewNop(), orm: client}
	doc := &docs.Document{PreparedBy: "Default"}
	h.applyPayslipSignoff(ctx, tenant, &ent.Payslip{CreatedBy: &support, PaymentPeriod: &month}, doc)
	if doc.PreparedBy != "Ann Wanjiru Doe" {
		t.Errorf("prepared by %q, want the company's own runner with all names", doc.PreparedBy)
	}

	// Nobody of the company ran it: the name on the login, and without one the default stays.
	other := uuid.New()
	doc = &docs.Document{PreparedBy: "Default"}
	h.applyPayslipSignoff(ctx, other, &ent.Payslip{CreatedBy: &support, PaymentPeriod: &month}, doc)
	if doc.PreparedBy != "Default" {
		t.Errorf("prepared by %q, want the default", doc.PreparedBy)
	}
	client.CustomUser.Create().SetID(support).SetTenantID(other).SetExternalID(support.String()).SetEmail("support@example.com").
		SetFirstName("Sam").SetLastName("Support").SaveX(ctx)
	h.applyPayslipSignoff(ctx, other, &ent.Payslip{CreatedBy: &support, PaymentPeriod: &month}, doc)
	if doc.PreparedBy != "Sam Support" {
		t.Errorf("prepared by %q, want the name on the login", doc.PreparedBy)
	}
}

func TestIntegration_CertificateOfService(t *testing.T) {
	client, ctx := handlersTestClient(t), context.Background()
	tenant, login := uuid.New(), uuid.New()
	staff := employees.NewService(client)
	leaver := client.Employee.Create().SetTenantID(tenant).SetFirstName("Sam").SetLastName("Doe").SetEmployeeNumber("ACME/2026/012").SaveX(ctx)
	client.Employee.Create().SetTenantID(tenant).SetFirstName("Ann").SetLastName("Doe").SetUserID(login).SaveX(ctx)

	d := docRenderer{emp: staff, tpl: doctemplates.NewService(client, uuid.New())}
	c := &exits.Certificate{Employee: leaver, LastDay: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), PlaceOfWork: "Acme Busia"}
	_, _, err := d.certificate(ctx, tenant, c, employees.Signatory{})
	if err == nil {
		t.Fatal("a certificate without a start date, a job title and an address is issued")
	}
	for _, want := range []string{"start date", "job title", "address"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not name the missing %s", err, want)
		}
	}
	if got := c.Missing("Busia Town"); len(got) != 2 {
		t.Errorf("missing %v, want the start date and the job title", got)
	}
	start := time.Date(2025, 3, 3, 0, 0, 0, 0, time.UTC)
	c.StartDate, c.JobTitle = &start, "Waiter"
	if got := c.Missing("Busia Town"); len(got) != 0 {
		t.Errorf("missing %v, want nothing", got)
	}

	by := signers{log: zap.NewNop(), orm: client}.signatory(ctx, tenant, staff, uuid.New(), login)
	if by.Name != "Ann Doe" {
		t.Errorf("signed by %q, want the first login that works for the company", by.Name)
	}
	body := employees.RenderTemplate(mustTemplate(t, d, tenant), employees.ContractTermsInput{CompanyName: "ACME LTD", CompanyAddress: "Busia Town",
		EmployeeName: "Sam Doe", JobTitle: c.JobTitle, StartDate: c.StartDate, LastDay: &c.LastDay, PlaceOfWork: c.PlaceOfWork, StaffNumber: "ACME/2026/012"})
	for _, want := range []string{"ACME/2026/012", "3 March 2025", "24 December 2026", "Waiter", "Acme Busia", "Busia Town"} {
		if !strings.Contains(body, want) {
			t.Errorf("the certificate lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "{{") || strings.Contains(body, "____") {
		t.Errorf("the certificate has gaps:\n%s", body)
	}
}

func mustTemplate(t *testing.T, d docRenderer, tenant uuid.UUID) string {
	t.Helper()
	v, err := d.tpl.EffectiveTemplate(context.Background(), tenant, doctemplates.KeyCertificateOfService)
	if err != nil {
		t.Fatal(err)
	}
	return v.BodyHTML
}
