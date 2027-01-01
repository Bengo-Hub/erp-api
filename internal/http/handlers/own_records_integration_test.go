package handlers

import (
	"context"
	"io"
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

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/leave"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/reports"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

// A member of staff without an HR role reads their own records and nobody else's; HR reads all.
func TestIntegration_StaffReadOwnRecordsOnly(t *testing.T) {
	client := testdb.Client(t)
	ctx := context.Background()
	tenant, asha, baraka := uuid.New(), uuid.New(), uuid.New() // tenant, and the logins of two people
	month := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

	type person struct{ id, slip, draft, contract uuid.UUID }
	add := func(name string) person {
		e := client.Employee.Create().SetTenantID(tenant).SetFirstName(name).SetLastName("Mwangi").SaveX(ctx)
		newSlip := func(month time.Time, approval string) *ent.Payslip {
			return client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetPaymentPeriod(month).SetApprovalStatus(approval).
				SetGrossPay(decimal.NewFromInt(50000)).SetNetPay(decimal.NewFromInt(40000)).SaveX(ctx)
		}
		slip, draft := newSlip(month, "approved"), newSlip(month.AddDate(0, 1, 0), "draft")
		client.EmployeeBankAccount.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetAccountName(name + " Mwangi").
			SetAccountNumber("ACC-" + name).SaveX(ctx)
		client.Advance.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetAmountIssued(decimal.NewFromInt(100)).SaveX(ctx)
		c := client.Contract.Create().SetTenantID(tenant).SetEmployeeID(e.ID).SetStatus("active").SaveX(ctx)
		return person{id: e.ID, slip: slip.ID, draft: draft.ID, contract: c.ID}
	}
	people := map[uuid.UUID]person{asha: add("Asha"), baraka: add("Baraka")}

	prev := resolveSelfEmployee
	resolveSelfEmployee = func(_ context.Context, _ uuid.UUID, subject string) (uuid.UUID, bool) {
		id, err := uuid.Parse(subject)
		if err != nil {
			return uuid.Nil, false
		}
		p, ok := people[id]
		return p.id, ok
	}
	t.Cleanup(func() { resolveSelfEmployee = prev })

	var claims *authclient.Claims
	log := zap.NewNop()
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		})
	})
	NewPayrollHandler(log, payroll.NewService(client, nil), nil).RegisterRoutes(router)
	NewEmployeesHandler(log, employees.NewService(client)).RegisterRoutes(router)
	NewAttendanceHandler(log, attendance.NewService(client)).RegisterRoutes(router)
	NewLeaveHandler(log, leave.NewService(client, nil)).RegisterRoutes(router)
	NewReportsHandler(log, reports.NewService(client)).RegisterRoutes(router)
	srv := httptest.NewServer(router)
	defer srv.Close()

	as := func(user uuid.UUID, codes ...string) {
		claims = &authclient.Claims{TenantID: tenant.String(), Permissions: codes}
		claims.Subject = user.String()
	}
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	me, other := people[asha], people[baraka]

	as(asha)
	lists := []string{"/hrm/payroll/payroll", "/hrm/payroll/advances", "/hrm/payroll/losses-damages", "/hrm/payroll/claims",
		"/hrm/bank-accounts", "/hrm/next-of-kin", "/hrm/attendance/records", "/hrm/attendance/off-days"}
	for _, path := range lists {
		code, body := get(path)
		if code != http.StatusOK || strings.Contains(body, other.id.String()) {
			t.Errorf("staff GET %s = %d %.200s, want their own rows only", path, code, body)
		}
		if code, _ = get(path + "?employee_id=" + other.id.String()); code != http.StatusForbidden {
			t.Errorf("staff GET %s of a colleague = %d, want 403", path, code)
		}
	}
	filled := []string{"/hrm/payroll/payroll", "/hrm/payroll/advances", "/hrm/bank-accounts"}
	for _, path := range filled {
		if _, body := get(path); !strings.Contains(body, me.id.String()) {
			t.Errorf("staff GET %s misses their own rows: %.200s", path, body)
		}
	}
	const slips = "/hrm/payroll/payroll/"
	for _, c := range []struct {
		path string
		want int
	}{
		{slips + me.slip.String(), http.StatusOK},
		{slips + me.draft.String(), http.StatusNotFound}, // payroll still works on it
		{slips + other.slip.String(), http.StatusNotFound},
		{"/hrm/employees/" + me.id.String(), http.StatusOK},
		{"/hrm/employees/" + me.id.String() + "/documents", http.StatusOK},
		{"/hrm/attendance/staff/" + me.id.String() + "/shift", http.StatusOK},
		{"/hrm/attendance/staff/" + other.id.String() + "/shift", http.StatusNotFound},
		{"/hrm/employees", http.StatusForbidden},
		{"/hrm/employee-disciplinary", http.StatusForbidden},
		{"/hrm/payroll/labour-cost", http.StatusForbidden},
		{"/hrm/payroll/run-status", http.StatusForbidden},
		{"/hrm/payroll/casual-payments", http.StatusForbidden},
		{"/reports/p10?year=2026", http.StatusForbidden},
		{"/reports/p10/export?year=2026&format=csv", http.StatusForbidden},
		{"/reports/p9/export?year=2026&format=csv", http.StatusOK},
	} {
		if code, body := get(c.path); code != c.want {
			t.Errorf("staff GET %s = %d %.200s, want %d", c.path, code, body, c.want)
		}
	}
	if _, body := get(slips[:len(slips)-1]); strings.Contains(body, me.draft.String()) {
		t.Errorf("staff see their payslip before it is approved: %.300s", body)
	}
	// The yearly tax card holds their own approved month only.
	if code, body := get("/reports/p9?year=2026"); code != http.StatusOK || strings.Contains(body, "Baraka") || !strings.Contains(body, `"total_gross_pay":"50000.00"`) {
		t.Errorf("own tax card = %d %.300s", code, body)
	}
	for _, path := range []string{"", "/documents", "/contract/terms", "/contract/pdf"} {
		if code, _ := get("/hrm/employees/" + other.id.String() + path); code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("staff GET a colleague's %q = %d, want it refused", path, code)
		}
	}

	as(baraka, permEmployeeView, permEmployeePrivate, permPayrollView, permAttendanceView)
	for _, path := range filled {
		if code, body := get(path); code != http.StatusOK || !strings.Contains(body, me.id.String()) || !strings.Contains(body, other.id.String()) {
			t.Errorf("HR GET %s = %d %.200s, want everybody", path, code, body)
		}
	}
	if code, body := get("/hrm/attendance/staff/" + me.id.String() + "/shift"); code != http.StatusOK || !strings.Contains(body, `"source":"none"`) {
		t.Errorf("HR GET the shift of somebody without one = %d %.200s", code, body)
	}
	// A manager who may see the staff list does not see the private part of a file.
	as(baraka, permEmployeeView)
	if code, _ := get("/hrm/bank-accounts?employee_id=" + me.id.String()); code != http.StatusForbidden {
		t.Errorf("staff list permission opens a bank account: %d", code)
	}
}

