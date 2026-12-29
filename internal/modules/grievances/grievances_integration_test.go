package grievances

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/outboxevent"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

type fakeNumbers struct{ n int }

func (f *fakeNumbers) GenerateNumber(context.Context, uuid.UUID, string) (string, error) {
	f.n++
	return fmt.Sprintf("GRV/2026/%03d", f.n), nil
}

type fakeHolders []string

func (f fakeHolders) Holders(context.Context, uuid.UUID, string) ([]string, error) { return f, nil }

type utc struct{}

func (utc) TenantZone(context.Context, uuid.UUID) *time.Location { return time.UTC }

type fixture struct {
	client *ent.Client
	svc    *Service
	tenant uuid.UUID
	people map[string]*ent.Employee
}

func newFixture(t *testing.T, client *ent.Client, hrStaff ...string) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{client: client, tenant: uuid.New(), people: map[string]*ent.Employee{}}
	for _, name := range []string{"Asha", "Baraka", "Chege", "Dalila", "Esther"} {
		f.people[name] = client.Employee.Create().SetTenantID(f.tenant).SetFirstName(name).SetUserID(uuid.New()).SaveX(ctx)
	}
	var holders fakeHolders
	for _, name := range hrStaff {
		holders = append(holders, f.people[name].UserID.String())
	}
	f.svc = NewService(client, uuid.New(), Deps{Employees: employees.NewService(client), Numbers: &fakeNumbers{},
		Holders: holders, Zones: utc{}, Notify: events.NewNotifications(events.NewPublisher(client, "erp")), ManagePermission: "hrm.grievance.manage"})
	return f
}

func (f *fixture) reader(name string, hr bool) Reader {
	e := f.people[name]
	return Reader{Employee: e.ID, User: e.UserID, HR: hr}
}

// told returns the logins that got a message, and clears the outbox.
func (f *fixture) told(t *testing.T) (users map[string]bool, words string) {
	t.Helper()
	ctx := context.Background()
	users = map[string]bool{}
	for _, e := range f.client.OutboxEvent.Query().Where(outboxevent.TenantID(f.tenant)).AllX(ctx) {
		raw, _ := json.Marshal(e.Payload)
		words += string(raw)
		for name, p := range f.people {
			if strings.Contains(string(raw), p.UserID.String()) {
				users[name] = true
			}
		}
	}
	f.client.OutboxEvent.Delete().Where(outboxevent.TenantID(f.tenant)).ExecX(ctx)
	return users, words
}

