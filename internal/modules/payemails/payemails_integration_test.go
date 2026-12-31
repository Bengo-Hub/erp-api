package payemails

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/consultantvoucher"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/outboxevent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payemail"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

// fakeFiles attaches one small file, or fails the way it is told to.
type fakeFiles struct {
	err  error
	size int
}

func (f *fakeFiles) Files(_ context.Context, _ uuid.UUID, it Item) ([]File, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []File{{Name: "paper.pdf", Mime: "application/pdf", Title: fileTitles(it)[0], Body: make([]byte, max(f.size, 3))}}, nil
}

// company is one tenant with a payroll of December 2026, seen at noon on the 31st.
type company struct {
	*testing.T
	ctx    context.Context
	orm    *ent.Client
	id     uuid.UUID
	svc    *Service
	files  *fakeFiles
	month  time.Time
	clock  time.Time
	outbox int
}

func newCompany(t *testing.T, orm *ent.Client) *company {
	t.Helper()
	c := &company{T: t, ctx: context.Background(), orm: orm, id: uuid.New(), files: &fakeFiles{},
		month: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), clock: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
	orm.AuthTenant.Create().SetID(c.id).SetName("Acme Ltd").SetSlug("acme-" + c.id.String()[:8]).SaveX(c.ctx)
	c.svc = NewService(orm, zap.NewNop(), employees.NewService(orm), payrollsettings.NewService(orm, uuid.New()), c.files, "erp")
	c.svc.now = func() time.Time { return c.clock }
	return c
}

func (c *company) person(name, mail string) *ent.Employee {
	return c.orm.Employee.Create().SetTenantID(c.id).SetFirstName(name).SetLastName("Doe").SetEmployeeNumber("ACME/" + name).SetEmail(mail).SaveX(c.ctx)
}

func (c *company) slip(e *ent.Employee, approval string) *ent.Payslip {
	return c.orm.Payslip.Create().SetTenantID(c.id).SetEmployeeID(e.ID).SetPaymentPeriod(c.month).SetPayrollStatus("complete").
		SetApprovalStatus(approval).SetNetPay(decimal.NewFromInt(12500)).SaveX(c.ctx)
}

func (c *company) send(o Order) Result {
	c.Helper()
	res, err := c.svc.Send(c.ctx, c.id, o)
	if err != nil {
		c.Fatal(err)
	}
	return res
}

// rows are the e-mails about one paper, oldest first.
func (c *company) rows(id uuid.UUID) []*ent.PayEmail {
	return c.orm.PayEmail.Query().Where(payemail.TenantID(c.id), payemail.ObjectID(id)).Order(ent.Asc(payemail.FieldCreatedAt)).AllX(c.ctx)
}

func (c *company) only(id uuid.UUID, status string) *ent.PayEmail {
	c.Helper()
	rows := c.rows(id)
	if len(rows) != 1 || rows[0].Status != status {
		c.Fatalf("e-mails of the paper = %v, want one that is %s", rows, status)
	}
	return rows[0]
}

type mailed struct {
	To      []string `json:"recipient_list"`
	Subject string   `json:"subject"`
	Message string   `json:"message"`
	Data    struct {
		Heading, Greeting string
		Files             []string
		Facts             []struct{ Label, Value string }
	} `json:"data"`
	Reference   struct{ Type, ID string } `json:"reference"`
	Attachments []struct {
		Filename, Content, Encoding string
	} `json:"attachments"`
}

// mail are the requests to notifications-api since the last look.
func (c *company) mail() []mailed {
	c.Helper()
	rows := c.orm.OutboxEvent.Query().Where(outboxevent.TenantID(c.id), outboxevent.EventType("email.requested")).
		Order(ent.Asc(outboxevent.FieldCreatedAt)).AllX(c.ctx)
	var out []mailed
	for _, r := range rows[c.outbox:] {
		var env struct {
			Payload mailed `json:"payload"`
		}
		if err := json.Unmarshal(r.Payload, &env); err != nil {
			c.Fatal(err)
		}
		out = append(out, env.Payload)
	}
	c.outbox = len(rows)
	return out
}

