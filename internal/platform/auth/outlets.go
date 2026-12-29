package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// Outlet is one of a tenant's outlets as auth-api lists it.
type Outlet struct {
	ID       string `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	UseCase  string `json:"use_case"`
	Timezone string `json:"timezone"`
	IsHQ     bool   `json:"is_hq"`
	Status   string `json:"status"`
}

// Outlets reads a tenant's outlets (by slug) from auth-api, uncached.
func (d *MemberDirectory) Outlets(ctx context.Context, tenantSlug string) ([]Outlet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/api/v1/tenants/"+url.PathEscape(tenantSlug)+"/outlets", nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("auth outlets: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("auth outlets: HTTP %d", resp.StatusCode)
	}
	var out []Outlet
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("auth outlets: %w", err)
	}
	return out, nil
}
