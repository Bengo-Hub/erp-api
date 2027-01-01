package payemails

import (
	"cmp"
	"context"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent/authtenant"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs/builders"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// Written is an e-mail ready to read: what the preview shows and what is sent.
type Written struct {
	Subject string        `json:"subject"`
	Message string        `json:"message"`
	Letter  events.Letter `json:"letter"`
}

// TextFor is the company's wording for an item.
func TextFor(set payrollsettings.PayEmails, it Item) payrollsettings.EmailText {
	switch it.Kind {
	case KindFinal:
		return set.FinalPay
	case KindVoucher:
		return set.Consultant
	case KindCasual:
		return set.CasualWork
	case KindExit:
		return set.ExitPapers
	case KindTaxCard:
		return set.TaxCard
	case KindTaxReminder:
		return set.TaxReminder
	}
	switch strings.ToLower(strings.TrimSpace(it.Employment)) {
	case employees.EmploymentCasual:
		return set.Casual
	case employees.EmploymentInternship, "intern", "attachment":
		return set.Intern
	}
	return set.Regular
}

// write puts an e-mail together for one person. A blank subject or message takes the company's wording.
func write(set payrollsettings.PayEmails, company string, it Item, subject, message string) Written {
	text := TextFor(set, it)
	month := it.Month.Format("January 2006")
	amount := cmp.Or(it.Currency, "KES") + " " + builders.Grouped(it.Amount.StringFixed(2))
	lastDay := "your last day"
	if it.LastDay != nil {
		lastDay = it.LastDay.Format("2 January 2006")
	}
	year, deadline := it.Month.Format("2006"), "the filing deadline"
	if !it.Deadline.IsZero() {
		deadline = it.Deadline.Format("2 January 2006")
	}
	first, _, _ := strings.Cut(strings.TrimSpace(it.Name), " ")
	fill := strings.NewReplacer("{{first_name}}", first, "{{month}}", month, "{{company}}", company,
		"{{amount}}", amount, "{{last_day}}", lastDay, "{{work}}", cmp.Or(it.Work, "your work"), "{{year}}", year, "{{deadline}}", deadline)
	out := Written{Subject: fill.Replace(cmp.Or(subject, text.Subject)), Message: fill.Replace(cmp.Or(message, text.Message))}

	l := &out.Letter
	l.Heading, l.Greeting, l.Closing = out.Subject, "Hello "+cmp.Or(first, "there")+",", "Kind regards,"
	l.SignName, l.SignRole = cmp.Or(strings.TrimSpace(set.SignName), "The HR team"), cmp.Or(strings.TrimSpace(set.SignRole), company)
	fact := func(label, value string) {
		if value != "" {
			l.Facts = append(l.Facts, events.Fact{Label: label, Value: value})
		}
	}
	switch it.Kind {
	case KindCasual:
		fact("Work", it.Work)
	case KindExit:
	case KindTaxCard, KindTaxReminder:
		fact("Year of income", year)
		fact("File your return by", deadline)
	default:
		fact("Month", month)
	}
	fact("Voucher number", it.Reference)
	fact("Staff number", it.Number)
	if it.LastDay != nil {
		fact("Last working day", lastDay)
	}
	if set.ShowAmount && it.Kind != KindExit && !ofYear(it.Kind) {
		fact("Amount paid to you", amount)
	}
	l.Note = "This email and its files are meant for " + cmp.Or(it.Name, "the person named above") + ". If they reached you by mistake, please delete them and tell us."
	return out
}

// Preview is how an e-mail would read for one paper, or for a made-up person of an employment type when
// ref names none.
func (s *Service) Preview(ctx context.Context, tenantID uuid.UUID, ref Ref, employment, subject, message string) (Written, error) {
	set, err := s.settings.PayEmails(ctx, tenantID)
	if err != nil {
		return Written{}, err
	}
	it := sample(ref.Kind, employment, s.now())
	if ref.ID != uuid.Nil {
		items, err := s.named(ctx, tenantID, []Ref{ref})
		if err != nil {
			return Written{}, err
		}
		if len(items) > 0 {
			it = items[0]
		}
	} else if ofYear(it.Kind) {
		it.Month = firstOfYear(s.now().Year() - 1)
		if it.Deadline, err = s.filingDeadline(ctx, tenantID, it.Month.Year()); err != nil {
			return Written{}, err
		}
	}
	out := write(set.Value, s.company(ctx, tenantID), it, strings.TrimSpace(subject), strings.TrimSpace(message))
	out.Letter.Files = fileTitles(it)
	return out, nil
}

func sample(kind, employment string, today time.Time) Item {
	it := Item{Kind: cmp.Or(kind, KindPayslip), Name: "Jane Example", Number: "STAFF/001", Employment: employment,
		Month: firstOfMonth(today), Currency: "KES"}
	switch it.Kind {
	case KindFinal, KindExit:
		it.LastDay = &today
	case KindCasual:
		it.Work, it.Number = "Painting the store", ""
	}
	return it
}

// fileTitles are what the attachments of an item are called in the preview, which makes no files.
func fileTitles(it Item) []string {
	month := it.Month.Format("January 2006")
	switch it.Kind {
	case KindVoucher:
		return []string{"Payment voucher for " + month}
	case KindCasual:
		return []string{"Payment advice"}
	case KindExit:
		return []string{"Certificate of service", "Final payslip"}
	case KindFinal:
		return []string{"Final payslip for " + month}
	case KindTaxCard, KindTaxReminder:
		return []string{TaxCardTitle(it.Month.Year())}
	}
	return []string{"Payslip for " + month}
}

// company is the name the letters come from.
func (s *Service) company(ctx context.Context, tenantID uuid.UUID) string {
	t, err := s.orm.AuthTenant.Query().Where(authtenant.ID(tenantID)).Only(ctx)
	if err != nil {
		return "the company"
	}
	return cmp.Or(strings.TrimSpace(t.Name), t.Slug)
}

func validAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s[strings.LastIndex(s, "@"):], ".")
}
