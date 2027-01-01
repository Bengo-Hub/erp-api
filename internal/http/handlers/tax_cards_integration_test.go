package handlers

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	authclient "github.com/Bengo-Hub/shared-auth-client"

	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings/payrolltest"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
)

// HR completes and sends the cards of a year; an employee opens their own once it is complete, and
// nobody else's.
func TestIntegration_TaxCardRoutes(t *testing.T) {
	client, ctx := handlersTestClient(t), context.Background()
	tenant, annLogin, benLogin := uuid.New(), uuid.New(), uuid.New()
	client.AuthTenant.Create().SetID(tenant).SetName("Acme Ltd").SetSlug("acme-" + tenant.String()[:8]).SaveX(ctx)
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	person := func(name string, joined time.Time) uuid.UUID {
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetLastName("Doe").SetEmail(name + "@example.com").SetPinNo("A00").SaveX(ctx)
		client.HRDetails.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetDateJoined(joined).SaveX(ctx)
		client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetPaymentPeriod(month).SetPayrollStatus("complete").SetApprovalStatus("approved").
			SetGrossPay(decimal.NewFromInt(50000)).SetTaxablePay(decimal.NewFromInt(50000)).SetNetPay(decimal.NewFromInt(40000)).SaveX(ctx)
		return e.ID
	}
	ann, ben := person("Ann", month), person("Ben", month.AddDate(0, -1, 0)) // Ben's November is missing

	set := payrollsettings.NewService(client, uuid.New())
	payrolltest.SeedPlatform(ctx, t, client, set)
	cards := taxcards.NewService(client, set)
	documents := NewDocumentsHandler(zap.NewNop(), client, nil, payroll.NewService(client, set), &docs.DocumentService{}, nil)
	mail := payemails.NewService(client, zap.NewNop(), employees.NewService(client), set, NewPayEmailFiles(documents, nil, cards), "erp")

	prev := resolveSelfEmployee
	resolveSelfEmployee = func(_ context.Context, _ uuid.UUID, subject string) (uuid.UUID, bool) {
		id, ok := map[string]uuid.UUID{annLogin.String(): ann, benLogin.String(): ben}[subject]
		return id, ok
	}
	t.Cleanup(func() { resolveSelfEmployee = prev })
	var claims *authclient.Claims
	as := func(user uuid.UUID, codes ...string) {
		claims = &authclient.Claims{TenantID: tenant.String(), Permissions: codes}
		claims.Subject = user.String()
	}
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		})
	})
	NewTaxCardsHandler(zap.NewNop(), cards, mail, set, documents).RegisterRoutes(router)
	srv := httptest.NewServer(router)
	defer srv.Close()
	call := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		code, out := doJSON(t, method, srv.URL+"/hrm/payroll/tax-cards"+path, body)
		if code != want {
			t.Fatalf("%s %s = %d %v, want %d", method, path, code, out, want)
		}
		return out
	}
	pdf := func(path string) {
		t.Helper()
		resp, err := http.Get(srv.URL + "/hrm/payroll/tax-cards" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if body, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || !bytes.HasPrefix(body, []byte("%PDF")) {
			t.Errorf("GET %s = %d %.80q, want a PDF", path, resp.StatusCode, body)
		}
	}

	as(uuid.New(), permPayrollView)
	got := call(200, "GET", "?year=2026", nil)
	counts, _ := got["counts"].(map[string]any)
	if got["total"] != 2.0 || counts["ready"] != 1.0 || counts["missing"] != 1.0 || got["filing_deadline"] != "2027-04-30" {
		t.Errorf("list = %v", got)
	}
	if got := call(200, "GET", "?year=2026&state=missing", nil); got["total"] != 1.0 {
		t.Errorf("only the incomplete = %v", got)
	}
	call(400, "GET", "?year=soon", nil)
	pdf("/" + ben.String() + "/pdf?year=2026") // a draft, for HR
	november := map[string]any{"basic": 50000, "pension": 3000, "housing_levy": 750, "shif": 1375, "paye": 5845.85}
	entry := map[string]any{"year": 2026, "people": []any{map[string]any{"employee_id": ben, "months": map[string]any{"11": november}}}}
	call(403, "PUT", "/earlier-months", entry)
	call(403, "POST", "/send", map[string]any{"year": 2026, "employee_ids": []any{ann}})

	as(benLogin)
	if card, _ := call(200, "GET", "/me?year=2026", nil)["card"].(map[string]any); card["ready"] != false {
		t.Errorf("own card = %v", card)
	}
	call(409, "GET", "/me/pdf?year=2026", nil)
	call(403, "GET", "?year=2026", nil)
	call(403, "GET", "/"+ann.String()+"?year=2026", nil)
	call(403, "GET", "/"+ann.String()+"/pdf?year=2026", nil)

	as(uuid.New(), permPayrollView, permPayrollManage)
	call(200, "PUT", "/earlier-months", entry)
	call(400, "PUT", "/earlier-months", map[string]any{"year": 2026, "people": []any{map[string]any{"employee_id": ben, "months": map[string]any{"12": november}}}})
	if got := call(200, "POST", "/send", map[string]any{"year": 2026, "employee_ids": []any{ann, ben}}); got["scheduled"] != 2.0 {
		t.Errorf("sent = %v", got)
	}
	call(400, "POST", "/send", map[string]any{"year": 2026, "kind": "payslip", "employee_ids": []any{ann}})
	mail.SendDue(ctx)
	rows, _ := call(200, "GET", "?year=2026", nil)["data"].([]any)
	for _, r := range rows {
		last, _ := r.(map[string]any)["last_email"].(map[string]any)
		if fmt.Sprint(last["status"]) != "sending" {
			t.Errorf("last e-mail = %v, want it with its PDF on the way", last)
		}
	}

	as(benLogin)
	pdf("/me/pdf?year=2026")
	call(200, "POST", "/me/filed", map[string]any{"year": 2026, "filed": true})
	if card, _ := call(200, "GET", "/me?year=2026", nil)["card"].(map[string]any); card["ready"] != true || card["filed_at"] == nil {
		t.Errorf("own card after filing = %v", card)
	}
	if got := call(200, "GET", "/me?year=2020", nil); got["card"] != nil {
		t.Errorf("a year without pay = %v", got)
	}
	as(uuid.New())
	call(403, "GET", "/me?year=2026", nil)
}
