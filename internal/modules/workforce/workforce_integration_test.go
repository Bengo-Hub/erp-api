package workforce

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/jobposting"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

func TestIntegration_Workforce(t *testing.T) {
	client := testdb.Client(t)
	ctx := context.Background()
	svc := NewService(client, employees.NewService(client))
	tenant := uuid.New()
	year := time.Now().Year()

	waiter := client.JobTitle.Create().SetTenantID(tenant).SetTitle("Waiter").SaveX(ctx)
	manager := client.JobTitle.Create().SetTenantID(tenant).SetTitle("Manager").SaveX(ctx)
	foreign := client.JobTitle.Create().SetTenantID(uuid.New()).SetTitle("Waiter").SaveX(ctx)
	hire := func(name string, title *ent.JobTitle, gone bool) *ent.Employee {
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetTerminated(gone).SaveX(ctx)
		if title != nil {
			client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetJobTitleID(title.ID).SaveX(ctx)
		}
		return e
	}
	asha, baraka := hire("Asha", manager, false), hire("Baraka", waiter, false)
	hire("Chege", waiter, false)
	gone := hire("Dalila", waiter, true)
	hire("Esther", nil, false)
	client.JobPosting.Create().SetTenantID(tenant).SetTitle(" waiter ").SetStatus(jobposting.StatusOpen).SetNumPositions(3).SaveX(ctx)

	t.Run("plan against people", func(t *testing.T) {
		id, err := svc.AddPosition(ctx, tenant, PositionInput{Year: year, JobTitleID: waiter.ID, Planned: 4, MonthlyCost: decimal.NewFromInt(25000), StartMonth: 7})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AddPosition(ctx, tenant, PositionInput{Year: year, JobTitleID: foreign.ID, Planned: 1}); err == nil {
			t.Error("a job title of another company was accepted")
		}
		plan, err := svc.Headcount(ctx, tenant, uuid.Nil, year)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Positions) != 1 {
			t.Fatalf("plan: %+v", plan)
		}
		p := plan.Positions[0]
		if p.JobTitle.Name != "Waiter" || p.Filled != 2 || p.Recruiting != 3 || !p.YearCost.Equal(decimal.NewFromInt(600000)) {
			t.Errorf("line: %+v, want 2 filled, 3 advertised, 600,000", p)
		}
		// The manager and the person without a job title are not planned; who left counts nowhere.
		if len(plan.Unplanned) != 2 || plan.Totals.Filled != 4 || plan.Totals.Open != 2 || plan.Totals.Surplus != 2 {
			t.Errorf("unplanned %+v, totals %+v", plan.Unplanned, plan.Totals)
		}

		by := uuid.New()
		if err := svc.SetStatus(ctx, tenant, []uuid.UUID{id}, "approved", &by); err != nil {
			t.Fatal(err)
		}
		if err := svc.SetStatus(ctx, uuid.New(), []uuid.UUID{id}, "draft", &by); err == nil {
			t.Error("another company changed the line")
		}
		if err := svc.UpdatePosition(ctx, tenant, id, PositionInput{Year: year, JobTitleID: waiter.ID, Planned: 5}); err != nil {
			t.Fatal(err)
		}
		if l := client.HeadcountPosition.GetX(ctx, id); l.Status != "draft" || l.ApprovedAt != nil || l.ApprovedBy != nil {
			t.Errorf("a changed line keeps its approval: %+v", l)
		}
		if n, err := svc.CopyYear(ctx, tenant, year, year+1); err != nil || n != 1 {
			t.Errorf("copy = %d, %v", n, err)
		}
		if _, err := svc.CopyYear(ctx, tenant, year, year+1); err == nil {
			t.Error("a year with a plan was copied over")
		}
	})

	t.Run("succession", func(t *testing.T) {
		in := KeyJobInput{JobTitleID: manager.ID, IncumbentID: &asha.ID, Risk: "high", Impact: "high",
			Candidates: []schema.SuccessionCandidate{{EmployeeID: gone.ID, Readiness: ReadyNow}}}
		k, err := svc.AddKeyJob(ctx, tenant, in)
		if err != nil {
			t.Fatal(err)
		}
		if k.Priority != 9 || k.Covered || !k.Candidates[0].Left {
			t.Errorf("a candidate who left covers nothing: %+v", k)
		}
		in.Candidates = []schema.SuccessionCandidate{{EmployeeID: baraka.ID, Readiness: ReadyNow}}
		if k, err = svc.UpdateKeyJob(ctx, tenant, k.ID, in); err != nil || !k.Covered {
			t.Errorf("covered = %+v, %v", k, err)
		}
		in.Candidates = append(in.Candidates, schema.SuccessionCandidate{EmployeeID: asha.ID, Readiness: ReadyNow})
		if _, err = svc.UpdateKeyJob(ctx, tenant, k.ID, in); err == nil {
			t.Error("the person in the job was accepted as their own successor")
		}
		last := time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		client.EmployeeExit.Create().SetTenantID(tenant).SetEmployeeID(asha.ID).SetKind("resignation").
			SetStatus(employeeexit.StatusOpen).SetLastWorkingDay(last).SaveX(ctx)
		jobs, err := svc.Succession(ctx, tenant)
		if err != nil || len(jobs) != 1 || jobs[0].LeavingOn != last.Format(isoDay) {
			t.Errorf("jobs = %+v, %v, want the leaving date", jobs, err)
		}
		if err := svc.RemoveKeyJob(ctx, uuid.New(), k.ID); err == nil {
			t.Error("another company removed the key job")
		}
	})
}
