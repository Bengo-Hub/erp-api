// Package lookups is a thin cross-service read client for cost-allocation reference data the
// payroll component forms need: PROJECTS (owned by projects-api) and COST-CENTERS (owned by
// treasury-api). Per feedback_service_data_ownership the ERP never stores these masters — it
// reads them live over S2S.
//
// Auth: neither projects-api's GET /api/v1/{tenant}/projects nor treasury-api's
// GET /api/v1/{tenant}/cost-centers expose a dedicated X-API-Key S2S route (audited
// 2026-06-27) — both are JWT + RBAC gated. So this client FORWARDS the caller's own Bearer
// JWT (the user is already authenticated + tenant-scoped) and additionally sends the shared
// INTERNAL_SERVICE_KEY as X-API-Key for defense-in-depth. Responses are cached briefly.
//
// IMPORTANT (no-fabricated-paths rule, ref reference_kra_etims_gavaconnect): the two paths
// above are the REAL list endpoints confirmed in projects-api/treasury-api source. When a
// base URL is not configured or the upstream call fails, the handler falls back to distinct
// values already present on existing ERP records instead of inventing an endpoint.
package lookups

import (
	"context"
	"encoding/json"
	"fmt"
	sharedcache "github.com/Bengo-Hub/cache"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Option is a normalized {value,label} lookup row the UI combobox consumes.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Client fetches projects + cost-centers from their owning services, forwarding the caller JWT.
type Client struct {
	projectsURL  string
	treasuryURL  string
	inventoryURL string // asset register (assets.go)
	apiKey       string
	httpc        *http.Client
	log          *zap.Logger

	// cache is a bounded LRU (the old map never dropped expired keys).
	cache *sharedcache.Local[string, []Option]
}

// NewClient builds the lookups client. Empty base URLs disable the corresponding lookup
// (Projects/CostCenters return ErrUnavailable so the caller can fall back to ERP-derived values).
func NewClient(projectsURL, treasuryURL, apiKey string, log *zap.Logger) *Client {
	return &Client{
		projectsURL: strings.TrimRight(projectsURL, "/"),
		treasuryURL: strings.TrimRight(treasuryURL, "/"),
		apiKey:      apiKey,
		httpc:       &http.Client{Timeout: 8 * time.Second},
		log:         log.Named("lookups.client"),
		cache:       sharedcache.NewLocal[string, []Option](2048, 60*time.Second),
	}
}

// ErrUnavailable signals the upstream service is not configured (caller should fall back).
var ErrUnavailable = fmt.Errorf("lookups: upstream service not configured")

// ProjectsEnabled reports whether the projects-service base URL is configured.
func (c *Client) ProjectsEnabled() bool { return c.projectsURL != "" }

// TreasuryEnabled reports whether the treasury base URL is configured.
func (c *Client) TreasuryEnabled() bool { return c.treasuryURL != "" }

// Projects returns the tenant's projects from projects-api (GET /api/v1/{tenant}/projects),
// normalized to {value:id,label:name}. bearer is the caller's raw JWT (without the "Bearer "
// prefix) forwarded for auth.
func (c *Client) Projects(ctx context.Context, tenantID uuid.UUID, bearer string) ([]Option, error) {
	if c.projectsURL == "" {
		return nil, ErrUnavailable
	}
	key := "proj:" + tenantID.String()
	if v, ok := c.cached(key); ok {
		return v, nil
	}
	// Shared pagination clamps limit to MaxLimit=100 — a single big-limit fetch is silently
	// truncated, so page until a short page.
	const pageSize = 100
	var opts []Option
	for page := 1; ; page++ {
		url := fmt.Sprintf("%s/api/v1/%s/projects?limit=%d&page=%d", c.projectsURL, tenantID.String(), pageSize, page)
		raw, err := c.get(ctx, url, bearer, tenantID)
		if err != nil {
			return nil, err
		}
		pageOpts := normalize(raw, "name")
		opts = append(opts, pageOpts...)
		if len(pageOpts) < pageSize {
			break
		}
	}
	c.store(key, opts)
	return opts, nil
}

// CostCenters returns the tenant's active cost centers from treasury-api as {value:id,
// label:name (code)}. It asks as a service: HR staff pick cost centers without a role in treasury.
func (c *Client) CostCenters(ctx context.Context, tenantID uuid.UUID) ([]Option, error) {
	return c.fromTreasury(ctx, tenantID, "cost-centers?active_only=true", normalizeCostCenters)
}

// LoanAccounts returns the ledger accounts staff loans can be booked on, the tenant's asset and
// liability accounts, as {value:code, label:code name}.
func (c *Client) LoanAccounts(ctx context.Context, tenantID uuid.UUID) ([]Option, error) {
	return c.fromTreasury(ctx, tenantID, "accounts?active=true", normalizeLoanAccounts)
}

func (c *Client) fromTreasury(ctx context.Context, tenantID uuid.UUID, path string, options func(json.RawMessage) []Option) ([]Option, error) {
	if c.treasuryURL == "" {
		return nil, ErrUnavailable
	}
	key := path + ":" + tenantID.String()
	if v, ok := c.cached(key); ok {
		return v, nil
	}
	raw, err := c.get(ctx, fmt.Sprintf("%s/api/v1/s2s/%s/%s", c.treasuryURL, tenantID, path), "", tenantID)
	if err != nil {
		return nil, err
	}
	opts := options(raw)
	c.store(key, opts)
	return opts, nil
}

func (c *Client) get(ctx context.Context, url, bearer string, tenantID uuid.UUID) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// projects-api resolves the tenant from X-Tenant-ID (not the path); without it every lookup
	// answered 400 and silently fell back to the local id-only list.
	req.Header.Set("X-Tenant-ID", tenantID.String())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if c.apiKey != "" {
		req.Header.Set("X-API-Key", c.apiKey)
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookups: GET %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lookups: GET %s: status %d", url, resp.StatusCode)
	}
	return json.RawMessage(body), nil
}

