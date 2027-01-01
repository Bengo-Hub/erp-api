package payrollsettings

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeyTaxCards is the app setting for the yearly tax deduction cards (KRA's P9A). The platform's row is
// the default for every company.
const KeyTaxCards = "payroll.tax_cards"

// TaxCards is when the cards of a year go out and when people are reminded to file. Both dates are month
// and day ("04-30") of the year after the year of income. Whether the two e-mails go by themselves is in
// PayEmails, with the other papers.
type TaxCards struct {
	SendFrom string `json:"send_from"`
	// FilingDeadline is the last day an individual can file. From 1 January 2027 it is the last day of
	// the fourth month after the year of income (Finance Act 2026).
	FilingDeadline string `json:"filing_deadline"`
	// ReminderDays are the days before the deadline on which somebody who has not filed is reminded.
	ReminderDays []int `json:"reminder_days"`
	// WhatsApp sends the reminders there too, where the company has message credits.
	WhatsApp bool `json:"whatsapp"`
}

func DefaultTaxCards() TaxCards {
	return TaxCards{SendFrom: "01-15", FilingDeadline: "04-30", ReminderDays: []int{30, 7, 1}, WhatsApp: true}
}

const monthDay = "01-02"

// Validate refuses values that cannot be meant.
func (t TaxCards) Validate() error {
	from, err := time.Parse(monthDay, t.SendFrom)
	if err != nil {
		return errors.New("the day the cards go out must be a month and a day, like 01-15")
	}
	until, err := time.Parse(monthDay, t.FilingDeadline)
	if err != nil {
		return errors.New("the filing deadline must be a month and a day, like 04-30")
	}
	if !from.Before(until) {
		return errors.New("the cards must go out before the filing deadline")
	}
	if len(t.ReminderDays) > 10 {
		return errors.New("at most 10 reminders")
	}
	for _, d := range t.ReminderDays {
		if d < 0 || d > 120 {
			return errors.New("a reminder is between 0 and 120 days before the deadline")
		}
	}
	return nil
}

// Dates are both days for a year of income.
func (t TaxCards) Dates(year int) (sendFrom, deadline time.Time) {
	return dayAfterYear(year, t.SendFrom), dayAfterYear(year, t.FilingDeadline)
}

func dayAfterYear(year int, day string) time.Time {
	d, err := time.Parse(monthDay, day)
	if err != nil { // Validate keeps this out of the settings
		return time.Time{}
	}
	return time.Date(year+1, d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
}

// ReminderDue is the reminder that belongs to a number of days before the deadline: the last one that
// should have gone out by then. ok is false while it is too early for any, and after the deadline.
func (t TaxCards) ReminderDue(daysLeft int) (days int, ok bool) {
	if daysLeft < 0 {
		return 0, false
	}
	for _, d := range slices.Sorted(slices.Values(t.ReminderDays)) {
		if daysLeft <= d {
			return d, true
		}
	}
	return 0, false
}

var taxCardsSpec = inherited.Spec[TaxCards]{
	Key: KeyTaxCards, Default: DefaultTaxCards,
	Validate: func(v TaxCards) error { return v.Validate() },
}

// TaxCards is the company's effective setting with the source of each field.
func (s *Service) TaxCards(ctx context.Context, tenantID uuid.UUID) (inherited.Record[TaxCards], error) {
	return taxCardsSpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
}

// SaveTaxCards stores a company's (or, for the platform tenant, the platform's) changes.
func (s *Service) SaveTaxCards(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[TaxCards], error) {
	return taxCardsSpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
}

// ResetTaxCards drops the company's own values, so it inherits the platform's again.
func (s *Service) ResetTaxCards(ctx context.Context, tenantID uuid.UUID) (inherited.Record[TaxCards], error) {
	return taxCardsSpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
}