// A signed-in employee without the staff list finds a colleague by name, and learns the name only.
func TestIntegration_ColleagueLookupGivesNamesOnly(t *testing.T) {
	client := testdb.Client(t)
	ctx := context.Background()
	tenant, login := uuid.New(), uuid.New()
	self := client.Employee.Create().SetTenantID(tenant).SetFirstName("Asha").SaveX(ctx)
	client.Employee.Create().SetTenantID(tenant).SetFirstName("Baraka").SetLastName("Otieno").
		SetEmail("baraka@company.test").SetEmployeeNumber("EMP/001").SetNationalID("12345678").SaveX(ctx)

	prev := resolveSelfEmployee
	resolveSelfEmployee = func(_ context.Context, _ uuid.UUID, subject string) (uuid.UUID, bool) {
		return self.ID, subject == login.String()
	}
	t.Cleanup(func() { resolveSelfEmployee = prev })
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			claims := &authclient.Claims{TenantID: tenant.String()}
			claims.Subject = login.String()
			next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		})
	})
	NewEmployeesHandler(zap.NewNop(), employees.NewService(client)).RegisterRoutes(router)
	get := func(query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hrm/employees/lookup"+query, nil))
		return rec
	}
	rec := get("?q=bar")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Baraka Otieno") {
		t.Fatalf("lookup = %d %s", rec.Code, rec.Body)
	}
	for _, secret := range []string{"baraka@company.test", "12345678", "EMP/001"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("the lookup gives away %q: %s", secret, rec.Body)
		}
	}
	if body := get("").Body.String(); strings.Contains(body, "Baraka") {
		t.Errorf("without a search the whole staff list is open: %s", body)
	}
}
