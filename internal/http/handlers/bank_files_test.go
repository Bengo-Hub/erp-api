package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent/employeebankaccount"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

// Every bank file route needs the right to manage payroll. The refusal comes before the database.
func TestBankFilesNeedPayrollManage(t *testing.T) {
	claims := &authclient.Claims{TenantID: uuid.NewString(), Permissions: []string{permPayrollView, permEmployeeManage}}
	claims.Subject = uuid.NewString()
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		})
	})
	NewBankFilesHandler(zap.NewNop(), bankpay.NewService(nil, uuid.Nil, treasury.NewClient("", "", zap.NewNop()), zap.NewNop())).RegisterRoutes(r)
	for _, route := range [][2]string{
		{http.MethodGet, "/hrm/bank-files/accounts"}, {http.MethodPost, "/hrm/bank-files/preview"},
		{http.MethodPost, "/hrm/bank-files/download"}, {http.MethodPost, "/hrm/bank-files/sample"},
		{http.MethodGet, "/hrm/bank-files/templates"}, {http.MethodPost, "/hrm/bank-files/templates"},
		{http.MethodGet, "/hrm/bank-files/templates/kcb"}, {http.MethodPut, "/hrm/bank-files/templates/kcb"},
		{http.MethodDelete, "/hrm/bank-files/templates/kcb"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(route[0], route[1], strings.NewReader("{}")))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d, want 403", route[0], route[1], w.Code)
		}
	}
}

// From a bank account saved in HR to the KCB file: the codes are kept, the file is plain text, and
// another company sees nothing of it.
func TestBankFileFromSavedBankAccount(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	routes := func(tenant uuid.UUID) http.Handler {
		return hrmRouter(tenant,
			NewBankFilesHandler(zap.NewNop(), bankpay.NewService(client, uuid.Nil, treasury.NewClient("", "", zap.NewNop()), zap.NewNop())).RegisterRoutes,
			NewEmployeesHandler(zap.NewNop(), employees.NewService(client)).RegisterRoutes)
	}
	h := routes(tenant)
	jane := hrmEmployee(ctx, client, tenant, "Jane", "Mfano", "S-1")

	code, acc := selfCall(h, http.MethodPost, "/hrm/bank-accounts", `{"employee_id":"`+jane.ID.String()+`","bank_name":"Example Bank","bank_code":"68","branch_name":"Town","branch_code":"001","account_name":"Jane Mfano","account_number":"0098765432","is_primary":true}`, tenant)
	if code != http.StatusCreated || acc["bank_code"] != "68" || acc["branch_code"] != "001" {
		t.Fatalf("save an account: %d %v", code, acc)
	}
	path := "/hrm/bank-accounts/" + acc["id"].(string)
	if code, got := selfCall(h, http.MethodPut, path, `{"account_name":"J Mfano"}`, tenant); code != http.StatusOK || got["bank_code"] != "68" || got["branch_code"] != "001" {
		t.Fatalf("an edit without codes lost them: %d %v", code, got)
	}

	client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(jane.ID).SetNetPay(decimal.RequireFromString("45250.5")).
		SetPaymentPeriod(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)).SetPayrollStatus("complete").SetApprovalStatus("approved").SaveX(ctx)
	ask := `{"source":"payroll","month":"2026-12","template":"kcb","payer":{"account":"0011223344","sort_code":"01100"},"total":"45250.5000"}`
	code, seen := selfCall(h, http.MethodPost, "/hrm/bank-files/preview", ask, tenant)
	if code != http.StatusOK || seen["payments"] != float64(1) || seen["file_total"] != "45250.50" || len(seen["rows"].([]any)) != 3 {
		t.Fatalf("preview: %d %v", code, seen)
	}
	if code, seen := selfCall(routes(uuid.New()), http.MethodPost, "/hrm/bank-files/preview", ask, uuid.Nil); code != http.StatusOK || seen["payments"] != float64(0) || len(seen["left_out"].([]any)) != 0 {
		t.Fatalf("another company: %d %v", code, seen)
	}

	req := httptest.NewRequest(http.MethodPost, "/hrm/bank-files/download", strings.NewReader(ask))
	req.Header.Set("X-Tenant-ID", tenant.String())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.HasSuffix(w.Body.String(), "\r\n0011223344\t01100\tJane Mfano\tExample Bank\tTown\t68001\t0098765432\t45250.50\r\n") {
		t.Fatalf("download: %d %q", w.Code, w.Body.String())
	}
	if d := w.Header().Get("Content-Disposition"); !strings.Contains(d, `.txt"`) || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("download headers: %q %q", d, w.Header().Get("Content-Type"))
	}

	// Another bank without its code must not keep the code of the old one, and a second primary
	// account takes the place of the first.
	if code, got := selfCall(h, http.MethodPut, path, `{"bank_name":"Other Bank"}`, tenant); code != http.StatusOK || got["bank_code"] != "" || got["branch_code"] != "" {
		t.Fatalf("another bank kept the old codes: %d %v", code, got)
	}
	code, acc = selfCall(h, http.MethodPost, "/hrm/bank-accounts", `{"employee_id":"`+jane.ID.String()+`","bank_name":"Example Bank","account_name":"Jane Mfano","account_number":"0011","is_primary":true}`, tenant)
	if code != http.StatusCreated {
		t.Fatalf("second account: %d %v", code, acc)
	}
	main := client.EmployeeBankAccount.Query().Where(employeebankaccount.EmployeeID(jane.ID), employeebankaccount.IsPrimary(true)).AllX(ctx)
	if len(main) != 1 || main[0].AccountNumber != "0011" {
		t.Fatalf("%d primary accounts", len(main))
	}
}
