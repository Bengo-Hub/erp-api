package bankpay

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/companysettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankfile"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

// Treasury owns the company's bank accounts and the list of banks.
type Treasury interface {
	Enabled() bool
	ListPayingAccounts(ctx context.Context, tenantID uuid.UUID) ([]treasury.BankAccount, error)
	SetClearingCodes(ctx context.Context, tenantID, accountID uuid.UUID, bankCode, branchCode string) error
	CreateBankAccount(ctx context.Context, tenantID uuid.UUID, a treasury.BankAccount) (uuid.UUID, error)
	ListBanks(ctx context.Context, tenantID uuid.UUID, country string) (json.RawMessage, error)
}

// Payer is the company's account a file pays from: one of its accounts in Treasury, or typed in.
type Payer struct {
	AccountID *uuid.UUID `json:"account_id,omitempty"`
	Name      string     `json:"name,omitempty"`
	Bank      string     `json:"bank,omitempty"`
	Account   string     `json:"account,omitempty"`
	SortCode  string     `json:"sort_code,omitempty"`
}

// Request says what a file must pay and how.
type Request struct {
	Source   string
	Month    time.Time
	People   people.Filter
	Kind     string // blank for everybody, bankfile.PaysBank or bankfile.PaysMobile
	Template string
	Payer    Payer
	Date     time.Time
	Merge    bool // one line per person
	Again    bool // also those who were in an earlier file
}

// Reason says why somebody is not in the file. The code tells a screen where to fix it.
type Reason struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// LeftOut is somebody who is not in the file.
type LeftOut struct {
	Reason
	EmployeeID  *uuid.UUID      `json:"employee_id,omitempty"`
	Name        string          `json:"name"`
	StaffNumber string          `json:"staff_number"`
	Amount      decimal.Decimal `json:"amount"`
	Currency    string          `json:"currency"`
	// At is when an earlier file with this payment was downloaded.
	At *time.Time `json:"at,omitempty"`
}

// Plan is a file before it is written: who is in it, who is not and what to check first.
type Plan struct {
	Template Template
	Batch    bankfile.Batch
	Currency string
	Total    decimal.Decimal // of the payments in the file
	Written  decimal.Decimal // the same as the file shows it
	LeftOut  []LeftOut
	LeftSum  decimal.Decimal
	Warnings []string
	// NoPayer names the columns about the paying account that are still blank.
	NoPayer []string

	paid []uuid.UUID // the payslips, casual payments and so on in the file
}

