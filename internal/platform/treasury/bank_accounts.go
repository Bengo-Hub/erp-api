package treasury

import (
	"context"
	"encoding/json"
	"fmt"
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
