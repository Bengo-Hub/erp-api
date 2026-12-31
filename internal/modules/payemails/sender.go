package payemails

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payemail"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

const (
	tickEvery   = time.Minute
	leaseFor    = 10 * time.Minute // after that another pod may take an e-mail this one started
	maxAttempts = 5
	// maxFiles is what fits into one event once it is written as text: NATS takes 1 MB.
	maxFiles = 650 << 10
	// silentAfter is how long an e-mail may stay handed over without an answer.
	silentAfter = 24 * time.Hour
)

// Start sends what is due every minute, and at once after Wake, until ctx ends. Every pod may run it.
func (s *Service) Start(ctx context.Context) {
	go func() {
		tick := time.NewTicker(tickEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.giveUpSilent(ctx)
			case <-s.wake:
			}
			s.SendDue(ctx)
		}
	}()
}

// Wake makes the sender look now instead of at the next minute.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// SendDue sends every e-mail whose time has come, one after the other, and returns how many it took.
func (s *Service) SendDue(ctx context.Context) int {
	n := 0
	for ctx.Err() == nil {
		e, err := s.claim(ctx)
		if err != nil {
			s.log.Error("take the next e-mail", zap.Error(err))
			return n
		}
		if e == nil {
			return n
		}
		s.deliver(ctx, e)
		n++
	}
	return n
}

// claim takes the e-mail that waited longest. It moves the row's time ahead, so nobody else takes it and
// it comes up again by itself if this pod stops halfway. The returned row has the time it was meant for.
func (s *Service) claim(ctx context.Context) (*ent.PayEmail, error) {
	var out *ent.PayEmail
	err := inTx(ctx, s.orm, func(tx *ent.Tx) error {
		now := s.now()
		e, err := tx.PayEmail.Query().Where(payemail.Status(StatusScheduled), payemail.ScheduledAtLTE(now)).
			Order(ent.Asc(payemail.FieldScheduledAt)).ForUpdate(entsql.WithLockAction(entsql.SkipLocked)).First(ctx)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.PayEmail.UpdateOneID(e.ID).AddAttempts(1).SetScheduledAt(now.Add(leaseFor)).Exec(ctx); err != nil {
			return err
		}
		e.Attempts++
		out = e
		return nil
	})
	return out, err
}

// ended closes an e-mail for a reason that is no fault.
type ended struct{ status, reason string }

func (e *ended) Error() string { return e.reason }

func (s *Service) deliver(ctx context.Context, e *ent.PayEmail) {
	err := s.hand(ctx, e)
	if err == nil {
		return
	}
	var end *ended
	var refused *refuse.Error
	up := s.orm.PayEmail.Update().Where(payemail.ID(e.ID), payemail.Status(StatusScheduled))
	log := s.log.With(zap.Stringer("id", e.ID), zap.Stringer("tenant_id", e.TenantID), zap.String("kind", e.Kind), zap.Int("attempt", e.Attempts))
	switch {
	case errors.As(err, &end):
		up = up.SetStatus(end.status).SetReason(end.reason).SetScheduledAt(e.ScheduledAt)
	case errors.As(err, &refused):
		up = up.SetStatus(StatusFailed).SetReason(refused.Message).SetScheduledAt(e.ScheduledAt)
	case e.Attempts >= maxAttempts:
		log.Error("e-mail given up", zap.Error(err))
		up = up.SetStatus(StatusFailed).SetReason("The files could not be made. Send it again later, or ask support").SetScheduledAt(e.ScheduledAt)
	default:
		wait := time.Minute << e.Attempts
		log.Warn("e-mail not sent, trying again later", zap.Duration("in", wait), zap.Error(err))
		up = up.SetScheduledAt(s.now().Add(wait))
	}
	if err := up.Exec(ctx); err != nil {
		log.Error("keep the state of an e-mail", zap.Error(err))
	}
}

// hand gives an e-mail to notifications-api. The paper is looked up again first: it may have been taken
// back, and the person may have a new address since.
func (s *Service) hand(ctx context.Context, e *ent.PayEmail) error {
	items, err := s.named(ctx, e.TenantID, []Ref{{Kind: e.Kind, ID: e.ObjectID}})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return &ended{StatusCancelled, "It was removed before the email went out"}
	}
	it := items[0]
	if !it.Ready {
		return &ended{StatusCancelled, it.NotReady}
	}
	if it.Email == "" {
		return &ended{StatusSkipped, NoAddress}
	}
	set, err := s.settings.PayEmails(ctx, e.TenantID)
	if err != nil {
		return err
	}
	files, err := s.files.Files(ctx, e.TenantID, it)
	if err != nil {
		return err
	}
	w := write(set.Value, s.company(ctx, e.TenantID), it, e.Subject, e.Message)
	req := events.EmailRequest{To: []string{it.Email}, Subject: w.Subject, Body: w.Message, Letter: &w.Letter,
		About: &events.Reference{Type: ReferenceType, ID: e.ID.String()}}
	size := 0
	for _, f := range files {
		size += len(f.Body)
		w.Letter.Files = append(w.Letter.Files, f.Title)
		req.Attachments = append(req.Attachments, events.EmailAttachment{Filename: f.Name, ContentType: f.Mime,
			ContentB64: base64.StdEncoding.EncodeToString(f.Body)})
	}
	if size > maxFiles {
		return refuse.Because("the files are too large for an email (%d KB)", size>>10)
	}
	return inTx(ctx, s.orm, func(tx *ent.Tx) error {
		n, err := tx.PayEmail.Update().Where(payemail.ID(e.ID), payemail.Status(StatusScheduled), payemail.Attempts(e.Attempts)).
			SetStatus(StatusSending).SetKind(it.Kind).SetRecipientName(it.Name).SetEmail(it.Email).SetSubject(w.Subject).
			SetScheduledAt(e.ScheduledAt).ClearReason().Save(ctx)
		if err != nil {
			return fmt.Errorf("pay emails: hand over: %w", err)
		}
		if n == 0 {
			return nil // stopped while the files were being made
		}
		return events.NewNotifications(events.NewPublisher(tx.Client(), s.source)).RequestEmail(ctx, e.TenantID, e.ID.String(), req)
	})
}

// giveUpSilent closes e-mails notifications-api never reported on. They may have arrived, so nothing is
// sent again by itself.
func (s *Service) giveUpSilent(ctx context.Context) {
	n, err := s.orm.PayEmail.Update().Where(payemail.Status(StatusSending), payemail.UpdatedAtLT(s.now().Add(-silentAfter))).
		SetStatus(StatusFailed).SetReason("The mail service never confirmed it. Ask the person before you send it again").Save(ctx)
	if err != nil {
		s.log.Error("close e-mails without an answer", zap.Error(err))
	} else if n > 0 {
		s.log.Warn("e-mails without an answer from the mail service", zap.Int("count", n))
	}
}

// Delivered is the report of notifications-api on one of these e-mails.
func (s *Service) Delivered(ctx context.Context, tenantID uuid.UUID, reference, status, reason string) error {
	id, err := uuid.Parse(reference)
	if err != nil {
		return nil // not one of ours
	}
	return s.Outcome(ctx, tenantID, id, status, reason)
}
