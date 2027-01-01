package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	authclient "github.com/Bengo-Hub/shared-auth-client"

	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/payemail"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
)

// The page "E-mail pay slips" from its first load to the sent e-mail, with the real files.
func TestIntegration_PayEmailRoutes(t *testing.T) {
	client, ctx := handlersTestClient(t), context.Background()
	tenant := uuid.New()
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	client.AuthTenant.Create().SetID(tenant).SetName("Acme Ltd").SetSlug("acme").SaveX(ctx)
	ann := client.Employee.Create().SetTenantID(tenant).SetFirstName("Ann").SetLastName("Doe").SetEmployeeNumber("ACME/001").SetEmail("ann@example.com").SaveX(ctx)
	slip := client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(ann.ID).SetPaymentPeriod(month).SetPayrollStatus("complete").
		SetApprovalStatus("approved").SetNumber("PAY-0001").SetGrossPay(decimal.NewFromInt(20000)).SetNetPay(decimal.NewFromInt(18000)).SaveX(ctx)
	work := client.CasualPayment.Create().SetTenantID(tenant).SetWorkerName("Pat <Painter>").SetTaskDescription("Painting").
		SetSettlementMode(casualpayment.SettlementModeDirectPayout).SetWageType(casualpayment.WageTypeDailyWages).SetPayrollMonth(month).
		SetQuantity(decimal.NewFromInt(2)).SetRate(decimal.NewFromInt(1750)).SetAmount(decimal.NewFromInt(3500)).
		SetPaymentOption("mobile_money").SetStatus(casualpayment.StatusApproved).SaveX(ctx)

	staff, set := employees.NewService(client), payrollsettings.NewService(client, uuid.New())
	pay := payroll.NewService(client, set)
	documents := NewDocumentsHandler(zap.NewNop(), client, nil, pay, &docs.DocumentService{}, nil)
	files := NewPayEmailFiles(documents, nil, taxcards.NewService(client, set))
	svc := payemails.NewService(client, zap.NewNop(), staff, set, files, "erp")
	documents.WithPayEmails(svc)
	h := NewPayEmailsHandler(zap.NewNop(), client, svc)

	server := func(claims *authclient.Claims) *httptest.Server {
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
			})
		})
		h.RegisterRoutes(r)
		r.Post("/hrm/payroll/email-payslips", documents.EmailPayslips)
		s := httptest.NewServer(r)
		t.Cleanup(s.Close)
		return s
	}
	srv := server(&authclient.Claims{TenantID: tenant.String(), IsPlatformOwner: true})
	call := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		code, out := doJSON(t, method, srv.URL+"/hrm/payroll/pay-emails"+path, body)
		if code != want {
			t.Fatalf("%s %s = %d %v, want %d", method, path, code, out, want)
		}
		return out
	}

	if got := call(200, "GET", "/recipients?payment_period=2026-12", nil); got["total"] != 2.0 {
		t.Errorf("recipients = %v", got)
	}
	if got := call(200, "GET", "/recipients?payment_period=2026-12&kind=payslip&search=ann", nil); got["total"] != 1.0 {
		t.Errorf("searched recipients = %v", got)
	}
	call(400, "GET", "/recipients", nil)
	call(400, "GET", "/recipients?payment_period=2026-12&kind=poem", nil)
	call(400, "GET", "?from=yesterday", nil)
	call(400, "POST", "", map[string]any{"items": []any{}})
	call(400, "PUT", "/address", map[string]any{"kind": "casual_payment", "id": work.ID, "email": "nowhere"})
	call(200, "PUT", "/address", map[string]any{"kind": "casual_payment", "id": work.ID, "email": "pat@example.com"})

	// The preview takes words that are not saved yet, for each way of working.
	shown := call(200, "POST", "/preview", map[string]any{"kind": "payslip", "employment_type": "casual"})
	if m := fmt.Sprint(shown["message"]); !strings.Contains(m, "Thank you for the work you did with us") {
		t.Errorf("text for a casual worker = %q", m)
	}
	shown = call(200, "POST", "/preview", map[string]any{"kind": "payslip", "id": slip.ID, "message": "Hi {{first_name}}"})
	if shown["message"] != "Hi Ann" {
		t.Errorf("own words = %v", shown)
	}

	items := []any{map[string]any{"kind": "payslip", "id": slip.ID}, map[string]any{"kind": "casual_payment", "id": work.ID}}
	at := time.Now().UTC().Add(48 * time.Hour)
	if got := call(200, "POST", "", map[string]any{"items": items, "send_at": at}); got["scheduled"] != 2.0 {
		t.Fatalf("scheduled = %v", got)
	}
	got := call(200, "GET", "?payment_period=2026-12&limit=1", nil)
	rows, _ := got["data"].([]any)
	counts, _ := got["counts"].(map[string]any)
	if got["total"] != 2.0 || len(rows) != 1 || counts["scheduled"] != 2.0 || counts["sent"] != 0.0 {
		t.Fatalf("history = %v", got)
	}
	first := rows[0].(map[string]any)
	if first["can_cancel"] != true || first["can_resend"] != false {
		t.Errorf("row = %v", first)
	}
	call(200, "POST", "/"+fmt.Sprint(first["id"])+"/cancel", nil)
	call(400, "POST", "/"+fmt.Sprint(first["id"])+"/cancel", nil)
	call(200, "POST", "/"+fmt.Sprint(first["id"])+"/resend", nil)
	call(400, "POST", "/send-now", map[string]any{})
	if got := call(200, "POST", "/send-now", map[string]any{"payment_period": "2026-12"}); got["released"] != 1.0 {
		t.Errorf("released = %v", got)
	}
	if n := svc.SendDue(ctx); n != 2 {
		t.Errorf("sent %d", n)
	}
	for _, e := range client.PayEmail.Query().Where(payemail.TenantID(tenant), payemail.StatusNEQ(payemails.StatusCancelled)).AllX(ctx) {
		if e.Status != payemails.StatusSending {
			t.Errorf("%s is %s: %s", e.Kind, e.Status, e.Reason)
		}
	}

	// Both files are PDFs, and the payslip keeps its number.
	for _, kind := range []string{payemails.KindPayslip, payemails.KindFinal, payemails.KindCasual} {
		it := payemails.Item{Kind: kind, ID: slip.ID, Name: "Ann Doe"}
		if kind == payemails.KindCasual {
			it = payemails.Item{Kind: kind, ID: work.ID, Name: "Pat <Painter>", Work: "Painting & cleaning"}
		}
		out, err := files.Files(ctx, tenant, it)
		if err != nil || len(out) != 1 || !bytes.HasPrefix(out[0].Body, []byte("%PDF")) || !strings.HasSuffix(out[0].Name, ".pdf") {
			t.Errorf("%s: %d files, %v", kind, len(out), err)
		}
	}
	if n := client.Payslip.GetX(ctx, slip.ID).Number; n != "PAY-0001" {
		t.Errorf("number = %q", n)
	}

	// The older route still works for the screens that are live.
	code, old := doJSON(t, "POST", srv.URL+"/hrm/payroll/email-payslips", map[string]any{"payment_period": "2026-12", "message": "Here you are"})
	if code != 200 || old["queued"] != 1.0 {
		t.Errorf("older route = %d %v", code, old)
	}

	// Somebody without the payroll permissions sees and sends nothing.
	plain := server(&authclient.Claims{TenantID: tenant.String(), Permissions: []string{"hrm.employee.view"}})
	for _, c := range [][2]string{{"GET", ""}, {"GET", "/recipients?payment_period=2026-12"}, {"POST", ""}, {"POST", "/send-now"}, {"POST", "/handed-over"}, {"PUT", "/address"}} {
		raw, _ := json.Marshal(map[string]any{"items": items, "payment_period": "2026-12"})
		req, _ := http.NewRequest(c[0], plain.URL+"/hrm/payroll/pay-emails"+c[1], bytes.NewReader(raw))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s without permission = %d", c[0], c[1], resp.StatusCode)
		}
	}
}