// listEnvelope tolerates the common response shapes: {data:[...]}, {results:[...]},
// {cost_centers:[...]}, {accounts:[...]} or a bare [...] array.
type listEnvelope struct {
	Data        []map[string]any `json:"data"`
	Results     []map[string]any `json:"results"`
	CostCenters []map[string]any `json:"cost_centers"`
	Accounts    []map[string]any `json:"accounts"`
}

func extractRows(raw json.RawMessage) []map[string]any {
	var env listEnvelope
	if err := json.Unmarshal(raw, &env); err == nil {
		switch {
		case len(env.Data) > 0:
			return env.Data
		case len(env.Results) > 0:
			return env.Results
		case len(env.CostCenters) > 0:
			return env.CostCenters
		case len(env.Accounts) > 0:
			return env.Accounts
		}
	}
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr
	}
	return nil
}

func normalize(raw json.RawMessage, labelKey string) []Option {
	rows := extractRows(raw)
	out := make([]Option, 0, len(rows))
	for _, r := range rows {
		id := strVal(r["id"])
		if id == "" {
			continue
		}
		label := strVal(r[labelKey])
		if label == "" {
			label = id
		}
		out = append(out, Option{Value: id, Label: label})
	}
	return out
}

func normalizeCostCenters(raw json.RawMessage) []Option {
	rows := extractRows(raw)
	out := make([]Option, 0, len(rows))
	for _, r := range rows {
		id := strVal(r["id"])
		if id == "" {
			continue
		}
		name := strVal(r["name"])
		code := strVal(r["code"])
		label := name
		if label == "" {
			label = id
		}
		if code != "" {
			label = fmt.Sprintf("%s (%s)", label, code)
		}
		out = append(out, Option{Value: id, Label: label})
	}
	return out
}

func normalizeLoanAccounts(raw json.RawMessage) []Option {
	out := []Option{}
	for _, r := range extractRows(raw) {
		code, kind := strVal(r["account_code"]), strVal(r["account_type"])
		if code == "" || (kind != "asset" && kind != "liability") {
			continue
		}
		out = append(out, Option{Value: code, Label: strings.TrimSpace(code + " " + strVal(r["account_name"]))})
	}
	return out
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func (c *Client) cached(key string) ([]Option, bool) { return c.cache.Get(key) }

func (c *Client) store(key string, opts []Option) { c.cache.Set(key, opts) }
