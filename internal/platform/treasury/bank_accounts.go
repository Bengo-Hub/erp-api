package treasury

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// BankAccount is one of the company's own accounts. Treasury owns these records.
type BankAccount struct {
	ID         uuid.UUID `json:"id"`
	Type       string    `json:"account_type"` // bank | mobile_money | cash | gateway | sacco | ...
	Name       string    `json:"account_name"`
	Bank       string    `json:"bank_name"`
	Number     string    `json:"account_number"`
	Branch     string    `json:"bank_branch"`
	BankCode   string    `json:"bank_code"`         // Kenyan clearing code of the bank
	BranchCode string    `json:"local_branch_code"` // Kenyan clearing code of the branch
	Currency   string    `json:"currency"`
	Personal   bool      `json:"personal"`
	Active     bool      `json:"is_active"`
}

// ErrAccountExists is returned when Treasury holds another account with the same number.
var ErrAccountExists = errors.New("treasury: an account with this number exists")

// SetClearingCodes saves the clearing codes of one of the company's bank accounts.
func (c *Client) SetClearingCodes(ctx context.Context, tenantID, accountID uuid.UUID, bankCode, branchCode string) error {
	if !c.enabled {
		return ErrNotConfigured
	}
	resp, err := c.sc.Put(ctx, fmt.Sprintf("/api/v1/s2s/%s/bank-accounts/%s/clearing-codes", tenantID, accountID),
		map[string]string{"bank_code": bankCode, "local_branch_code": branchCode}, map[string]string{"X-API-Key": c.apiKey})
	if err != nil {
		return fmt.Errorf("treasury: set clearing codes: %w", err)
	}
	if !resp.IsSuccess() {
		return fmt.Errorf("treasury: set clearing codes: status %d", resp.StatusCode)
	}
	return nil
}

// CreateBankAccount adds a bank account of the company. Treasury gives it a ledger account of its own.
func (c *Client) CreateBankAccount(ctx context.Context, tenantID uuid.UUID, a BankAccount) (uuid.UUID, error) {
	if !c.enabled {
		return uuid.Nil, ErrNotConfigured
	}
	resp, err := c.sc.Post(ctx, fmt.Sprintf("/api/v1/s2s/%s/bank-accounts", tenantID), map[string]string{
		"account_type": "bank", "account_name": a.Name, "bank_name": a.Bank, "account_number": a.Number,
		"bank_code": a.BankCode, "local_branch_code": a.BranchCode, "currency": a.Currency,
	}, map[string]string{"X-API-Key": c.apiKey})
	if err != nil {
		return uuid.Nil, fmt.Errorf("treasury: add bank account: %w", err)
	}
	if resp.StatusCode == http.StatusConflict {
		return uuid.Nil, ErrAccountExists
	}
	if !resp.IsSuccess() {
		return uuid.Nil, fmt.Errorf("treasury: add bank account: status %d", resp.StatusCode)
	}
	var made BankAccount
	if err := json.Unmarshal(resp.Body, &made); err != nil {
		return uuid.Nil, fmt.Errorf("treasury: add bank account: %w", err)
	}
	if made.ID == uuid.Nil {
		return uuid.Nil, errors.New("treasury: add bank account: no id in the answer")
	}
	return made.ID, nil
}

// ListPayingAccounts returns the company's active bank accounts that have an account number.
func (c *Client) ListPayingAccounts(ctx context.Context, tenantID uuid.UUID) ([]BankAccount, error) {
	if !c.enabled {
		return nil, nil
	}
	raw, err := c.getRaw(ctx, fmt.Sprintf("%s/api/v1/s2s/%s/bank-accounts", c.baseURL, tenantID))
	if err != nil {
		return nil, err
	}
	var body struct {
		Accounts []BankAccount `json:"bank_accounts"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("treasury: read bank accounts: %w", err)
	}
	out := make([]BankAccount, 0, len(body.Accounts))
	for _, a := range body.Accounts {
		if a.Active && !a.Personal && strings.TrimSpace(a.Number) != "" && (a.Type == "" || a.Type == "bank" || a.Type == "sacco") {
			out = append(out, a)
		}
	}
	return out, nil
}
