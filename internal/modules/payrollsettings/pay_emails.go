package payrollsettings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeyPayEmails is the app setting for the e-mails about pay: when they go out by themselves and what
// they say. The platform's row is the default for every company.
const KeyPayEmails = "payroll.pay_emails"

// What an e-mail about pay carries.
const (
	PaperPayslip = "payslip"
	PaperFinal   = "final_payslip" // the payslip with a leaver's final pay
	PaperVoucher = "consultant_voucher"
	PaperCasual  = "casual_payment"
	PaperExit    = "exit_documents" // the papers of somebody who left
	// PaperTaxCard is the yearly tax deduction card (P9), PaperTaxReminder the reminder to file the
	// return, with the card again. Neither belongs to a month.
	PaperTaxCard     = "tax_card"
	PaperTaxReminder = "tax_reminder"
)

// Papers are all of them, in the order the screens show them.
var Papers = []string{PaperPayslip, PaperFinal, PaperVoucher, PaperCasual, PaperExit, PaperTaxCard, PaperTaxReminder}

// PayEmails is how a company sends payslips and the other papers about pay.
type PayEmails struct {
	// Automatic sends them without anybody pressing send, DelayMinutes after the approval. Kinds are the
	// papers it does that for; the others wait until somebody sends them.
	Automatic    bool     `json:"automatic"`
	DelayMinutes int      `json:"delay_minutes"`
	Kinds        []string `json:"kinds"`
	// OnFinanceApproval sends the waiting ones as soon as finance approves the payout in treasury.
	OnFinanceApproval bool `json:"on_finance_approval"`
	// ShowAmount puts the amount paid into the text. Off, it is only in the attached file, which fewer
	// people see on a locked phone or a shared screen.
	ShowAmount bool `json:"show_amount"`
	// SignName and SignRole close every letter; blank signs as the company's HR team.
	SignName string `json:"sign_name"`
	SignRole string `json:"sign_role"`

	Regular     EmailText `json:"regular"`
	Casual      EmailText `json:"casual"`
	Intern      EmailText `json:"intern"`
	FinalPay    EmailText `json:"final_pay"`
	Consultant  EmailText `json:"consultant"`
	CasualWork  EmailText `json:"casual_work"`
	ExitPapers  EmailText `json:"exit_papers"`
	TaxCard     EmailText `json:"tax_card"`
	TaxReminder EmailText `json:"tax_reminder"`
}

// EmailText is the wording of one kind of e-mail. EmailPlaceholders are filled in for each person.
type EmailText struct {
	Subject string `json:"subject"`
	Message string `json:"message"`
}

// EmailPlaceholders are the words a text can use, in the order the screen offers them.
var EmailPlaceholders = []string{"{{first_name}}", "{{month}}", "{{company}}", "{{amount}}", "{{last_day}}", "{{work}}", "{{year}}", "{{deadline}}"}

