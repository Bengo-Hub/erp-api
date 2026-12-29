package lookups

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// HeldAsset is one asset in somebody's name, as inventory-api's register shows it. Inventory owns the
// asset and who holds it (custodian_id, the employee id); erp only reads it.
type HeldAsset struct {
	ID           uuid.UUID `json:"id"`
	AssetTag     string    `json:"asset_tag"`
	Name         string    `json:"name"`
	Model        string    `json:"model,omitempty"`
	SerialNumber string    `json:"serial_number,omitempty"`
	Location     string    `json:"location,omitempty"`
	Condition    string    `json:"condition,omitempty"`
	Status       string    `json:"status"`
	// CurrentValue is what the asset is worth now, the start of a charge when it does not come back.
	CurrentValue *float64 `json:"current_value,omitempty"`
}

// maxHeldAssets is one page of the register, far above what one person holds.
const maxHeldAssets = 100

// WithInventory sets inventory-api's address for the asset register.
func (c *Client) WithInventory(baseURL string) *Client {
	c.inventoryURL = strings.TrimRight(baseURL, "/")
	return c
}

// HeldAssets lists the assets in an employee's name that are still in use. It is never cached: a
// clearance list must show a returned laptop as returned at once.
func (c *Client) HeldAssets(ctx context.Context, tenantID, employeeID uuid.UUID) ([]HeldAsset, error) {
	if c.inventoryURL == "" {
		return nil, ErrUnavailable
	}
	url := fmt.Sprintf("%s/v1/%s/inventory/assets?custodian_id=%s&in_use=true&limit=%d", c.inventoryURL, tenantID, employeeID, maxHeldAssets)
	raw, err := c.get(ctx, url, "", tenantID)
	if err != nil {
		return nil, err
	}
	var body struct {
		Data []HeldAsset `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("lookups: assets: %w", err)
	}
	if body.Data == nil {
		body.Data = []HeldAsset{}
	}
	return body.Data, nil
}
