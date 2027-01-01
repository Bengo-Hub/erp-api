package payemails

import (
	"context"
	"fmt"
	"slices"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payemail"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// Entry is one e-mail as the history shows it.
type Entry struct {
	ID          uuid.UUID  `json:"id"`
	Kind        string     `json:"kind"`
	ObjectID    uuid.UUID  `json:"object_id"`
	EmployeeID  *uuid.UUID `json:"employee_id,omitempty"`
	Period      string     `json:"payment_period"` // "2026-12", or "2026" for a tax card
	Name        string     `json:"name"`
	Number      string     `json:"employee_number,omitempty"`
	Email       string     `json:"email"`
	Subject     string     `json:"subject"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	Trigger     string     `json:"trigger"`
	SentBy      string     `json:"sent_by,omitempty"`
	ScheduledAt time.Time  `json:"scheduled_at"`
	SentAt      *time.Time `json:"sent_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	CanCancel   bool       `json:"can_cancel"`
	CanResend   bool       `json:"can_resend"`
}

func entry(e *ent.PayEmail) Entry {
	period := "2006-01"
	if ofYear(e.Kind) {
		period = "2006"
	}
	return Entry{ID: e.ID, Kind: e.Kind, ObjectID: e.ObjectID, EmployeeID: e.EmployeeID, Period: e.Period.UTC().Format(period),
		Name: e.RecipientName, Email: e.Email, Subject: e.Subject, Status: e.Status, Reason: e.Reason, Trigger: e.Trigger,
		ScheduledAt: e.ScheduledAt, SentAt: e.SentAt, CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
		CanCancel: e.Status == StatusScheduled, CanResend: e.Status != StatusScheduled && e.Status != StatusSending}
}

// HistoryFilter narrows the history. Search looks in the name, the address and the subject.
type HistoryFilter struct {
	Month                         *time.Time
	Kind, Status, Trigger, Search string
	From, To                      *time.Time // the moment it was due, To not included
	People                        people.Filter
	Limit, Offset                 int
}

// History is a page of the e-mails, newest first, how many match, and how many there are of each status
// when the status itself is not filtered on.
func (s *Service) History(ctx context.Context, tenantID uuid.UUID, f HistoryFilter) ([]Entry, int, map[string]int, error) {
	where := []predicate.PayEmail{payemail.TenantID(tenantID)}
	if f.Month != nil {
		where = append(where, payemail.Period(firstOfMonth(*f.Month)), payemail.KindNotIn(yearly...))
	}
	if f.Kind != "" {
		where = append(where, payemail.Kind(f.Kind))
	}
	if f.Trigger != "" {
		where = append(where, payemail.Trigger(f.Trigger))
	}
	if f.Search != "" {
		where = append(where, payemail.Or(payemail.RecipientNameContainsFold(f.Search), payemail.EmailContainsFold(f.Search), payemail.SubjectContainsFold(f.Search)))
	}
	if f.From != nil {
		where = append(where, payemail.ScheduledAtGTE(*f.From))
	}
	if f.To != nil {
		where = append(where, payemail.ScheduledAtLT(*f.To))
	}
	if f.People.Any() {
		where = append(where, f.People.On(tenantID, payemail.FieldEmployeeID))
	}
	var groups []struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}
	if err := s.orm.PayEmail.Query().Where(where...).GroupBy(payemail.FieldStatus).Aggregate(ent.Count()).Scan(ctx, &groups); err != nil {
		return nil, 0, nil, fmt.Errorf("pay emails: count: %w", err)
	}
	counts, total := make(map[string]int, len(Statuses)), 0
	for _, st := range Statuses {
		counts[st] = 0
	}
	for _, g := range groups {
		counts[g.Status] = g.Count
		if f.Status == "" || f.Status == g.Status {
			total += g.Count
		}
	}
	if f.Status != "" {
		where = append(where, payemail.Status(f.Status))
	}
	rows, err := s.orm.PayEmail.Query().Where(where...).
		Order(payemail.ByScheduledAt(entsql.OrderDesc()), payemail.ByID()).Limit(f.Limit).Offset(f.Offset).All(ctx)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("pay emails: history: %w", err)
	}
	out := make([]Entry, len(rows))
	for i, r := range rows {
		out[i] = entry(r)
	}
	return out, total, counts, s.nameEntries(ctx, tenantID, rows, out)
}

// nameEntries adds the staff numbers and who sent each e-mail.
func (s *Service) nameEntries(ctx context.Context, tenantID uuid.UUID, rows []*ent.PayEmail, out []Entry) error {
	var staff, users []uuid.UUID
	for _, r := range rows {
		if r.EmployeeID != nil {
			staff = append(staff, *r.EmployeeID)
		}
		if r.CreatedBy != nil && !slices.Contains(users, *r.CreatedBy) {
			users = append(users, *r.CreatedBy)
		}
	}
	who, err := s.staff.People(ctx, tenantID, staff...)
	if err != nil {
		return err
	}
	by, err := s.staff.NamesByUser(ctx, tenantID, users...)
	if err != nil {
		return err
	}
	for i, r := range rows {
		if r.EmployeeID != nil {
			out[i].Number = who[*r.EmployeeID].EmployeeNumber
		}
		if r.CreatedBy != nil {
			out[i].SentBy = by[*r.CreatedBy]
		}
	}
	return nil
}

// Recipient is somebody a month's papers can go to, with the last e-mail about theirs.
type Recipient struct {
	Item
	Last *Entry `json:"last_email,omitempty"`
}

// Recipients lists everybody who was paid in a month, whatever way they are paid.
func (s *Service) Recipients(ctx context.Context, tenantID uuid.UUID, month time.Time, kind string, who people.Filter) ([]Recipient, error) {
	items, err := s.Papers(ctx, tenantID, firstOfMonth(month), kind, who)
	if err != nil || len(items) == 0 {
		return []Recipient{}, err
	}
	last, err := s.latest(ctx, s.orm, tenantID, items)
	if err != nil {
		return nil, err
	}
	out := make([]Recipient, len(items))
	for i, it := range items {
		out[i].Item = it
		if e := last[it.key()]; e != nil {
			shown := entry(e)
			out[i].Last = &shown
		}
	}
	return out, nil
}
