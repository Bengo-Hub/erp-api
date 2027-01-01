package payemails

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings/payrolltest"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

// fakeNotices keeps what people are told outside the e-mails, and knows one payroll manager.
type fakeNotices struct{ one, managers []events.NotificationRequest }

func (f *fakeNotices) RequestNotification(_ context.Context, _ uuid.UUID, _ string, n events.NotificationRequest) error {
	f.one = append(f.one, n)
	return nil
}

func (f *fakeNotices) TellEach(_ context.Context, _ uuid.UUID, _ string, who []string, n events.NotificationRequest) error {
	if len(who) > 0 {
		f.managers = append(f.managers, n)
	}
	return nil
}

func (f *fakeNotices) Holders(context.Context, uuid.UUID, string) ([]string, error) {
	return []string{"manager"}, nil
}

// season is a company whose payroll began in December 2026, in the months people file for that year.
type season struct {
	*company
	told fakeNotices
}

func newSeason(t *testing.T, orm *ent.Client) *season {
	t.Helper()
	c := &season{company: newCompany(t, orm)}
	payrolltest.SeedPlatform(c.ctx, t, orm, c.svc.settings)
	return c
}

// hired is somebody who started in December, so their card needs no other month.
func (c *season) hired(name, mail string) *ent.Employee {
	e := c.person(name, mail)
	c.orm.HRDetails.Create().SetTenantID(c.id).SetEmployeeID(e.ID).SetDateJoined(c.month).SaveX(c.ctx)
	c.slip(e, "approved")
	return e
}

// run does the hourly job at a time in Nairobi and returns how many e-mails and notices it scheduled.
func (c *season) run(month time.Month, day, hour int) int {
	c.Helper()
	c.clock = time.Date(2027, month, day, hour-3, 0, 0, 0, time.UTC)
	n, err := c.svc.taxSeason(c.ctx, c.id, 2026, TaxSeason{Notices: &c.told, Managers: &c.told, Permission: "manage"})
	if err != nil {
		c.Fatal(err)
	}
	c.svc.SendDue(c.ctx)
	return n
}

// posted are the addresses that got an e-mail since the last look.
func (c *season) posted() []string {
	c.Helper()
	var out []string
	for _, m := range c.mail() {
		out = append(out, m.To...)
		if !strings.Contains(m.Subject, "2026") || strings.Contains(m.Subject+m.Message, "{{") || !slices.Equal(m.Data.Files, []string{"P9 for 2026"}) {
			c.Errorf("e-mail = %+v", m)
		}
		if !slices.ContainsFunc(m.Data.Facts, func(f struct{ Label, Value string }) bool { return f.Value == "30 April 2027" }) {
			c.Errorf("the deadline is not in the e-mail: %+v", m.Data.Facts)
		}
	}
	slices.Sort(out)
	return out
}