func TestIntegration_Grievances(t *testing.T) {
	client := testdb.Client(t)
	ctx := context.Background()

	t.Run("who reads it", func(t *testing.T) {
		f := newFixture(t, client, "Baraka", "Esther")
		about := f.people["Baraka"].ID // one of the two HR people is the person named
		g, err := f.svc.Raise(ctx, f.tenant, f.people["Asha"].ID, Input{Category: "Harassment or bullying", Subject: "Shouting in the kitchen",
			Details: "It happened twice.", About: &about}, f.people["Asha"].UserID)
		if err != nil {
			t.Fatal(err)
		}
		users, words := f.told(t)
		if len(users) != 1 || !users["Esther"] {
			t.Errorf("told %v, want the other HR person only", users)
		}
		if strings.Contains(words, "Shouting") || strings.Contains(words, "twice") {
			t.Errorf("the message carries the grievance: %s", words)
		}
		if want := time.Now().UTC().AddDate(0, 0, 14).Format(isoDay); g.DueDate != want || !g.Mine {
			t.Errorf("due %s, want %s; mine %v", g.DueDate, want, g.Mine)
		}

		for _, c := range []struct {
			who  string
			hr   bool
			sees bool
		}{{"Asha", false, true}, {"Baraka", true, false}, {"Chege", false, false}, {"Esther", true, true}} {
			_, err := f.svc.Get(ctx, f.tenant, g.ID, f.reader(c.who, c.hr))
			if c.sees != (err == nil) || (!c.sees && !ent.IsNotFound(err)) {
				t.Errorf("%s (hr %v): %v, want it readable %v", c.who, c.hr, err, c.sees)
			}
			rows, total, err := f.svc.List(ctx, f.tenant, f.reader(c.who, c.hr), Filter{}, 20, 0)
			if wantList := c.who == "Chege" || c.who == "Esther"; err != nil || (total == 1) != wantList || len(rows) != total {
				t.Errorf("%s: list %d %v", c.who, total, err) // the handler lets HR call List only
			}
		}
		if _, err := f.svc.Get(ctx, uuid.New(), g.ID, f.reader("Esther", true)); !ent.IsNotFound(err) {
			t.Errorf("another company: %v", err)
		}
		if n, err := f.svc.Summary(ctx, f.tenant, f.reader("Baraka", true)); err != nil || n.Waiting != 0 {
			t.Errorf("the summary counts a grievance about the reader: %+v %v", n, err)
		}
	})

	t.Run("from assignment to appeal", func(t *testing.T) {
		f := newFixture(t, client, "Esther")
		asha, chege, hr := f.reader("Asha", false), f.reader("Chege", false), f.reader("Esther", true)
		about := f.people["Baraka"].ID
		g, err := f.svc.Raise(ctx, f.tenant, asha.Employee, Input{Category: "Other", Subject: "Late pay", Details: "Two months.", About: &about}, asha.User)
		if err != nil {
			t.Fatal(err)
		}
		for name, who := range map[string]string{"the person named": "Baraka", "the raiser": "Asha"} {
			if _, err := f.svc.Assign(ctx, f.tenant, g.ID, hr, Assignment{Handler: f.people[who].ID}); err == nil {
				t.Errorf("%s was made handler", name)
			}
		}
		if _, err := f.svc.Assign(ctx, f.tenant, g.ID, asha, Assignment{Handler: chege.Employee}); err == nil {
			t.Error("the raiser assigned it")
		}
		_, _ = f.told(t)
		if _, err := f.svc.Assign(ctx, f.tenant, g.ID, hr, Assignment{Handler: chege.Employee}); err != nil {
			t.Fatal(err)
		}
		if users, _ := f.told(t); !users["Chege"] || !users["Asha"] || users["Baraka"] {
			t.Errorf("told %v, want the handler and the raiser", users)
		}
		if _, err := f.svc.Note(ctx, f.tenant, g.ID, chege, "Spoke to payroll in private", false); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.Note(ctx, f.tenant, g.ID, chege, "We are checking", true); err != nil {
			t.Fatal(err)
		}
		mine, err := f.svc.Get(ctx, f.tenant, g.ID, asha)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(mine)
		if strings.Contains(string(raw), "in private") || !strings.Contains(string(raw), "We are checking") {
			t.Errorf("the raiser reads: %s", raw)
		}
		if _, err := f.svc.OpenDisciplinary(ctx, f.tenant, g.ID, chege, Discipline{Category: "conduct", Description: "Late payroll"}); err != nil {
			t.Fatal(err)
		}
		if mine, err = f.svc.Get(ctx, f.tenant, g.ID, asha); err != nil || mine.DisciplinaryID != nil {
			t.Errorf("the raiser learns of the disciplinary record: %+v %v", mine, err)
		}
		if _, err := f.svc.Resolve(ctx, f.tenant, g.ID, asha, "Fine"); err == nil {
			t.Error("the raiser answered their own grievance")
		}
		if _, err := f.svc.Resolve(ctx, f.tenant, g.ID, chege, "Paid today."); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.Appeal(ctx, f.tenant, g.ID, asha, "Not all of it"); err != nil {
			t.Fatal(err)
		}
		if d, err := f.svc.Get(ctx, f.tenant, g.ID, hr); err != nil || d.Handler != nil || d.Status != "appealed" {
			t.Errorf("after the appeal: %+v %v", d, err)
		}
		if _, err := f.svc.Get(ctx, f.tenant, g.ID, chege); !ent.IsNotFound(err) {
			t.Errorf("the first handler still reads it: %v", err)
		}
		// A handler who passes it on gets the result, and then has no place in it any more.
		if _, err := f.svc.Assign(ctx, f.tenant, g.ID, hr, Assignment{Handler: f.people["Dalila"].ID}); err != nil {
			t.Fatal(err)
		}
		if d, err := f.svc.Assign(ctx, f.tenant, g.ID, f.reader("Dalila", false), Assignment{Handler: f.people["Esther"].ID}); err != nil || d.Handler == nil || d.Handler.Name != "Esther" {
			t.Errorf("passing it on: %+v %v", d, err)
		}
		if _, err := f.svc.Resolve(ctx, f.tenant, g.ID, hr, "The rest is paid."); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.Close(ctx, f.tenant, g.ID, hr); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.Note(ctx, f.tenant, g.ID, hr, "One more", false); err == nil {
			t.Error("a note on a closed grievance was accepted")
		}
	})

	t.Run("anonymous leaves no trace", func(t *testing.T) {
		f := newFixture(t, client, "Esther")
		asha := f.reader("Asha", false)
		g, err := f.svc.Raise(ctx, f.tenant, asha.Employee, Input{Category: "Other", Subject: "Theft", Details: "In the store.", Anonymous: true}, asha.User)
		if err != nil {
			t.Fatal(err)
		}
		row := client.Grievance.GetX(ctx, g.ID)
		raw, _ := json.Marshal(row)
		_, words := f.told(t)
		for _, id := range []string{asha.Employee.String(), asha.User.String()} {
			if strings.Contains(string(raw), id) || strings.Contains(words, id) {
				t.Errorf("the grievance or its message names the person: %s %s", raw, words)
			}
		}
		if rows, _, err := f.svc.Raised(ctx, f.tenant, asha.Employee, 20, 0); err != nil || len(rows) != 0 {
			t.Errorf("own list: %+v %v", rows, err)
		}
	})

	t.Run("two people at once", func(t *testing.T) {
		f := newFixture(t, client, "Esther")
		asha, hr := f.reader("Asha", false), f.reader("Esther", true)
		g, err := f.svc.Raise(ctx, f.tenant, asha.Employee, Input{Category: "Other", Subject: "Heat", Details: "No fan."}, asha.User)
		if err != nil {
			t.Fatal(err)
		}
		old := client.Grievance.GetX(ctx, g.ID)
		if _, err := f.svc.Note(ctx, f.tenant, g.ID, hr, "First", false); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.change(ctx, old, nil, step(stepNote, "Second", hr.User, false)); err == nil {
			t.Error("a step on an old copy was accepted, so the first one is lost")
		}
	})

	t.Run("settings", func(t *testing.T) {
		f := newFixture(t, client)
		if _, err := f.svc.SaveSettings(ctx, f.tenant, []byte(`{"answer_days":0}`)); err == nil {
			t.Error("zero days accepted")
		}
		rec, err := f.svc.SaveSettings(ctx, f.tenant, []byte(`{"answer_days":7}`))
		if err != nil || rec.Value.AnswerDays != 7 || len(rec.Value.Categories) != len(DefaultSettings().Categories) {
			t.Errorf("own settings: %+v %v", rec, err)
		}
		if rec, err = f.svc.Settings(ctx, uuid.New()); err != nil || rec.Value.AnswerDays != 14 {
			t.Errorf("another company: %+v %v", rec, err)
		}
	})
}
