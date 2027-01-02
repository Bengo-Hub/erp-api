package payemails

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/consultantvoucher"
	"github.com/Bengo-Hub/erp-api/internal/ent/payemail"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// What became of an e-mail.
const (
	StatusScheduled  = "scheduled"   // waits for its time
	StatusSending    = "sending"     // handed to notifications-api
	StatusSent       = "sent"        // the mail server took it
	StatusFailed     = "failed"      //
	StatusSkipped    = "skipped"     // nowhere to send it
	StatusBounced    = "bounced"     // refused by the recipient's mail server afterwards
	StatusCancelled  = "cancelled"   //
	StatusHandedOver = "handed_over" // given to the person another way
)

// Statuses are all of them, in the order the screens show them.
var Statuses = []string{StatusScheduled, StatusSending, StatusSent, StatusFailed, StatusBounced, StatusSkipped, StatusCancelled, StatusHandedOver}

// live are the statuses after which a paper does not go out a second time by itself.
var live = []string{StatusScheduled, StatusSending, StatusSent, StatusHandedOver}

// Who asked for an e-mail.
const (
	ByHand  = "manual"
	ByRules = "automatic"
)

// NoAddress is why an e-mail to somebody without an address was not sent.
const NoAddress = "No email address on record"

// ReferenceType is what an e-mail calls itself towards notifications-api.
const ReferenceType = "pay_email"

// Staff knows who the employees are and where their letters go.
type Staff interface {
	People(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]employees.Person, error)
	Addresses(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]string, error)
	NamesByUser(ctx context.Context, tenantID uuid.UUID, users ...uuid.UUID) (map[uuid.UUID]string, error)
	Update(ctx context.Context, tenantID, id uuid.UUID, in employees.UpdateInput) (*ent.Employee, error)
}

// File is one attachment. Title names it for the reader of the e-mail.
type File struct {
	Name, Mime, Title string
	Body              []byte
}

// Files makes the attachments of an item. A *refuse.Error says in plain words what is missing.
type Files interface {
	Files(ctx context.Context, tenantID uuid.UUID, it Item) ([]File, error)
}

// Service schedules and sends the e-mails about pay.
type Service struct {
	orm      *ent.Client
	log      *zap.Logger
	staff    Staff
	settings *payrollsettings.Service
	cards    *taxcards.Service
	files    Files
	source   string // the outbox source, "erp"
	wake     chan struct{}
	now      func() time.Time
}

func NewService(orm *ent.Client, log *zap.Logger, staff Staff, settings *payrollsettings.Service, files Files, source string) *Service {
	s := &Service{orm: orm, log: log.Named("pay_emails"), staff: staff, settings: settings, files: files, source: source,
		wake: make(chan struct{}, 1), now: func() time.Time { return time.Now().UTC() }}
	s.cards = taxcards.NewService(orm, settings).WithClock(func() time.Time { return s.now() })
	return s
}

// WithEmployerPIN holds tax cards back while the company's own tax PIN is not known.
func (s *Service) WithEmployerPIN(pin func(ctx context.Context, tenantID uuid.UUID) (string, error)) *Service {
	s.cards.WithEmployerPIN(pin)
	return s
}

// Ref names one paper.
type Ref struct {
	Kind string    `json:"kind"`
	ID   uuid.UUID `json:"id"`
}

// Order is one sending somebody asked for.
type Order struct {
	Items   []Ref
	Subject string // blank takes the company's wording, as does a blank Message
	Message string
	At      time.Time // zero sends now
	Again   bool      // also to people who already got theirs
	By      uuid.UUID
}