func TestIntegration_TaxSeason(t *testing.T) {
	orm := testdb.Client(t)

	t.Run("cards in January, reminders before the deadline", func(t *testing.T) {
		c := newSeason(t, orm)
		ann, ben := c.hired("Ann", "ann@example.com"), c.hired("Ben", "")
		cat := c.person("Cat", "cat@example.com") // no start date: the months before December are missing
		c.slip(cat, "approved")

		// The payroll managers hear in time what is missing, once.
		if n := c.run(time.January, 5, 10) + c.run(time.January, 6, 10); n != 0 || len(c.posted()) != 0 {
			t.Errorf("sent %d before the day", n)
		}
		if len(c.told.managers) != 1 || !strings.Contains(c.told.managers[0].Message, "Cat Doe") || strings.Contains(c.told.managers[0].Message, "Ann") {
			t.Errorf("managers were told %+v", c.told.managers)
		}
		if n := c.run(time.January, 15, 6) + c.run(time.January, 15, 19); n != 0 {
			t.Error("sent in the night")
		}
		if n := c.run(time.January, 15, 9); n != 1 {
			t.Errorf("scheduled %d cards, want 1", n)
		}
		if got := c.posted(); !slices.Equal(got, []string{"ann@example.com"}) {
			t.Errorf("cards went to %v", got)
		}
		if n := c.run(time.January, 15, 10); n != 0 {
			t.Error("the card went out twice")
		}
		// An address that HR adds later is enough.
		c.orm.Employee.UpdateOneID(ben.ID).SetEmail("ben@example.com").ExecX(c.ctx)
		c.run(time.January, 20, 9)
		if got := c.posted(); !slices.Equal(got, []string{"ben@example.com"}) {
			t.Errorf("after the address was added: %v", got)
		}

		if n := c.run(time.March, 30, 9); n != 0 {
			t.Error("reminded 31 days before the deadline")
		}
		if n := c.run(time.March, 31, 9) + c.run(time.April, 1, 9); n != 2 {
			t.Errorf("%d reminders, want one each", n)
		}
		if got := c.posted(); !slices.Equal(got, []string{"ann@example.com", "ben@example.com"}) {
			t.Errorf("reminders went to %v", got)
		}
		if len(c.told.one) != 2 || !slices.Equal(c.told.one[0].Channels, []string{"in_app", "whatsapp"}) || c.told.one[0].Data["deadline"] != "30 April 2027" {
			t.Errorf("notices = %+v", c.told.one)
		}

		// Whoever filed is left alone.
		if err := c.svc.cards.SetFiled(c.ctx, c.id, 2026, ann.ID, true); err != nil {
			t.Fatal(err)
		}
		c.run(time.April, 23, 9)
		c.run(time.April, 29, 9)
		if got := c.posted(); !slices.Equal(got, []string{"ben@example.com", "ben@example.com"}) {
			t.Errorf("the last reminders went to %v", got)
		}
		if n := c.run(time.May, 1, 9); n != 0 {
			t.Error("reminded after the deadline")
		}

		rows, err := c.svc.TaxCards(c.ctx, c.id, 2026, people.Filter{})
		if err != nil || len(rows) != 3 {
			t.Fatalf("%d cards, %v", len(rows), err)
		}
		for _, r := range rows {
			if got, want := r.LastEmail != nil && r.LastReminder != nil, r.EmployeeID != cat.ID; got != want {
				t.Errorf("%s: last e-mail %v, last reminder %v", r.Name, r.LastEmail, r.LastReminder)
			}
		}
	})

	t.Run("a card that just went out is the reminder", func(t *testing.T) {
		c := newSeason(t, orm)
		ann := c.hired("Ann", "")
		c.run(time.March, 1, 9)
		c.orm.Employee.UpdateOneID(ann.ID).SetEmail("ann@example.com").ExecX(c.ctx)
		if n := c.run(time.March, 31, 9) + c.run(time.April, 1, 9); n != 1 {
			t.Errorf("sent %d, want only the card", n)
		}
		if n := c.run(time.April, 4, 9); n != 1 {
			t.Errorf("sent %d three days later, want the reminder", n)
		}
	})

	t.Run("switched off", func(t *testing.T) {
		c := newSeason(t, orm)
		ann := c.hired("Ann", "ann@example.com")
		if _, err := c.svc.settings.SavePayEmails(c.ctx, c.id, []byte(`{"kinds":["payslip"]}`)); err != nil {
			t.Fatal(err)
		}
		if n := c.run(time.January, 15, 9) + c.run(time.March, 31, 9); n != 0 || len(c.posted()) != 0 {
			t.Errorf("sent %d although it is off", n)
		}
		// HR still sends them, and not twice by accident.
		send := func(again bool) Result {
			t.Helper()
			res, err := c.svc.SendTaxCards(c.ctx, c.id, "", 2026, []uuid.UUID{ann.ID}, Order{Again: again})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		if res := send(false); res.Scheduled != 1 {
			t.Errorf("by hand: %+v", res)
		}
		c.svc.SendDue(c.ctx)
		if res := send(false); res.Scheduled != 0 || res.Left[0].Reason != "Already sent" || res.Left[0].ID != ann.ID {
			t.Errorf("a second time without being told to: %+v", res)
		}
		if res := send(true); res.Scheduled != 1 {
			t.Errorf("told to send again: %+v", res)
		}
	})

	t.Run("a month's papers and its history stay about the month", func(t *testing.T) {
		c := newSeason(t, orm)
		c.hired("Ann", "ann@example.com")
		c.run(time.January, 15, 9)
		january := firstOfYear(2026)
		if rows, _, _, err := c.svc.History(c.ctx, c.id, HistoryFilter{Month: &january, Limit: 10}); err != nil || len(rows) != 0 {
			t.Errorf("the card is in January's history: %+v %v", rows, err)
		}
		if rows, _, _, err := c.svc.History(c.ctx, c.id, HistoryFilter{Kind: KindTaxCard, Limit: 10}); err != nil || len(rows) != 1 || rows[0].Period != "2026" {
			t.Errorf("history of the cards: %+v %v", rows, err)
		}
	})
}
