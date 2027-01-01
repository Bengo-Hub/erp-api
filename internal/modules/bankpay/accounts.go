package bankpay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/bankfile"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

// accountNumber is an account number without the spaces and dashes people type in it.
func accountNumber(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' {
			return -1
		}
		return unicode.ToUpper(r)
	}, s)
}

// SaveAccount keeps what was typed about a paying account in Treasury, which owns the company's accounts.
// An account Treasury knows only gets its clearing codes; another one is added there. Templates that kept a
// copy of the account then use the one in Treasury.
func (s *Service) SaveAccount(ctx context.Context, tenantID uuid.UUID, p Payer) (PayingAccount, error) {
	code := bankfile.SortCode("", p.SortCode)
	if len(code) != 5 {
		return PayingAccount{}, refuse.Because("The branch code must have five digits, two for the bank and three for the branch.")
	}
	accounts, err := s.treasury.ListPayingAccounts(ctx, tenantID)
	if err != nil {
		return PayingAccount{}, fmt.Errorf("bank file: paying accounts: %w", err)
	}
	number := accountNumber(p.Account)
	i := slices.IndexFunc(accounts, func(a treasury.BankAccount) bool {
		if p.AccountID != nil {
			return a.ID == *p.AccountID
		}
		return number != "" && accountNumber(a.Number) == number
	})
	var a treasury.BankAccount
	switch {
	case i >= 0:
		a = accounts[i]
		if err := s.treasury.SetClearingCodes(ctx, tenantID, a.ID, code[:2], code[2:]); err != nil {
			return PayingAccount{}, err
		}
	case p.AccountID != nil:
		return PayingAccount{}, refuse.Because("That bank account is no longer in Treasury. Choose another one.")
	default:
		a = treasury.BankAccount{Name: strings.TrimSpace(p.Name), Bank: strings.TrimSpace(p.Bank), Number: number, BankCode: code[:2], BranchCode: code[2:], Currency: "KES"}
		if a.Name == "" || a.Bank == "" || a.Number == "" {
			return PayingAccount{}, refuse.Because("Fill in the name of the account, the bank and the account number.")
		}
		a.ID, err = s.treasury.CreateBankAccount(ctx, tenantID, a)
		if errors.Is(err, treasury.ErrAccountExists) {
			return PayingAccount{}, refuse.Because("An account with this number exists already in Treasury, but it is switched off or not a bank account.")
		}
		if err != nil {
			return PayingAccount{}, err
		}
	}

	saved, err := inherited.Load[Payer](ctx, s.orm, tenantID, payersKey)
	if err != nil {
		return PayingAccount{}, err
	}
	changed := false
	for template, was := range saved {
		if was.AccountID != nil && *was.AccountID == a.ID || was.AccountID == nil && accountNumber(was.Account) == accountNumber(a.Number) {
			saved[template], changed = Payer{AccountID: &a.ID}, true
		}
	}
	if changed {
		if err := inherited.Save(ctx, s.orm, tenantID, payersKey, saved); err != nil {
			return PayingAccount{}, err
		}
	}
	return PayingAccount{ID: a.ID, Name: a.Name, Bank: a.Bank, Account: a.Number, SortCode: code}, nil
}
