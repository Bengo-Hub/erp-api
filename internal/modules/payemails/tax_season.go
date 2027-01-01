package payemails

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/appsetting"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/taxcard"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// TaxReminderNotice is the kind of the notice that reminds somebody to file. notifications-api has a
// WhatsApp template for it.
const TaxReminderNotice = "hrm.tax_return_reminder"

const (
	taxSeasonEvery = time.Hour
	// Nobody gets a reminder in the night, nor right after the card itself.
	dayStarts, dayEnds = 8, 18
	cardRest           = 3 * 24 * time.Hour
)

// Notices reaches people outside the e-mails about pay.
type Notices interface {
	RequestNotification(ctx context.Context, tenantID uuid.UUID, aggregateID string, req events.NotificationRequest) error
	TellEach(ctx context.Context, tenantID uuid.UUID, aggregateID string, people []string, req events.NotificationRequest) error
}

// Managers finds the logins that hold a permission.
type Managers interface {
	Holders(ctx context.Context, tenantID uuid.UUID, permission string) ([]string, error)
}

// TaxSeason is what the yearly job needs beyond the e-mails.
type TaxSeason struct {
	Notices  Notices
	Managers Managers
	// Permission is held by the people who are told which cards miss figures.
	Permission string
}

// StartTaxSeason runs RunTaxSeason every hour until ctx ends; one pod does it per hour.
func (s *Service) StartTaxSeason(ctx context.Context, t TaxSeason) {
	run := func() {
		if !sharedcache.ClaimPeriod(ctx, "erp:tax-season", taxSeasonEvery) {
			return
		}
		n, err := s.RunTaxSeason(ctx, t)
		if err != nil {
			s.log.Error("tax cards: the yearly job", zap.Int("sent", n), zap.Error(err))
		} else if n > 0 {
			s.log.Info("tax cards and reminders scheduled", zap.Int("count", n))
		}
	}
	go func() {
		first := time.NewTimer(90 * time.Second)
		defer first.Stop()
		tick := time.NewTicker(taxSeasonEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-first.C:
				run()
			case <-tick.C:
				run()
			}
		}
	}()
}

// RunTaxSeason sends the cards of last year and the reminders to file, for every company that has its
// season now, and returns how many it scheduled. A company that fails does not stop the others.
func (s *Service) RunTaxSeason(ctx context.Context, t TaxSeason) (int, error) {
	year := s.now().Year() - 1
	from := firstOfYear(year)
	paid, err := s.orm.Payslip.Query().Where(payslip.DeleteStatus(false), payslip.PaymentPeriodGTE(from), payslip.PaymentPeriodLT(firstOfYear(year+1))).
		GroupBy(payslip.FieldTenantID).Strings(ctx)
	if err != nil {
		return 0, fmt.Errorf("tax cards: companies: %w", err)
	}
	entered, err := s.orm.TaxCard.Query().Where(taxcard.Year(year)).GroupBy(taxcard.FieldTenantID).Strings(ctx)
	if err != nil {
		return 0, fmt.Errorf("tax cards: companies: %w", err)
	}
	seen, n := map[uuid.UUID]bool{}, 0
	var failed []error
	for _, one := range append(paid, entered...) {
		id, err := uuid.Parse(one)
		if err != nil || seen[id] || ctx.Err() != nil {
			continue
		}
		seen[id] = true
		sent, err := s.taxSeason(ctx, id, year, t)
		if n += sent; err != nil {
			failed = append(failed, fmt.Errorf("company %s: %w", id, err))
		}
	}
	return n, errors.Join(failed...)
}

