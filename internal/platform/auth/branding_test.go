package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// The tax PIN of a company is on its papers and never in the branding anybody can read.
func TestCompanyTaxPIN(t *testing.T) {
	down := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/tenants/by-slug/acme", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"Acme Limited","slug":"acme","metadata":{"address":"Market Street","kra_pin":"SHOULD-NOT-BE-READ"}}`))
	})
	mux.HandleFunc("GET /api/v1/s2s/acme/tax-identity", func(w http.ResponseWriter, r *http.Request) {
		if down || r.Header.Get("X-API-Key") != "service" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"name":"Acme Limited","tax_pin":"P000000001X"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()
	c := NewBrandingClient(srv.URL, nil, zap.NewNop()).WithServiceKey("service")

	company, err := c.Company(ctx, "acme")
	if err != nil || company.KraPin != "P000000001X" || company.Address != "Market Street" {
		t.Fatalf("company = %+v, %v", company, err)
	}
	if body, _ := json.Marshal(company); strings.Contains(string(body), "P000000001X") {
		t.Errorf("the PIN leaves with the branding: %s", body)
	}
	public, err := c.GetBySlug(ctx, "acme")
	if err != nil || public.KraPin != "" {
		t.Errorf("public branding = %+v, %v", public, err)
	}

	// A paper is still printed when auth-api does not tell the PIN; whoever needs it gets the error.
	down = true
	if company, err = c.Company(ctx, "acme"); err != nil || company.Name != "Acme Limited" || company.KraPin != "" {
		t.Errorf("company without an answer = %+v, %v", company, err)
	}
	if pin, err := c.TaxPIN(ctx, "acme"); err == nil {
		t.Errorf("no answer gave the PIN %q without an error", pin)
	}
}
