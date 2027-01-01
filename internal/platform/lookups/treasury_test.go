package lookups

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Treasury is asked as a service, once per list and company, and only accounts a loan can sit on
// are offered.
func TestTreasuryLists(t *testing.T) {
	tenant, calls := uuid.New(), map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.URL.Path]++
		if r.Header.Get("X-API-Key") != "key" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s: not asked as a service", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v1/s2s/" + tenant.String() + "/accounts":
			_, _ = w.Write([]byte(`{"accounts":[{"account_code":"1420","account_name":"Staff Receivables","account_type":"asset"},
				{"account_code":"2540","account_name":"Third-party Deductions Payable","account_type":"liability"},
				{"account_code":"6000","account_name":"Salaries & Wages","account_type":"expense"}]}`))
		case "/api/v1/s2s/" + tenant.String() + "/cost-centers":
			_, _ = w.Write([]byte(`{"cost_centers":[{"id":"c1","name":"Operations","code":"OPS"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := NewClient("", srv.URL, "key", zap.NewNop())

	for range 2 {
		accounts, err := c.LoanAccounts(context.Background(), tenant)
		if err != nil || len(accounts) != 2 || accounts[0] != (Option{Value: "1420", Label: "1420 Staff Receivables"}) || accounts[1].Value != "2540" {
			t.Fatalf("accounts %+v, %v", accounts, err)
		}
		centres, err := c.CostCenters(context.Background(), tenant)
		if err != nil || len(centres) != 1 || centres[0] != (Option{Value: "c1", Label: "Operations (OPS)"}) {
			t.Fatalf("cost centres %+v, %v", centres, err)
		}
	}
	for path, n := range calls {
		if n != 1 {
			t.Errorf("%s was asked %d times", path, n)
		}
	}
	if _, err := c.LoanAccounts(context.Background(), uuid.New()); err == nil {
		t.Error("a refusal must be an error")
	}
}
