package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	authclient "github.com/Bengo-Hub/shared-auth-client"

	"github.com/Bengo-Hub/erp-api/internal/platform/lookups"
)

type planWith bool

func (p planWith) HasFeature(_ context.Context, _ uuid.UUID, code string) bool {
	return bool(p) && code == fixedAssetsFeature
}

// HR and the employee see the assets in the employee's name, a colleague does not, and only somebody
// who runs exits sees what an asset is worth.
func TestHeldAssets(t *testing.T) {
	tenant, holder, login := uuid.New(), uuid.New(), uuid.New()
	asked, broken := "", false
	register := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.RequestURI()
		if broken || r.Header.Get("X-API-Key") != "key" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"data":[{"id":"%s","asset_tag":"AST-1","name":"Laptop","status":"active","current_value":45000,"purchase_cost":90000}],"total":1}`, uuid.New())
	}))
	defer register.Close()

	prev := resolveSelfEmployee
	resolveSelfEmployee = func(_ context.Context, _ uuid.UUID, subject string) (uuid.UUID, bool) {
		return holder, subject == login.String()
	}
	t.Cleanup(func() { resolveSelfEmployee = prev })

	who := holder.String()
	get := func(plan planWith, subject uuid.UUID, perms ...string) (int, string) {
		t.Helper()
		h := NewEmployeesHandler(zap.NewNop(), nil).
			WithAssets(lookups.NewClient("", "", "key", zap.NewNop()).WithInventory(register.URL+"/"), plan)
		router := chi.NewRouter()
		h.RegisterRoutes(router)
		claims := &authclient.Claims{TenantID: tenant.String(), Permissions: perms}
		claims.Subject = subject.String()
		req := httptest.NewRequest(http.MethodGet, "/hrm/employees/"+who+"/assets", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		return rec.Code, rec.Body.String()
	}

	code, body := get(true, uuid.New(), permEmployeeView)
	if code != http.StatusOK || !strings.Contains(body, `"asset_tag":"AST-1"`) || !strings.Contains(body, `"available":true`) {
		t.Fatalf("HR: %d %s", code, body)
	}
	if strings.Contains(body, "45000") || strings.Contains(body, "90000") {
		t.Errorf("HR without exits sees amounts: %s", body)
	}
	want := "/v1/" + tenant.String() + "/inventory/assets?custodian_id=" + holder.String() + "&in_use=true"
	if !strings.HasPrefix(asked, want) {
		t.Errorf("asked %s, want %s", asked, want)
	}
	if code, body = get(true, uuid.New(), permExitView, permExitManage); code != http.StatusOK || !strings.Contains(body, "45000") || strings.Contains(body, "90000") {
		t.Errorf("exit manager: %d %s", code, body)
	}
	if code, body = get(true, login); code != http.StatusOK || strings.Contains(body, "45000") {
		t.Errorf("the holder: %d %s", code, body)
	}
	if code, body = get(true, uuid.New()); code != http.StatusNotFound {
		t.Errorf("a colleague: %d %s", code, body)
	}
	who, asked = "me", ""
	if code, body = get(true, login); code != http.StatusOK || !strings.HasPrefix(asked, want) || strings.Contains(body, "45000") {
		t.Errorf("own things: %d %s, asked %s", code, body, asked)
	}
	if code, body = get(true, uuid.New(), permEmployeeView); code != http.StatusForbidden {
		t.Errorf("a login without an employee record: %d %s", code, body)
	}
	who = holder.String()
	asked = ""
	if code, body = get(false, uuid.New(), permEmployeeView); code != http.StatusOK || !strings.Contains(body, `"available":false`) || asked != "" {
		t.Errorf("a plan without assets: %d %s, asked %q", code, body, asked)
	}
	broken = true
	if code, body = get(true, uuid.New(), permEmployeeView); code != http.StatusBadGateway {
		t.Errorf("a register that refuses must not look like an empty list: %d %s", code, body)
	}
}
