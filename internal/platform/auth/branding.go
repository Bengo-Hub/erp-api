// Package auth is a service-to-service client for auth-api. auth-api is the SoT for tenant
// identity + branding; erp-api only READS branding through this Redis-cached read-through
// (GET /api/v1/tenants/by-slug/{slug}, public). The company's tax PIN is not public, so it comes from
// a service route (GET /api/v1/s2s/{tenant}/tax-identity). erp-api never owns or mutates either.
package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	sharedcache "github.com/Bengo-Hub/cache"
	"go.uber.org/zap"
)

// brandingTTL is long because a change in auth-api clears the entry (Forget).
const brandingTTL = 6 * time.Hour

// Branding is the subset of the auth-api tenant payload the ERP surfaces (login page +
// careers portal + PDF/report headers). Unknown fields are ignored.
type Branding struct {
	Name           string `json:"name"`
	Slug           string `json:"slug"`
	LogoURL        string `json:"logo_url"`
	PrimaryColor   string `json:"primary_color"`
	SecondaryColor string `json:"secondary_color"`
	AccentColor    string `json:"accent_color"`
	// KraPin is filled by Company only and never sent out: the login page serves a Branding to anybody.
	KraPin       string `json:"-"`
	Address      string `json:"address"`
	ContactEmail string `json:"contact_email"`
	ContactPhone string `json:"contact_phone"`
}

// Contact is how to reach the company on paper: phone and e-mail, as far as they are known.
func (b *Branding) Contact() string {
	parts := make([]string, 0, 2)
	for _, v := range []string{b.ContactPhone, b.ContactEmail} {
		if v = strings.TrimSpace(v); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, "  |  ")
}

// rawTenant mirrors the auth-api by-slug payload shape: brand colours live under brand_colors
// and the address under metadata (NOT as flat fields), so a flat decode yields empty
// colours. We also accept flat fields as a fallback for older payloads.
type rawTenant struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	LogoURL     string `json:"logo_url"`
	BrandColors struct {
		Primary   string `json:"primary"`
		Secondary string `json:"secondary"`
		Accent    string `json:"accent"`
	} `json:"brand_colors"`
	Metadata struct {
		Address      string `json:"address"`
		ContactEmail string `json:"contact_email"`
		ContactPhone string `json:"contact_phone"`
	} `json:"metadata"`
	// Flat fallbacks.
	PrimaryColor   string `json:"primary_color"`
	SecondaryColor string `json:"secondary_color"`
	Address        string `json:"address"`
	ContactEmail   string `json:"contact_email"`
	ContactPhone   string `json:"contact_phone"`
}

func (r rawTenant) toBranding(slug string) *Branding {
	pick := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	b := &Branding{
		Name:           r.Name,
		Slug:           pick(r.Slug, slug),
		LogoURL:        r.LogoURL,
		PrimaryColor:   pick(r.BrandColors.Primary, r.PrimaryColor),
		SecondaryColor: pick(r.BrandColors.Secondary, r.SecondaryColor),
		AccentColor:    r.BrandColors.Accent,
		Address:        pick(r.Metadata.Address, r.Address),
		ContactEmail:   pick(r.Metadata.ContactEmail, r.ContactEmail),
		ContactPhone:   pick(r.Metadata.ContactPhone, r.ContactPhone),
	}
	return b
}

// BrandingClient fetches tenant branding from auth-api with a shared cache-aside
// read-through (github.com/Bengo-Hub/cache). The cache may be nil (cache off).
type BrandingClient struct {
	baseURL string
	key     string // INTERNAL_SERVICE_KEY, for the tax PIN
	http    *http.Client
	cache   *sharedcache.Aside
	log     *zap.Logger
}

// NewBrandingClient builds the read-through branding client. cache may be nil (cache off).
func NewBrandingClient(baseURL string, cache *sharedcache.Aside, log *zap.Logger) *BrandingClient {
	return &BrandingClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 8 * time.Second},
		cache:   cache,
		log:     log.Named("auth.branding"),
	}
}

// WithServiceKey lets the client read what auth-api tells services only: the tax PIN.
func (c *BrandingClient) WithServiceKey(key string) *BrandingClient {
	c.key = key
	return c
}

// Forget drops what is remembered of a company, so its next document shows the name, logo, address and
// tax PIN it has now.
func (c *BrandingClient) Forget(ctx context.Context, slug string) {
	if c != nil && slug != "" {
		c.cache.Invalidate(ctx, brandingKey(slug), taxPINKey(slug))
	}
}

func taxPINKey(slug string) string { return sharedcache.Key("erp", "tax-pin", slug) }

// Company is the branding of a company with its tax PIN, for the papers it gives out. Without the PIN,
// because nobody entered it or auth-api did not answer, the papers go without that line.
func (c *BrandingClient) Company(ctx context.Context, slug string) (*Branding, error) {
	b, err := c.GetBySlug(ctx, slug)
	if err != nil || b == nil {
		return b, err
	}
	pin, err := c.TaxPIN(ctx, slug)
	if err != nil {
		c.log.Warn("the tax PIN of a company is missing on a document", zap.String("slug", slug), zap.Error(err))
	}
	out := *b
	out.KraPin = pin
	return &out, nil
}

// TaxPIN is the KRA PIN of a company, empty while nobody has entered it.
func (c *BrandingClient) TaxPIN(ctx context.Context, slug string) (string, error) {
	if slug == "" || c.baseURL == "" || c.key == "" {
		return "", nil
	}
	if c.cache == nil {
		return c.fetchTaxPIN(ctx, slug)
	}
	return sharedcache.GetOrSet(ctx, c.cache, taxPINKey(slug), brandingTTL, func(ctx context.Context) (string, error) {
		return c.fetchTaxPIN(ctx, slug)
	})
}

func (c *BrandingClient) fetchTaxPIN(ctx context.Context, slug string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/s2s/"+url.PathEscape(slug)+"/tax-identity", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-API-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("auth tax identity: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("auth tax identity: HTTP %d", resp.StatusCode)
	}
	var who struct {
		TaxPIN string `json:"tax_pin"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&who); err != nil {
		return "", fmt.Errorf("auth tax identity: %w", err)
	}
	return who.TaxPIN, nil
}

// "branding2" leaves entries cached under the old flat decode (empty brand colours) behind.
func brandingKey(slug string) string { return sharedcache.Key("erp", "branding2", slug) }

// GetBySlug returns branding for a tenant slug, serving from the shared cache when warm
// and falling back to the auth-api public endpoint (then caching). Returns (nil, nil)
// when not found.
func (c *BrandingClient) GetBySlug(ctx context.Context, slug string) (*Branding, error) {
	if slug == "" {
		return nil, nil
	}
	if c.cache != nil {
		b, err := sharedcache.GetOrSet(ctx, c.cache, brandingKey(slug), brandingTTL, func(ctx context.Context) (*Branding, error) {
			return c.fetch(ctx, slug)
		})
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	return c.fetch(ctx, slug)
}

// fetch reads branding directly from the auth-api public by-slug endpoint.
func (c *BrandingClient) fetch(ctx context.Context, slug string) (*Branding, error) {
	if c.baseURL == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/tenants/by-slug/"+url.PathEscape(slug), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("auth branding: fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("auth branding: status %d", resp.StatusCode)
	}
	var raw rawTenant
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("auth branding: decode: %w", err)
	}
	return raw.toBranding(slug), nil
}