// Plan works out a file without writing it.
func (s *Service) Plan(ctx context.Context, tenantID uuid.UUID, req Request) (*Plan, error) {
	find, ok := sources[req.Source]
	if !ok {
		return nil, refuse.Because("Choose what to pay.")
	}
	if req.Kind != "" && req.Kind != bankfile.PaysBank && req.Kind != bankfile.PaysMobile {
		return nil, refuse.Because("Choose bank accounts, M-Pesa or both.")
	}
	tpl, err := s.Template(ctx, tenantID, req.Template)
	if err != nil {
		return nil, err
	}
	if err := tpl.Value.Validate(); err != nil {
		return nil, refuse.Because("This template is not complete: %s.", err)
	}
	from, err := s.payer(ctx, tenantID, req.Payer)
	if err != nil {
		return nil, err
	}
	currency, err := s.currency(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	dues, err := find(ctx, s.orm, tenantID, Query{Month: req.Month, People: req.People, Currency: currency})
	if err != nil {
		return nil, err
	}
	everybody, err := s.people(ctx, tenantID, dues, employees.MonthEnd(req.Month))
	if err != nil {
		return nil, err
	}
	earlier, err := s.downloaded(ctx, tenantID, dues)
	if err != nil {
		return nil, err
	}
	p := &Plan{Template: tpl, Currency: currency, NoPayer: tpl.Value.MissingPayer(from),
		Batch: bankfile.Batch{From: from, Date: req.Date, Period: req.Month.Format("January 2006")}}
	p.fill(req, dues, everybody, earlier)
	return p, nil
}

// line is a payment together with what it settles.
type line struct {
	bankfile.Payment
	payee string // tells one person from another
	ids   []uuid.UUID
	moved bool // the bank account changed after the payment was approved
}

// payee is the staff record. Without one it is the name with the phone number, so the same person
// is one payee, and two people with one name or one phone are two.
func (d Due) payee() string {
	if d.EmployeeID != uuid.Nil {
		return d.EmployeeID.String()
	}
	return strings.ToLower(strings.Join(strings.Fields(d.Name), " ")) + "|" + bankfile.Phone(d.Phone, "")
}

func (p *Plan) fill(req Request, dues []Due, everybody map[uuid.UUID]*person, earlier map[uuid.UUID]time.Time) {
	var lines []line
	leave := func(d Due, name, number string, why Reason, at *time.Time) {
		out := LeftOut{Reason: why, Name: cmp.Or(name, "No name"), StaffNumber: number, Amount: d.Amount, Currency: d.Currency, At: at}
		if d.EmployeeID != uuid.Nil {
			out.EmployeeID = &d.EmployeeID
		}
		p.LeftOut, p.LeftSum = append(p.LeftOut, out), p.LeftSum.Add(d.Amount)
	}
	sent := 0
	for _, d := range dues {
		who := everybody[d.EmployeeID]
		if d.EmployeeID == uuid.Nil {
			who = named(d)
		}
		if who == nil {
			d.Currency = cmp.Or(d.Currency, p.Currency)
			why := d.Out
			if why.Code == "" {
				why = Reason{"no_payee", "No staff record"}
			}
			leave(d, d.Name, "", why, nil)
			continue
		}
		if d.Currency == "" && who.salary != nil {
			d.Currency = who.salary.Currency
		}
		d.Currency = cmp.Or(d.Currency, p.Currency)
		pay, why := who.payment(d)
		at, before := earlier[d.ID]
		switch missing := p.Template.Value.Missing(p.Batch, pay); {
		case d.Out.Code != "":
			why = d.Out
		case !p.Template.Value.Written(d.Amount).IsPositive():
			why = Reason{"nothing_due", "Nothing to pay"}
		case why.Code != "":
		case d.Currency != p.Currency:
			why = Reason{"currency", "Paid in " + d.Currency + ", and the file is in " + p.Currency}
		case before && !req.Again:
			leave(d, pay.Name, pay.StaffNumber, Reason{"downloaded", "Already in an earlier file"}, &at)
			continue
		case req.Kind != "" && (req.Kind == bankfile.PaysMobile) != pay.Mobile, !p.Template.Value.Takes(pay.Mobile):
			why = Reason{"other_kind", "Paid to a bank account"}
			if pay.Mobile {
				why.Text = "Paid by M-Pesa"
			}
		case len(missing) > 0:
			why = incomplete(pay, missing)
		}
		if why.Code != "" {
			leave(d, pay.Name, pay.StaffNumber, why, nil)
			continue
		}
		if d.Sent {
			sent++
		}
		lines = append(lines, line{Payment: pay, payee: d.payee(), ids: []uuid.UUID{d.ID},
			moved: !pay.Mobile && who.account != nil && !d.Settled.IsZero() && who.account.UpdatedAt.After(d.Settled)})
	}
	if req.Merge {
		lines = merged(lines)
	}
	slices.SortStableFunc(lines, func(a, b line) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.StaffNumber, b.StaffNumber))
	})
	slices.SortStableFunc(p.LeftOut, func(a, b LeftOut) int {
		return cmp.Or(strings.Compare(a.Text, b.Text), strings.Compare(a.Name, b.Name))
	})
	for _, l := range lines {
		p.Batch.Payments = append(p.Batch.Payments, l.Payment)
		p.Total, p.Written = p.Total.Add(l.Amount), p.Written.Add(p.Template.Value.Written(l.Amount))
		p.paid = append(p.paid, l.ids...)
	}
	if sent > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d of these payments were also sent to Treasury to be paid there. Make sure nobody is paid twice.", sent))
	}
	p.Warnings = append(p.Warnings, sharedAccounts(lines)...)
	p.Warnings = append(p.Warnings, movedAccounts(lines)...)
}

// movedAccounts names the people whose bank account changed after their pay was approved.
func movedAccounts(lines []line) []string {
	var who []string
	for _, l := range lines {
		if l.moved && !slices.Contains(who, l.Name) {
			who = append(who, l.Name)
		}
	}
	if len(who) == 0 {
		return nil
	}
	return []string{"Bank details changed after this pay was approved: " + strings.Join(who, ", ") + ". Make sure the people asked for it before you pay."}
}