// Left is a paper that was not scheduled, and why.
type Left struct {
	Ref
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Result says what an order led to.
type Result struct {
	Scheduled int    `json:"scheduled"`
	Left      []Left `json:"left"`
}

// Send schedules the papers named in an order.
func (s *Service) Send(ctx context.Context, tenantID uuid.UUID, o Order) (Result, error) {
	if len(o.Items) == 0 {
		return Result{}, refuse.Because("choose at least one person")
	}
	if len(o.Subject) > 200 || strings.ContainsAny(o.Subject, "\r\n") {
		return Result{}, refuse.Because("a subject is one line of at most 200 characters")
	}
	if len(o.Message) > 5000 {
		return Result{}, refuse.Because("a message can have 5,000 characters")
	}
	now := s.now()
	if o.At.IsZero() || o.At.Before(now) {
		o.At = now
	}
	if o.At.After(now.AddDate(0, 3, 0)) {
		return Result{}, refuse.Because("an email can be scheduled at most three months ahead")
	}
	items, err := s.named(ctx, tenantID, o.Items)
	if err != nil {
		return Result{}, err
	}
	if len(items) == 0 {
		return Result{}, refuse.Because("none of the chosen papers exists any more; reload the page")
	}
	return s.schedule(ctx, tenantID, items, plan{at: o.At, trigger: ByHand, subject: strings.TrimSpace(o.Subject),
		message: strings.TrimSpace(o.Message), again: o.Again, by: o.By})
}

// Approved schedules the papers of a kind that were just approved, when the company has them sent by
// themselves. It never fails the approval: what goes wrong is logged, and somebody can still send them.
func (s *Service) Approved(ctx context.Context, tenantID uuid.UUID, kind string, ids ...uuid.UUID) {
	if s == nil || len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	set, err := s.settings.PayEmails(ctx, tenantID)
	if err != nil {
		s.log.Error("pay e-mail settings", zap.Stringer("tenant_id", tenantID), zap.Error(err))
		return
	}
	refs := make([]Ref, len(ids))
	for i, id := range ids {
		refs[i] = Ref{Kind: kind, ID: id}
	}
	items, err := s.named(ctx, tenantID, refs)
	if err != nil {
		s.log.Error("papers of an approval", zap.Stringer("tenant_id", tenantID), zap.String("kind", kind), zap.Error(err))
		return
	}
	due := items[:0]
	for _, it := range items {
		if set.Value.SendsAlone(it.Kind) {
			due = append(due, it)
		}
	}
	if len(due) == 0 {
		return
	}
	at := s.now().Add(time.Duration(set.Value.DelayMinutes) * time.Minute)
	res, err := s.schedule(ctx, tenantID, due, plan{at: at, trigger: ByRules})
	if err != nil {
		s.log.Error("schedule e-mails of an approval", zap.Stringer("tenant_id", tenantID), zap.String("kind", kind), zap.Error(err))
		return
	}
	s.log.Info("e-mails of an approval scheduled", zap.Stringer("tenant_id", tenantID), zap.String("kind", kind),
		zap.Int("scheduled", res.Scheduled), zap.Int("left", len(res.Left)), zap.Time("at", at))
}

type plan struct {
	at               time.Time
	trigger          string
	subject, message string
	again            bool
	by               uuid.UUID
}

// schedule writes one row per item. The company's lock makes two people who press send at the same time,
// or a person and an approval, see each other's rows.
func (s *Service) schedule(ctx context.Context, tenantID uuid.UUID, items []Item, p plan) (Result, error) {
	res := Result{Left: []Left{}}
	leave := func(it Item, why string) {
		res.Left = append(res.Left, Left{Ref: Ref{Kind: it.Kind, ID: it.ID}, Name: it.Name, Reason: why})
	}
	err := s.locked(ctx, tenantID, func(tx *ent.Tx) error {
		before, err := s.latest(ctx, tx.Client(), tenantID, items, payemail.StatusIn(live...))
		if err != nil {
			return err
		}
		for _, it := range items {
			old := before[it.key()]
			switch {
			case !it.Ready:
				leave(it, it.NotReady)
				continue
			case old != nil && p.trigger == ByRules && !p.again:
				leave(it, already(old))
				continue
			case old != nil && old.Status == StatusScheduled:
				// Somebody sends what was waiting: it takes the new time and words.
				up := tx.PayEmail.UpdateOneID(old.ID).SetKind(it.Kind).SetObjectID(it.ID).SetScheduledAt(p.at).
					SetTrigger(p.trigger).SetSubject(p.subject).SetMessage(p.message)
				if p.by != uuid.Nil {
					up = up.SetCreatedBy(p.by)
				}
				if err := up.Exec(ctx); err != nil {
					return fmt.Errorf("pay emails: reschedule: %w", err)
				}
				res.Scheduled++
				continue
			case old != nil && !p.again:
				leave(it, already(old))
				continue
			}
			c := s.row(tx, tenantID, it, p.by).SetTrigger(p.trigger).SetScheduledAt(p.at).SetSubject(p.subject).SetMessage(p.message)
			if it.Email == "" {
				c = c.SetStatus(StatusSkipped).SetReason(NoAddress)
				leave(it, NoAddress)
			} else {
				res.Scheduled++
			}
			if err := c.Exec(ctx); err != nil {
				return fmt.Errorf("pay emails: schedule: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	if !p.at.After(s.now()) {
		s.Wake()
	}
	return res, nil
}

func (s *Service) row(tx *ent.Tx, tenantID uuid.UUID, it Item, by uuid.UUID) *ent.PayEmailCreate {
	c := tx.PayEmail.Create().SetTenantID(tenantID).SetKind(it.Kind).SetObjectID(it.ID).SetNillableEmployeeID(it.EmployeeID).
		SetPeriod(it.Month).SetRecipientName(it.Name).SetEmail(it.Email)
	if by != uuid.Nil {
		c = c.SetCreatedBy(by)
	}
	return c
}

func already(e *ent.PayEmail) string {
	switch e.Status {
	case StatusScheduled:
		return "Already scheduled"
	case StatusHandedOver:
		return "Marked as handed over"
	}
	return "Already sent"
}

// key is the same for two papers of which a person needs only one: a payslip that was made again for the
// same month is not a second payslip.
func key(kind string, id uuid.UUID, employee *uuid.UUID, month time.Time) string {
	if employee != nil && (kind == KindPayslip || kind == KindFinal) {
		return KindPayslip + "/" + employee.String() + "/" + month.UTC().Format("2006-01")
	}
	return kind + "/" + id.String()
}

func (it Item) key() string { return key(it.Kind, it.ID, it.EmployeeID, it.Month) }

// latest is the newest row of each item, among those that pass the conditions.
func (s *Service) latest(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, items []Item, where ...predicate.PayEmail) (map[string]*ent.PayEmail, error) {
	var ids, staff []uuid.UUID
	wanted := map[string]bool{}
	for _, it := range items {
		ids = append(ids, it.ID)
		if it.EmployeeID != nil {
			staff = append(staff, *it.EmployeeID)
		}
		wanted[it.key()] = true
	}
	rows, err := orm.PayEmail.Query().Where(payemail.TenantID(tenantID), payemail.Or(payemail.ObjectIDIn(ids...),
		payemail.And(payemail.KindIn(KindPayslip, KindFinal), payemail.EmployeeIDIn(staff...)))).
		Where(where...).Order(ent.Asc(payemail.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("pay emails: earlier e-mails: %w", err)
	}
	out := map[string]*ent.PayEmail{}
	for _, r := range rows {
		if k := key(r.Kind, r.ObjectID, r.EmployeeID, r.Period); wanted[k] {
			out[k] = r
		}
	}
	return out, nil
}

// SendNow lets the waiting e-mails of a month go at once.
func (s *Service) SendNow(ctx context.Context, tenantID uuid.UUID, month time.Time) (int, error) {
	return s.release(ctx, payemail.TenantID(tenantID), payemail.Period(firstOfMonth(month)), payemail.KindNotIn(yearly...))
}

// ReleaseBatch lets the waiting automatic e-mails of a payroll go: finance has approved its payout. It
// returns how many it released.
func (s *Service) ReleaseBatch(ctx context.Context, tenantID uuid.UUID, batchRef string) (int, error) {
	if batchRef == "" {
		return 0, nil
	}
	set, err := s.settings.PayEmails(ctx, tenantID)
	if err != nil || !set.Value.OnFinanceApproval {
		return 0, err
	}
	ids, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.BatchRef(batchRef), payslip.DeleteStatus(false)).IDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("pay emails: payslips of a payout: %w", err)
	}
	return s.release(ctx, payemail.TenantID(tenantID), payemail.Trigger(ByRules), payemail.KindIn(KindPayslip, KindFinal), payemail.ObjectIDIn(ids...))
}

func (s *Service) release(ctx context.Context, where ...predicate.PayEmail) (int, error) {
	now := s.now()
	n, err := s.orm.PayEmail.Update().Where(append(where, payemail.Status(StatusScheduled), payemail.ScheduledAtGT(now))...).SetScheduledAt(now).Save(ctx)
	if err != nil {
		return 0, fmt.Errorf("pay emails: send now: %w", err)
	}
	s.Wake()
	return n, nil
}

// Cancel stops an e-mail that still waits.
func (s *Service) Cancel(ctx context.Context, tenantID, id uuid.UUID) error {
	n, err := s.orm.PayEmail.Update().Where(payemail.TenantID(tenantID), payemail.ID(id), payemail.Status(StatusScheduled)).
		SetStatus(StatusCancelled).SetReason("Stopped by hand").Save(ctx)
	if err != nil {
		return fmt.Errorf("pay emails: cancel: %w", err)
	}
	if n == 0 {
		return refuse.Because("this email is not waiting any more")
	}
	return nil
}

// Resend sends the paper of an earlier e-mail again, with the same words.
func (s *Service) Resend(ctx context.Context, tenantID, id, by uuid.UUID) (Result, error) {
	old, err := s.orm.PayEmail.Query().Where(payemail.TenantID(tenantID), payemail.ID(id)).Only(ctx)
	if err != nil {
		return Result{}, err
	}
	return s.Send(ctx, tenantID, Order{Items: []Ref{{Kind: old.Kind, ID: old.ObjectID}}, Subject: old.Subject, Message: old.Message, Again: true, By: by})
}

// HandOver records that people got their paper another way, so it does not go out by itself any more.
func (s *Service) HandOver(ctx context.Context, tenantID uuid.UUID, refs []Ref, by uuid.UUID) (int, error) {
	items, err := s.named(ctx, tenantID, refs)
	if err != nil {
		return 0, err
	}
	n := 0
	err = s.locked(ctx, tenantID, func(tx *ent.Tx) error {
		before, err := s.latest(ctx, tx.Client(), tenantID, items, payemail.StatusIn(live...))
		if err != nil {
			return err
		}
		for _, it := range items {
			old := before[it.key()]
			switch {
			case old == nil:
				err = s.row(tx, tenantID, it, by).SetStatus(StatusHandedOver).Exec(ctx)
			case old.Status == StatusScheduled:
				up := tx.PayEmail.UpdateOneID(old.ID).SetStatus(StatusHandedOver)
				if by != uuid.Nil {
					up = up.SetCreatedBy(by)
				}
				err = up.Exec(ctx)
			default:
				continue
			}
			if err != nil {
				return fmt.Errorf("pay emails: hand over: %w", err)
			}
			n++
		}
		return nil
	})
	return n, err
}

// SetAddress keeps where the letters of the person behind a paper go.
func (s *Service) SetAddress(ctx context.Context, tenantID uuid.UUID, ref Ref, address string) error {
	address = strings.TrimSpace(address)
	if address != "" && !validAddress(address) {
		return refuse.Because("%q is not an email address", address)
	}
	items, err := s.named(ctx, tenantID, []Ref{ref})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return refuse.Because("this paper does not exist any more; reload the page")
	}
	if emp := items[0].EmployeeID; emp != nil {
		_, err := s.staff.Update(ctx, tenantID, *emp, employees.UpdateInput{Email: &address})
		return err
	}
	row, err := s.orm.CasualPayment.Query().Where(casualpayment.TenantID(tenantID), casualpayment.ID(ref.ID)).Only(ctx)
	if err != nil {
		return err
	}
	meta := map[string]any{}
	for k, v := range row.Metadata {
		meta[k] = v
	}
	if address == "" {
		delete(meta, MetaWorkerEmail)
	} else {
		meta[MetaWorkerEmail] = address
	}
	return row.Update().SetMetadata(meta).Exec(ctx)
}

// Outcome keeps what notifications-api reports about an e-mail. A bounce comes after the mail server
// had taken it, so nothing later turns it back into sent.
func (s *Service) Outcome(ctx context.Context, tenantID, id uuid.UUID, status, reason string) error {
	from := []string{StatusSending}
	up := s.orm.PayEmail.Update().SetStatus(status)
	switch status {
	case StatusSent:
		up = up.SetSentAt(s.now()).ClearReason()
	case StatusFailed, StatusSkipped:
		up = up.SetReason(shorten(reason))
	case StatusBounced:
		from = append(from, StatusSent)
		up = up.SetReason(shorten(reason))
	default:
		return nil
	}
	n, err := up.Where(payemail.TenantID(tenantID), payemail.ID(id), payemail.StatusIn(from...)).Save(ctx)
	if err != nil {
		return fmt.Errorf("pay emails: outcome: %w", err)
	}
	if n == 0 || status != StatusSent {
		return nil
	}
	e, err := s.orm.PayEmail.Get(ctx, id)
	if err != nil || e.Kind != KindVoucher {
		return err
	}
	return s.orm.ConsultantVoucher.Update().Where(consultantvoucher.TenantID(tenantID), consultantvoucher.ID(e.ObjectID)).
		SetEmailStatus("Sent").Exec(ctx)
}

func shorten(s string) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	if r := []rune(s); len(r) > 300 {
		return string(r[:300])
	}
	return s
}

// locked runs fn in a transaction that is alone on the company's e-mails.
func (s *Service) locked(ctx context.Context, tenantID uuid.UUID, fn func(tx *ent.Tx) error) error {
	return inTx(ctx, s.orm, func(tx *ent.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "pay_emails:"+tenantID.String()); err != nil {
			return fmt.Errorf("pay emails: lock: %w", err)
		}
		return fn(tx)
	})
}

func inTx(ctx context.Context, orm *ent.Client, fn func(tx *ent.Tx) error) error {
	tx, err := orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("pay emails: begin: %w", err)
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("pay emails: commit: %w", err)
	}
	return nil
}
