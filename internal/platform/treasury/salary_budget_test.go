package treasury

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

func TestSalaryBudget(t *testing.T) {
	tenant, outlet := uuid.New(), uuid.New()
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"budget":"4200000.00"}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "key", zap.NewNop())
	base := "/api/v1/s2s/" + tenant.String() + "/budgets/salary-budget?from=2027-01-01&to=2027-12-31"

	b, err := c.SalaryBudget(context.Background(), tenant, uuid.Nil, 2027)
	if err != nil || b.String() != "4200000" || got != base {
		t.Errorf("whole business: %s, %v, asked %s", b, err, got)
	}
	if _, err := c.SalaryBudget(context.Background(), tenant, outlet, 2027); err != nil || got != base+"&outlet_id="+outlet.String() {
		t.Errorf("one outlet: %v, asked %s", err, got)
	}
	if _, err := NewClient("", "", zap.NewNop()).SalaryBudget(context.Background(), tenant, uuid.Nil, 2027); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("without treasury: %v, want ErrNotConfigured", err)
	}
}