// DefaultPayEmails is the built-in wording: what is attached, what to do when it is wrong, and a word
// of thanks. Every company can write its own.
func DefaultPayEmails() PayEmails {
	return PayEmails{
		Automatic: true, DelayMinutes: 120, Kinds: slices.Clone(Papers), OnFinanceApproval: true,
		Regular: EmailText{
			Subject: "Your payslip for {{month}}",
			Message: "Your payslip for {{month}} is attached. It shows what you earned, every deduction and the amount paid to you.\n\n" +
				"Please take a minute to check it. If something does not look right, reply to this email or speak to HR, and we will go through it with you.\n\n" +
				"Thank you for your work this month.",
		},
		Casual: EmailText{
			Subject: "Your payslip for {{month}}",
			Message: "Thank you for the work you did with us in {{month}}. Your payslip is attached. It shows your pay, any deductions and the amount paid to you.\n\n" +
				"If a day of work is missing or something is not clear, reply to this email or speak to your supervisor, so we can put it right.",
		},
		Intern: EmailText{
			Subject: "Your payslip for {{month}}",
			Message: "Your payslip for {{month}} is attached. It shows your pay, any deductions and the amount paid to you.\n\n" +
				"If you have not read a payslip before, or something is not clear, ask HR. We are glad to go through it with you.\n\n" +
				"Thank you for your work this month.",
		},
		FinalPay: EmailText{
			Subject: "Your final payslip from {{company}}",
			Message: "Your final payslip is attached. It covers your pay up to {{last_day}} and everything that was settled when you left.\n\n" +
				"Please check it and reply to this email if something does not look right. Keep a copy: a new employer, a bank or the tax office may ask for it.\n\n" +
				"Thank you for the work you did with us. We wish you well.",
		},
		Consultant: EmailText{
			Subject: "Payment voucher for {{month}}",
			Message: "The payment voucher for your services in {{month}} is attached. It shows your fee, any tax withheld and the amount paid to you.\n\n" +
				"Please keep it for your tax return. If it does not match your invoice, reply to this email.\n\n" +
				"Thank you for working with us.",
		},
		CasualWork: EmailText{
			Subject: "Payment for your work: {{work}}",
			Message: "Thank you for the work you did for us. The payment advice is attached. It shows the work, the amount and how it is paid.\n\n" +
				"If it does not match what we agreed, reply to this email.",
		},
		ExitPapers: EmailText{
			Subject: "Your documents from {{company}}",
			Message: "Your time with us ended on {{last_day}}, and the attached documents belong to you.\n\n" +
				"Please keep them safe. A new employer, a bank or a government office may ask for them. If a name, a date or your job title is not right, reply to this email and we will correct it.\n\n" +
				"Thank you for everything you did here. We wish you success in what comes next.",
		},
		TaxCard: EmailText{
			Subject: "Your P9 for {{year}}",
			Message: "Your tax deduction card (P9) for {{year}} is attached. It shows your pay for each month and the tax we paid to KRA for you. You need it to file your income tax return on iTax.\n\n" +
				"Please file by {{deadline}}. Everybody with a KRA PIN files a return, also when no tax was due. If you worked somewhere else in {{year}} too, ask that employer for their P9 and use both.\n\n" +
				"If a figure does not match your payslips, reply to this email before you file.",
		},
		TaxReminder: EmailText{
			Subject: "File your {{year}} tax return by {{deadline}}",
			Message: "This is a reminder that your income tax return for {{year}} is due by {{deadline}}. KRA charges a penalty for a late return, also when no tax is owed.\n\n" +
				"Your P9 is attached again. Its figures go into your return on iTax.\n\n" +
				"If you have filed already, thank you. Tick \"I have filed\" next to your P9 in the ERP, and we will not remind you again.",
		},
	}
}

// Texts are the wordings by the name the setting stores them under.
func (p PayEmails) Texts() map[string]EmailText {
	return map[string]EmailText{"regular": p.Regular, "casual": p.Casual, "intern": p.Intern, "final_pay": p.FinalPay,
		"consultant": p.Consultant, "casual_work": p.CasualWork, "exit_papers": p.ExitPapers,
		"tax_card": p.TaxCard, "tax_reminder": p.TaxReminder}
}

// SendsAlone reports whether a paper goes out by itself once it is approved.
func (p PayEmails) SendsAlone(kind string) bool { return p.Automatic && slices.Contains(p.Kinds, kind) }

// Validate refuses values that cannot be meant.
func (p PayEmails) Validate() error {
	for _, k := range p.Kinds {
		if !slices.Contains(Papers, k) {
			return fmt.Errorf("%q is not a kind of email about pay", k)
		}
	}
	if p.DelayMinutes < 0 || p.DelayMinutes > 7*24*60 {
		return errors.New("the wait after the approval must be between 0 minutes and 7 days")
	}
	for _, t := range p.Texts() {
		if strings.TrimSpace(t.Subject) == "" || strings.TrimSpace(t.Message) == "" {
			return errors.New("every email needs a subject and a message")
		}
		if len(t.Subject) > 200 || len(t.Message) > 5000 {
			return errors.New("a subject can have 200 characters and a message 5,000")
		}
		if strings.ContainsAny(t.Subject, "\r\n") {
			return errors.New("a subject is one line")
		}
	}
	return nil
}

var payEmailsSpec = inherited.Spec[PayEmails]{
	Key: KeyPayEmails, Default: DefaultPayEmails,
	Validate: func(v PayEmails) error { return v.Validate() },
}

// PayEmails is the company's effective setting with the source of each field.
func (s *Service) PayEmails(ctx context.Context, tenantID uuid.UUID) (inherited.Record[PayEmails], error) {
	return payEmailsSpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
}

// SavePayEmails stores a company's (or, for the platform tenant, the platform's) changes.
func (s *Service) SavePayEmails(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[PayEmails], error) {
	return payEmailsSpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
}

// ResetPayEmails drops the company's own values, so it inherits the platform's again.
func (s *Service) ResetPayEmails(ctx context.Context, tenantID uuid.UUID) (inherited.Record[PayEmails], error) {
	return payEmailsSpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
}