// merged adds up the payments that go to the same person the same way.
func merged(lines []line) []line {
	type key struct {
		payee  string
		mobile bool
	}
	at := map[key]int{}
	var out []line
	for _, l := range lines {
		k := key{l.payee, l.Mobile}
		if i, ok := at[k]; ok {
			out[i].Amount = out[i].Amount.Add(l.Amount)
			out[i].ids = append(out[i].ids, l.ids...)
			continue
		}
		at[k] = len(out)
		out = append(out, l)
	}
	return out
}

// sharedAccounts names different people who are paid to one account or phone.
func sharedAccounts(lines []line) []string {
	names := map[string]map[string]string{}
	var order []string
	for _, l := range lines {
		account := l.Account
		if l.Mobile {
			account = bankfile.Phone(account, "")
		}
		if names[account] == nil {
			names[account] = map[string]string{}
			order = append(order, account)
		}
		names[account][l.payee] = l.Name
	}
	var out []string
	for _, account := range order {
		if len(names[account]) < 2 {
			continue
		}
		var who []string
		for _, n := range names[account] {
			who = append(who, n)
		}
		slices.Sort(who)
		out = append(out, "The same account or phone number is used for "+strings.Join(who, ", ")+". Check it before you pay.")
	}
	return out
}

// currency is the company's own currency. Files are written in it.
func (s *Service) currency(ctx context.Context, tenantID uuid.UUID) (string, error) {
	row, err := s.orm.CompanySettings.Query().Where(companysettings.TenantID(tenantID)).First(ctx)
	if ent.IsNotFound(err) {
		return "KES", nil
	}
	if err != nil {
		return "", fmt.Errorf("bank file: company settings: %w", err)
	}
	return cmp.Or(row.DefaultCurrency, "KES"), nil
}

// payer reads the paying account from Treasury when it was chosen there. A branch code the user
// typed wins over a missing one in Treasury.
func (s *Service) payer(ctx context.Context, tenantID uuid.UUID, p Payer) (bankfile.Payer, error) {
	out := bankfile.Payer{Name: p.Name, Bank: p.Bank, Account: strings.TrimSpace(p.Account), SortCode: strings.TrimSpace(p.SortCode)}
	if p.AccountID != nil {
		accounts, err := s.treasury.ListPayingAccounts(ctx, tenantID)
		if err != nil {
			return out, fmt.Errorf("bank file: paying accounts: %w", err)
		}
		i := slices.IndexFunc(accounts, func(a treasury.BankAccount) bool { return a.ID == *p.AccountID })
		if i < 0 {
			return out, refuse.Because("That bank account is no longer in Treasury. Choose another one.")
		}
		a := accounts[i]
		out.Name, out.Bank, out.Account = a.Name, a.Bank, strings.TrimSpace(a.Number)
		out.SortCode = cmp.Or(out.SortCode, bankfile.SortCode(a.BankCode, a.BranchCode))
	}
	if out.SortCode != "" {
		if out.SortCode = bankfile.SortCode("", out.SortCode); out.SortCode == "" {
			return out, refuse.Because("The branch code of the paying account must have five digits, two for the bank and three for the branch.")
		}
	}
	return out, nil
}

// Accounts are the company's accounts to pay from, and the one last used with each template.
type Accounts struct {
	Accounts []PayingAccount  `json:"accounts"`
	Saved    map[string]Payer `json:"saved"`
}

// PayingAccount is one of the company's bank accounts.
type PayingAccount struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Bank     string    `json:"bank"`
	Account  string    `json:"account"`
	SortCode string    `json:"sort_code"`
}

// Accounts lists where a company can pay from.
func (s *Service) Accounts(ctx context.Context, tenantID uuid.UUID) (Accounts, error) {
	out := Accounts{Accounts: []PayingAccount{}}
	rows, err := s.treasury.ListPayingAccounts(ctx, tenantID)
	if err != nil {
		return out, fmt.Errorf("bank file: paying accounts: %w", err)
	}
	for _, a := range rows {
		out.Accounts = append(out.Accounts, PayingAccount{ID: a.ID, Name: a.Name, Bank: a.Bank, Account: a.Number, SortCode: bankfile.SortCode(a.BankCode, a.BranchCode)})
	}
	out.Saved, err = inherited.Load[Payer](ctx, s.orm, tenantID, payersKey)
	return out, err
}