func slipRef(p *ent.Payslip) Ref { return Ref{Kind: KindPayslip, ID: p.ID} }

func TestIntegration_PayEmails(t *testing.T) {
	orm := testdb.Client(t)

	t.Run("two hours after the approval, once per person and month", func(t *testing.T) {
		c := newCompany(t, orm)
		ann, ben := c.person("Ann", "ann@example.com"), c.person("Ben", "")
		a, b := c.slip(ann, "approved"), c.slip(ben, "approved")
		c.svc.Approved(c.ctx, c.id, KindPayslip, a.ID, b.ID)
		c.svc.Approved(c.ctx, c.id, KindPayslip, a.ID) // approved twice, one e-mail

		e := c.only(a.ID, StatusScheduled)
		if want := c.clock.Add(2 * time.Hour); !e.ScheduledAt.Equal(want) || e.Trigger != ByRules {
			t.Fatalf("scheduled for %s by %s, want %s by the rules", e.ScheduledAt, e.Trigger, want)
		}
		if e := c.only(b.ID, StatusSkipped); e.Reason != NoAddress {
			t.Errorf("reason %q", e.Reason)
		}
		c.svc.SendDue(c.ctx)
		if got := c.mail(); len(got) != 0 {
			t.Fatalf("sent %d e-mails before their time", len(got))
		}

		c.clock = c.clock.Add(2 * time.Hour)
		c.svc.SendDue(c.ctx)
		c.svc.SendDue(c.ctx)
		got := c.mail()
		if len(got) != 1 {
			t.Fatalf("sent %d e-mails, want 1", len(got))
		}
		m := got[0]
		if m.To[0] != "ann@example.com" || m.Subject != "Your payslip for December 2026" || m.Data.Greeting != "Hello Ann," ||
			len(m.Data.Files) != 1 || len(m.Attachments) != 1 || m.Reference.Type != ReferenceType || m.Reference.ID != e.ID.String() {
			t.Errorf("e-mail = %+v", m)
		}
		if strings.Contains(m.Message, "{{") || strings.Contains(m.Message, "12,500") {
			t.Errorf("a placeholder or the amount is in the text: %s", m.Message)
		}
		c.only(a.ID, StatusSending)

		// The run is made again: a new payslip for the same month is not a second e-mail.
		again := c.slip(ann, "approved")
		c.svc.Approved(c.ctx, c.id, KindPayslip, again.ID)
		if rows := c.rows(again.ID); len(rows) != 0 {
			t.Errorf("the payslip of a rerun went out again: %v", rows)
		}
		// Unless somebody asks for it.
		if res := c.send(Order{Items: []Ref{slipRef(again)}}); res.Scheduled != 0 || res.Left[0].Reason != "Already sent" {
			t.Errorf("sent again without being told to: %+v", res)
		}
		if res := c.send(Order{Items: []Ref{slipRef(again)}, Again: true}); res.Scheduled != 1 {
			t.Errorf("not sent again when told to: %+v", res)
		}
	})

	t.Run("switched off, or only some papers", func(t *testing.T) {
		c := newCompany(t, orm)
		if _, err := c.svc.settings.SavePayEmails(c.ctx, c.id, []byte(`{"kinds":["exit_documents"]}`)); err != nil {
			t.Fatal(err)
		}
		p := c.slip(c.person("Ann", "ann@example.com"), "approved")
		c.svc.Approved(c.ctx, c.id, KindPayslip, p.ID)
		if rows := c.rows(p.ID); len(rows) != 0 {
			t.Errorf("scheduled %v", rows)
		}
	})

	t.Run("finance approves the payout first", func(t *testing.T) {
		c := newCompany(t, orm)
		a, b := c.slip(c.person("Ann", "ann@example.com"), "approved"), c.slip(c.person("Ben", "ben@example.com"), "approved")
		a.Update().SetBatchRef("run-1").ExecX(c.ctx)
		c.svc.Approved(c.ctx, c.id, KindPayslip, a.ID, b.ID)
		for ref, want := range map[string]int{"": 0, "run-2": 0, "run-1": 1} {
			if n, err := c.svc.ReleaseBatch(c.ctx, c.id, ref); err != nil || n != want {
				t.Errorf("batch %q released %d, %v, want %d", ref, n, err, want)
			}
		}
		c.svc.SendDue(c.ctx)
		c.only(a.ID, StatusSending)
		c.only(b.ID, StatusScheduled)
		if n, err := c.svc.SendNow(c.ctx, c.id, c.month.AddDate(0, 0, 14)); err != nil || n != 1 {
			t.Errorf("send now released %d, %v", n, err)
		}
		c.svc.SendDue(c.ctx)
		c.only(b.ID, StatusSending)
	})

	t.Run("two people press send at once", func(t *testing.T) {
		c := newCompany(t, orm)
		p := c.slip(c.person("Ann", "ann@example.com"), "approved")
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if _, err := c.svc.Send(c.ctx, c.id, Order{Items: []Ref{slipRef(p)}}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		c.only(p.ID, StatusScheduled)
		for range 3 {
			wg.Go(func() { c.svc.SendDue(c.ctx) })
		}
		wg.Wait()
		if n := len(c.mail()); n != 1 {
			t.Errorf("sent %d e-mails, want 1", n)
		}
	})

	t.Run("by hand, with own words, stopped and sent again", func(t *testing.T) {
		c := newCompany(t, orm)
		ann := c.person("Ann", "ann@example.com")
		p := c.slip(ann, "approved")
		pending := c.slip(c.person("Ben", "ben@example.com"), "pending")
		later := c.clock.Add(24 * time.Hour)
		res := c.send(Order{Items: []Ref{slipRef(p), slipRef(pending)}, Subject: "Pay of {{month}}", Message: "Dear {{first_name}}, see the file.", At: later})
		if res.Scheduled != 1 || len(res.Left) != 1 || res.Left[0].Reason != "The payroll is not approved yet" {
			t.Fatalf("result = %+v", res)
		}
		e := c.only(p.ID, StatusScheduled)
		if err := c.svc.Cancel(c.ctx, c.id, e.ID); err != nil {
			t.Fatal(err)
		}
		if err := c.svc.Cancel(c.ctx, c.id, e.ID); err == nil {
			t.Error("stopped twice")
		}
		if err := c.svc.Cancel(c.ctx, uuid.New(), e.ID); err == nil {
			t.Error("another company stopped it")
		}
		if res, err := c.svc.Resend(c.ctx, c.id, e.ID, uuid.Nil); err != nil || res.Scheduled != 1 {
			t.Fatalf("send again = %+v, %v", res, err)
		}
		c.svc.SendDue(c.ctx)
		got := c.mail()
		if len(got) != 1 || got[0].Subject != "Pay of December 2026" || got[0].Message != "Dear Ann, see the file." {
			t.Errorf("sent %+v", got)
		}
		if _, err := c.svc.Resend(c.ctx, uuid.New(), e.ID, uuid.Nil); !ent.IsNotFound(err) {
			t.Errorf("another company sends it again: %v", err)
		}
	})

	t.Run("taken back before it went out", func(t *testing.T) {
		c := newCompany(t, orm)
		p, q := c.slip(c.person("Ann", "ann@example.com"), "approved"), c.slip(c.person("Ben", "ben@example.com"), "approved")
		c.svc.Approved(c.ctx, c.id, KindPayslip, p.ID, q.ID)
		p.Update().SetApprovalStatus("pending").ExecX(c.ctx)
		q.Update().SetDeleteStatus(true).ExecX(c.ctx)
		c.clock = c.clock.Add(3 * time.Hour)
		c.svc.SendDue(c.ctx)
		c.only(p.ID, StatusCancelled)
		c.only(q.ID, StatusCancelled)
		if n := len(c.mail()); n != 0 {
			t.Errorf("sent %d e-mails", n)
		}
	})

	t.Run("files that cannot be made", func(t *testing.T) {
		c := newCompany(t, orm)
		p := c.slip(c.person("Ann", "ann@example.com"), "approved")
		c.files.err = refuse.Because("the start date is missing")
		c.send(Order{Items: []Ref{slipRef(p)}})
		c.svc.SendDue(c.ctx)
		if e := c.only(p.ID, StatusFailed); e.Reason != "the start date is missing" || e.Attempts != 1 {
			t.Errorf("reason %q after %d attempts", e.Reason, e.Attempts)
		}

		q := c.slip(c.person("Ben", "ben@example.com"), "approved")
		c.files.err = errors.New("storage is away")
		c.send(Order{Items: []Ref{slipRef(q)}})
		for range maxAttempts + 2 {
			c.svc.SendDue(c.ctx)
			c.clock = c.clock.Add(time.Hour)
		}
		if e := c.only(q.ID, StatusFailed); e.Attempts != maxAttempts || strings.Contains(e.Reason, "storage") {
			t.Errorf("reason %q after %d attempts", e.Reason, e.Attempts)
		}

		r := c.slip(c.person("Cam", "cam@example.com"), "approved")
		c.files.err, c.files.size = nil, maxFiles+1
		c.send(Order{Items: []Ref{slipRef(r)}})
		c.svc.SendDue(c.ctx)
		c.only(r.ID, StatusFailed)
		if n := len(c.mail()); n != 0 {
			t.Errorf("sent %d e-mails", n)
		}
	})

	t.Run("what the mail service reports", func(t *testing.T) {
		c := newCompany(t, orm)
		p := c.slip(c.person("Ann", "ann@example.com"), "approved")
		c.send(Order{Items: []Ref{slipRef(p)}})
		id := c.only(p.ID, StatusScheduled).ID
		report := func(tenant uuid.UUID, status, reason string) {
			t.Helper()
			if err := c.svc.Delivered(c.ctx, tenant, id.String(), status, reason); err != nil {
				t.Fatal(err)
			}
		}
		c.svc.SendDue(c.ctx)
		report(uuid.New(), StatusSent, "")
		c.only(p.ID, StatusSending)
		report(c.id, "queued", "")
		c.only(p.ID, StatusSending)
		report(c.id, StatusSent, "")
		if e := c.only(p.ID, StatusSent); e.SentAt == nil {
			t.Error("no time of sending")
		}
		report(c.id, StatusBounced, "mailbox full")
		report(c.id, StatusSent, "")
		if e := c.only(p.ID, StatusBounced); e.Reason != "mailbox full" {
			t.Errorf("reason %q", e.Reason)
		}
		if err := c.svc.Delivered(c.ctx, c.id, "not-an-id", StatusSent, ""); err != nil {
			t.Errorf("a report on something else: %v", err)
		}

		// Nobody ever answers: it is closed after a day, and not sent again.
		q := c.slip(c.person("Ben", "ben@example.com"), "approved")
		c.send(Order{Items: []Ref{slipRef(q)}})
		c.svc.SendDue(c.ctx)
		c.clock = time.Now().UTC().Add(silentAfter + time.Hour)
		c.svc.giveUpSilent(c.ctx)
		c.only(q.ID, StatusFailed)
	})

	t.Run("everybody who was paid is listed", func(t *testing.T) {
		c := newCompany(t, orm)
		ann, leaver, adviser := c.person("Ann", "ann@example.com"), c.person("Lee", "lee@example.com"), c.person("Vic", "vic@example.com")
		c.slip(ann, "approved")
		final := c.slip(leaver, "approved")
		last := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
		left := c.orm.EmployeeExit.Create().SetTenantID(c.id).SetEmployeeID(leaver.ID).SetKind("resignation").SetLastWorkingDay(last).
			SetFinalPayslipID(final.ID).SetStatus(employeeexit.StatusClosed).SaveX(c.ctx)
		c.orm.ConsultantVoucher.Create().SetTenantID(c.id).SetEmployeeID(adviser.ID).SetDocNumber("PV-1").SetPeriod(c.month).
			SetGrossAmount(decimal.NewFromInt(5000)).SetNetAmount(decimal.NewFromInt(4750)).SetStatus(consultantvoucher.StatusApproved).SaveX(c.ctx)
		work := c.orm.CasualPayment.Create().SetTenantID(c.id).SetWorkerName("Pat Painter").SetTaskDescription("Painting the store").
			SetSettlementMode(casualpayment.SettlementModeDirectPayout).SetPayrollMonth(c.month).
			SetAmount(decimal.NewFromInt(3500)).SetStatus(casualpayment.StatusApproved).SaveX(c.ctx)

		list := func(kind string) map[string]Recipient {
			t.Helper()
			rows, err := c.svc.Recipients(c.ctx, c.id, c.month, kind, people.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]Recipient{}
			for _, r := range rows {
				out[r.Kind+" "+r.Name] = r
			}
			return out
		}
		all := list("")
		for _, want := range []string{"payslip Ann Doe", "final_payslip Lee Doe", "exit_documents Lee Doe", "consultant_voucher Vic Doe", "casual_payment Pat Painter"} {
			if _, ok := all[want]; !ok {
				t.Errorf("%q is missing in %v", want, all)
			}
		}
		if len(all) != 5 || len(list(KindFinal)) != 1 || len(list(KindPayslip)) != 1 {
			t.Errorf("%d papers in all, %d final, %d payslips", len(all), len(list(KindFinal)), len(list(KindPayslip)))
		}

		// A worker without a staff record gets an address of their own.
		ref := Ref{Kind: KindCasual, ID: work.ID}
		if err := c.svc.SetAddress(c.ctx, c.id, ref, "not an address"); err == nil {
			t.Error("an address that is none was kept")
		}
		if err := c.svc.SetAddress(c.ctx, c.id, ref, "pat@example.com"); err != nil {
			t.Fatal(err)
		}
		if err := c.svc.SetAddress(c.ctx, c.id, Ref{Kind: KindExit, ID: left.ID}, "lee.new@example.com"); err != nil {
			t.Fatal(err)
		}
		if n, err := c.svc.HandOver(c.ctx, c.id, []Ref{{Kind: KindFinal, ID: final.ID}}, uuid.Nil); err != nil || n != 1 {
			t.Errorf("handed over %d, %v", n, err)
		}
		c.svc.Approved(c.ctx, c.id, KindPayslip, final.ID) // handed over: not by e-mail as well
		c.send(Order{Items: []Ref{ref, {Kind: KindExit, ID: left.ID}}})
		c.svc.SendDue(c.ctx)
		subjects := map[string]string{}
		for _, m := range c.mail() {
			subjects[m.To[0]] = m.Subject
		}
		if len(subjects) != 2 || subjects["pat@example.com"] != "Payment for your work: Painting the store" || subjects["lee.new@example.com"] != "Your documents from Acme Ltd" {
			t.Errorf("sent %v", subjects)
		}
		all = list("")
		if l := all["final_payslip Lee Doe"].Last; l == nil || l.Status != StatusHandedOver {
			t.Errorf("last e-mail of the final payslip = %+v", l)
		}
		if l := all["casual_payment Pat Painter"].Last; l == nil || l.Status != StatusSending {
			t.Errorf("last e-mail of the painter = %+v", l)
		}
		if l := all["payslip Ann Doe"].Last; l != nil {
			t.Errorf("Ann got %+v", l)
		}

		// The history of the same month.
		rows, total, counts, err := c.svc.History(c.ctx, c.id, HistoryFilter{Month: &c.month, Limit: 2})
		if err != nil || total != 3 || len(rows) != 2 || counts[StatusSending] != 2 || counts[StatusHandedOver] != 1 || counts[StatusSent] != 0 {
			t.Fatalf("history = %d of %d, %v, %v", len(rows), total, counts, err)
		}
		rows, total, counts, err = c.svc.History(c.ctx, c.id, HistoryFilter{Status: StatusSending, Search: "painting", Limit: 10})
		if err != nil || total != 1 || len(rows) != 1 || rows[0].Name != "Pat Painter" || counts[StatusSending] != 1 {
			t.Errorf("search = %+v of %d, %v, %v", rows, total, counts, err)
		}
		rows, _, _, err = c.svc.History(c.ctx, c.id, HistoryFilter{People: people.Filter{EmployeeID: &leaver.ID}, Limit: 10})
		if err != nil || len(rows) != 2 || rows[0].Number != "ACME/Lee" {
			t.Errorf("history of one person = %+v, %v", rows, err)
		}
		if rows, _, _, err := c.svc.History(c.ctx, uuid.New(), HistoryFilter{Limit: 10}); err != nil || len(rows) != 0 {
			t.Errorf("another company sees %v, %v", rows, err)
		}
	})

	t.Run("orders that cannot be meant", func(t *testing.T) {
		c := newCompany(t, orm)
		p := c.slip(c.person("Ann", "ann@example.com"), "approved")
		for name, o := range map[string]Order{
			"nobody":           {},
			"a second header":  {Items: []Ref{slipRef(p)}, Subject: "Pay\r\nBcc: all@example.com"},
			"next year":        {Items: []Ref{slipRef(p)}, At: c.clock.AddDate(1, 0, 0)},
			"an unknown paper": {Items: []Ref{{Kind: KindPayslip, ID: uuid.New()}}},
			"a book":           {Items: []Ref{slipRef(p)}, Message: strings.Repeat("a", 5001)},
		} {
			var refused *refuse.Error
			if _, err := c.svc.Send(c.ctx, c.id, o); !errors.As(err, &refused) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := c.svc.Send(c.ctx, uuid.New(), Order{Items: []Ref{slipRef(p)}}); err == nil {
			t.Error("another company sent it")
		}
	})
}

// The words depend on how somebody works for the company.
func TestWrite(t *testing.T) {
	set := payrollsettings.DefaultPayEmails()
	today := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	seen := map[string]string{}
	for _, c := range []struct{ kind, employment, want string }{
		{KindPayslip, "permanent", set.Regular.Message},
		{KindPayslip, "Casual", set.Casual.Message},
		{KindPayslip, "internship", set.Intern.Message},
		{KindFinal, "casual", set.FinalPay.Message},
		{KindVoucher, "", set.Consultant.Message},
		{KindCasual, "", set.CasualWork.Message},
		{KindExit, "permanent", set.ExitPapers.Message},
	} {
		it := sample(c.kind, c.employment, today)
		if got := TextFor(set, it).Message; got != c.want {
			t.Errorf("%s %s takes the text %q", c.kind, c.employment, got)
		}
		w := write(set, "Acme Ltd", it, "", "")
		if all := w.Subject + w.Message + w.Letter.Greeting; strings.Contains(all, "{{") || strings.Contains(all, "<") {
			t.Errorf("%s: %s", c.kind, all)
		}
		if other := seen[w.Message]; other != "" {
			t.Errorf("%s reads the same as %s", c.kind, other)
		}
		seen[w.Message] = c.kind + " " + c.employment
	}

	it := sample(KindFinal, "", today)
	it.Amount = decimal.RequireFromString("10879.07")
	w := write(set, "Acme Ltd", it, "", "")
	if !strings.Contains(w.Message, "24 December 2026") || w.Subject != "Your final payslip from Acme Ltd" {
		t.Errorf("final payslip = %+v", w)
	}
	amount := func(w Written) (out string) {
		for _, f := range w.Letter.Facts {
			if strings.HasPrefix(f.Label, "Amount") {
				out = f.Value
			}
		}
		return out
	}
	if got := amount(w); got != "" {
		t.Errorf("the amount %s is in the text without the company asking for it", got)
	}
	set.ShowAmount = true
	if got := amount(write(set, "Acme Ltd", it, "", "")); got != "KES 10,879.07" {
		t.Errorf("amount = %q", got)
	}
}