func (s *Service) taxSeason(ctx context.Context, tenantID uuid.UUID, year int, t TaxSeason) (int, error) {
	zone, err := attendance.CompanyZone(ctx, s.orm, tenantID)
	if err != nil {
		return 0, err
	}
	local := s.now().In(zone)
	if local.Hour() < dayStarts || local.Hour() >= dayEnds {
		return 0, nil
	}
	set, err := s.settings.TaxCards(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	sendFrom, deadline := set.Value.Dates(year)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	if today.After(deadline) {
		return 0, nil
	}
	cards, err := s.cards.List(ctx, tenantID, year, people.Filter{})
	if err != nil || len(cards) == 0 {
		return 0, err
	}
	days, remind := set.Value.ReminderDue(int(deadline.Sub(today).Hours() / 24))
	stage := "start"
	if remind {
		stage = strconv.Itoa(days)
	} else if !today.Before(sendFrom) {
		stage = "send"
	}
	if err := s.tellManagers(ctx, tenantID, t, year, stage, deadline, cards); err != nil {
		return 0, err
	}
	if today.Before(sendFrom) {
		return 0, nil
	}
	mail, err := s.settings.PayEmails(ctx, tenantID)
	if err != nil {
		return 0, err
	}

	ready := cards[:0:0]
	for _, c := range cards {
		if c.Ready {
			ready = append(ready, c)
		}
	}
	if err := s.storeCards(ctx, tenantID, year, ready); err != nil {
		return 0, err
	}
	ids := make([]uuid.UUID, len(ready))
	for i, c := range ready {
		ids[i] = c.ID
	}
	sent, err := s.LastAbout(ctx, tenantID, KindTaxCard, ids...)
	if err != nil {
		return 0, err
	}
	var fresh []uuid.UUID
	if mail.Value.SendsAlone(KindTaxCard) {
		if fresh, err = s.sendFreshCards(ctx, tenantID, ready, sent, deadline); err != nil {
			return 0, err
		}
	}
	n := len(fresh)
	if !remind || !mail.Value.SendsAlone(KindTaxReminder) {
		return n, nil
	}
	for _, c := range ready {
		if c.FiledAt != nil || c.RemindedDays != nil && *c.RemindedDays <= days {
			continue
		}
		if last := sent[c.ID]; slices.Contains(fresh, c.ID) || last != nil && s.now().Sub(last.ScheduledAt) < cardRest {
			continue // the card itself just went out or is about to, and it names the deadline
		}
		did, err := s.remind(ctx, tenantID, c, days, deadline, set.Value, t)
		if err != nil {
			return n, err
		}
		if did {
			n++
		}
	}
	return n, nil
}

// sendFreshCards schedules the cards nobody was ever sent an e-mail about. One that failed or came back
// is not repeated by itself: somebody has to look at the address first. It returns the cards that go out.
func (s *Service) sendFreshCards(ctx context.Context, tenantID uuid.UUID, ready []taxcards.Card, sent map[uuid.UUID]*Entry, deadline time.Time) ([]uuid.UUID, error) {
	var items []Item
	for _, c := range ready {
		if sent[c.ID] == nil {
			items = append(items, cardItem(KindTaxCard, c, deadline))
		}
	}
	if err := s.identify(ctx, tenantID, items); err != nil {
		return nil, err
	}
	due := items[:0]
	var ids []uuid.UUID
	for _, it := range items {
		if it.Email != "" { // the others wait until HR adds an address
			due, ids = append(due, it), append(ids, it.ID)
		}
	}
	if len(due) == 0 {
		return nil, nil
	}
	_, err := s.schedule(ctx, tenantID, due, plan{at: s.now(), trigger: ByRules})
	return ids, err
}

// remind tells one person to file: by e-mail with the card attached, in the app, and by WhatsApp where
// the company wants that and has credits. It returns false when nothing had to be sent.
func (s *Service) remind(ctx context.Context, tenantID uuid.UUID, c taxcards.Card, days int, deadline time.Time, set payrollsettings.TaxCards, t TaxSeason) (bool, error) {
	ok, err := s.cards.ClaimReminder(ctx, c, days)
	if err != nil || !ok {
		return false, err
	}
	items := []Item{cardItem(KindTaxReminder, c, deadline)}
	err = s.identify(ctx, tenantID, items)
	if err == nil && items[0].Email != "" {
		_, err = s.schedule(ctx, tenantID, items, plan{at: s.now(), trigger: ByRules, again: true})
	}
	if err != nil {
		return false, errors.Join(err, s.cards.ReturnReminder(ctx, c, days))
	}
	if t.Notices == nil {
		return true, nil
	}
	channels := []string{"in_app"}
	if set.WhatsApp {
		channels = append(channels, "whatsapp")
	}
	by := deadline.Format("2 January 2006")
	err = t.Notices.RequestNotification(ctx, tenantID, c.ID.String()+"/"+strconv.Itoa(days), events.NotificationRequest{
		UserID: c.EmployeeID.String(), NotificationType: TaxReminderNotice, Channels: channels, Page: "/ess/p9",
		Title:   fmt.Sprintf("File your %d tax return by %s", c.Year, by),
		Message: fmt.Sprintf("Your income tax return for %d is due by %s. Your P9 is ready to download.", c.Year, by),
		Data:    map[string]any{"year": strconv.Itoa(c.Year), "deadline": by},
	})
	if err != nil {
		s.log.Warn("tax reminder in the app", zap.Stringer("tenant_id", tenantID), zap.Error(err)) // the e-mail is on its way
	}
	return true, nil
}

// tellManagers says once at each stage of the season which cards cannot go out, so that somebody fills
// in what is missing before the employees need their card.
func (s *Service) tellManagers(ctx context.Context, tenantID uuid.UUID, t TaxSeason, year int, stage string, deadline time.Time, cards []taxcards.Card) error {
	if t.Notices == nil || t.Managers == nil {
		return nil
	}
	var names []string
	for _, c := range cards {
		if !c.Ready {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	key := fmt.Sprintf("payroll.tax_cards.told.%d.%s", year, stage)
	err := s.orm.AppSetting.Create().SetTenantID(tenantID).SetAppKey(key).SetValue(s.now().Format(time.RFC3339)).Exec(ctx)
	if ent.IsConstraintError(err) {
		return nil // told already
	}
	if err != nil {
		return fmt.Errorf("tax cards: remember a notice: %w", err)
	}
	total := len(names)
	shown := strings.Join(names, ", ")
	if total > 5 {
		shown = strings.Join(names[:5], ", ") + fmt.Sprintf(" and %d more", total-5)
	}
	who, err := t.Managers.Holders(ctx, tenantID, t.Permission)
	if err == nil {
		err = t.Notices.TellEach(ctx, tenantID, key, who, events.NotificationRequest{
			NotificationType: "hrm.tax_cards_incomplete", Page: "/payroll/p9",
			Title: fmt.Sprintf("P9 cards for %d: %d of %d are not complete", year, total, len(cards)),
			Message: fmt.Sprintf("These P9 cards for %d cannot go out yet: %s. Open Payroll, P9 cards, to see which months are missing and fill them in. "+
				"Everybody needs their P9 to file a tax return by %s.", year, shown, deadline.Format("2 January 2006")),
		})
	}
	if err != nil {
		_, undo := s.orm.AppSetting.Delete().Where(appsetting.TenantID(tenantID), appsetting.AppKey(key)).Exec(ctx)
		return errors.Join(err, undo)
	}
	return nil
}
