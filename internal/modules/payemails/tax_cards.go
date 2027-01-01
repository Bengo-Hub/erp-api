package payemails

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// yearly are the e-mails about a year of income. The list of a month's papers leaves them out.
var yearly = []string{KindTaxCard, KindTaxReminder}

func ofYear(kind string) bool { return slices.Contains(yearly, kind) }

func firstOfYear(year int) time.Time { return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC) }

// TaxCardTitle is what the card is called, in the e-mail and as a file.
func TaxCardTitle(year int) string { return fmt.Sprintf("P9 for %d", year) }

func (s *Service) taxCards(ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error) {
	return s.cardItems(ctx, tenantID, KindTaxCard, q.ids)
}

func (s *Service) taxReminders(ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error) {
	return s.cardItems(ctx, tenantID, KindTaxReminder, q.ids)
}

func (s *Service) cardItems(ctx context.Context, tenantID uuid.UUID, kind string, ids []uuid.UUID) ([]Item, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cards, err := s.cards.ByID(ctx, tenantID, ids...)
	if err != nil {
		return nil, err
	}
	deadlines := map[int]time.Time{}
	out := make([]Item, 0, len(cards))
	for _, c := range cards {
		if _, ok := deadlines[c.Year]; !ok {
			if deadlines[c.Year], err = s.filingDeadline(ctx, tenantID, c.Year); err != nil {
				return nil, err
			}
		}
		out = append(out, cardItem(kind, c, deadlines[c.Year]))
	}
	return out, nil
}

func cardItem(kind string, c taxcards.Card, deadline time.Time) Item {
	it := Item{Kind: kind, ID: c.ID, EmployeeID: &c.EmployeeID, Name: c.Name, Number: c.Number, Currency: "KES", Month: firstOfYear(c.Year), Deadline: deadline}
	if kind == KindTaxReminder && c.FiledAt != nil {
		return it.ready(false, "The return is filed already")
	}
	return it.ready(c.Ready, c.NotReady)
}

func (s *Service) filingDeadline(ctx context.Context, tenantID uuid.UUID, year int) (time.Time, error) {
	set, err := s.settings.TaxCards(ctx, tenantID)
	if err != nil {
		return time.Time{}, err
	}
	_, deadline := set.Value.Dates(year)
	return deadline, nil
}

// SendTaxCards schedules the cards of a year, or the reminders to file, for the people HR chose. The
// order's own items are not used.
func (s *Service) SendTaxCards(ctx context.Context, tenantID uuid.UUID, kind string, year int, staff []uuid.UUID, o Order) (Result, error) {
	if kind = cmp.Or(kind, KindTaxCard); !ofYear(kind) {
		return Result{}, refuse.Because("%q is not an email about a tax card", kind)
	}
	if len(staff) == 0 {
		return Result{}, refuse.Because("choose at least one person")
	}
	cards, err := s.cards.Of(ctx, tenantID, year, staff...)
	if err != nil {
		return Result{}, err
	}
	if len(cards) == 0 {
		return Result{}, refuse.Because("nobody of them was paid in %d", year)
	}
	if err := s.storeCards(ctx, tenantID, year, cards); err != nil {
		return Result{}, err
	}
	o.Items = make([]Ref, len(cards))
	for i, c := range cards {
		o.Items[i] = Ref{Kind: kind, ID: c.ID}
	}
	res, err := s.Send(ctx, tenantID, o)
	// Whoever asks named people, so the ones left out are named by person too, not by card.
	for i, l := range res.Left {
		for _, c := range cards {
			if c.ID == l.ID {
				res.Left[i].ID = c.EmployeeID
			}
		}
	}
	return res, err
}

// storeCards gives every card its stored row, which the e-mails refer to.
func (s *Service) storeCards(ctx context.Context, tenantID uuid.UUID, year int, cards []taxcards.Card) error {
	var fresh []uuid.UUID
	for _, c := range cards {
		if c.ID == uuid.Nil {
			fresh = append(fresh, c.EmployeeID)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	rows, err := s.cards.Ensure(ctx, tenantID, year, fresh...)
	if err != nil {
		return err
	}
	for i := range cards {
		if cards[i].ID == uuid.Nil {
			cards[i].ID = rows[cards[i].EmployeeID]
		}
	}
	return nil
}

// TaxCardRow is one person's card with where it can go and what was sent about it.
type TaxCardRow struct {
	taxcards.Card
	Email        string `json:"email"`
	LastEmail    *Entry `json:"last_email"`
	LastReminder *Entry `json:"last_reminder"`
}

// TaxCards lists the cards of a year for the people a filter names, by name.
func (s *Service) TaxCards(ctx context.Context, tenantID uuid.UUID, year int, who people.Filter) ([]TaxCardRow, error) {
	cards, err := s.cards.List(ctx, tenantID, year, who)
	if err != nil || len(cards) == 0 {
		return []TaxCardRow{}, err
	}
	ids, staff := make([]uuid.UUID, len(cards)), make([]uuid.UUID, len(cards))
	for i, c := range cards {
		ids[i], staff[i] = c.ID, c.EmployeeID
	}
	mail, err := s.staff.Addresses(ctx, tenantID, staff...)
	if err != nil {
		return nil, err
	}
	sent, err := s.LastAbout(ctx, tenantID, KindTaxCard, ids...)
	if err != nil {
		return nil, err
	}
	reminded, err := s.LastAbout(ctx, tenantID, KindTaxReminder, ids...)
	if err != nil {
		return nil, err
	}
	out := make([]TaxCardRow, len(cards))
	for i, c := range cards {
		out[i] = TaxCardRow{Card: c, Email: mail[c.EmployeeID], LastEmail: sent[c.ID], LastReminder: reminded[c.ID]}
	}
	return out, nil
}

// LastAbout is the newest e-mail of a kind about each of the papers, for a list that shows both.
func (s *Service) LastAbout(ctx context.Context, tenantID uuid.UUID, kind string, ids ...uuid.UUID) (map[uuid.UUID]*Entry, error) {
	items := make([]Item, 0, len(ids))
	for _, id := range ids {
		if id != uuid.Nil {
			items = append(items, Item{Kind: kind, ID: id})
		}
	}
	out := map[uuid.UUID]*Entry{}
	if len(items) == 0 {
		return out, nil
	}
	rows, err := s.latest(ctx, s.orm, tenantID, items)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		e := entry(r)
		out[r.ObjectID] = &e
	}
	return out, nil
}
