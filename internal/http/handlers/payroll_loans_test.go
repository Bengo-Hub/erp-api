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

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	authclient "github.com/Bengo-Hub/shared-auth-client"

	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings/payrolltest"
)

func ownerRouter(tenant uuid.UUID, register func(chi.Router)) *httptest.Server {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			claims := &authclient.Claims{TenantID: tenant.String(), IsPlatformOwner: true}
			next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		})
	})
	register(r)
	return httptest.NewServer(r)
}

func doJSON(t *testing.T, method, url string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// An employee loan is issued under a loan type with a number of installments, shows its balance,
// lists its payroll recoveries, and cannot be deleted once payroll has recovered from it.
func TestEmployeeLoanIssueAndRecoveries(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	emp := client.Employee.Create().SetTenantID(tenant).SetFirstName("L").SaveX(ctx)
	srv := ownerRouter(tenant, NewPayrollSettingsHandler(zap.NewNop(), payrollsettings.NewService(client, uuid.Nil), client).RegisterRoutes)
	defer srv.Close()
	base := srv.URL + "/hrm/payroll-settings"

	code, lt := doJSON(t, http.MethodPost, base+"/loan-types", map[string]any{"title": "Staff loan"})
	if code != http.StatusCreated {
		t.Fatalf("create loan type = %d %v", code, lt)
	}
	code, loan := doJSON(t, http.MethodPost, base+"/loans", map[string]any{
		"employee_id": emp.ID, "loan_type_id": lt["id"], "principal_amount": "12000", "no_of_installments": 4, "start_date": "2026-10-01",
	})
	if code != http.StatusCreated || loan["monthly_installment"] != "3000.00" || loan["balance"] != "12000.00" || loan["loan_type_id"] != lt["id"] {
		t.Fatalf("issue loan = %d %v", code, loan)
	}
	// A loan type from another tenant is refused.
	other := client.LoanType.Create().SetTenantID(uuid.New()).SetTitle("X").SaveX(ctx)
	if code, _ := doJSON(t, http.MethodPost, base+"/loans", map[string]any{
		"employee_id": emp.ID, "loan_type_id": other.ID, "principal_amount": "100", "no_of_installments": 1,
	}); code != http.StatusBadRequest {
		t.Fatalf("foreign loan type = %d, want 400", code)
	}

	loanID := uuid.MustParse(loan["id"].(string))
	slip := client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(emp.ID).SaveX(ctx)
	client.RecoveryLine.Create().SetTenantID(tenant).SetPayslipID(slip.ID).SetEmployeeID(emp.ID).
		SetRecoverableType(recoveryline.RecoverableTypeLoan).SetRecoverableID(loanID).SetAmount(decimal.NewFromInt(3000)).SaveX(ctx)
	code, rec := doJSON(t, http.MethodGet, base+"/loans/"+loanID.String()+"/recoveries", nil)
	if code != http.StatusOK || rec["count"].(float64) != 1 {
		t.Fatalf("recoveries = %d %v", code, rec)
	}
	if code, _ := doJSON(t, http.MethodDelete, base+"/loans/"+loanID.String(), nil); code != http.StatusConflict {
		t.Fatalf("delete a recovered loan = %d, want 409", code)
	}
	if code, _ := doJSON(t, http.MethodDelete, base+"/loan-types/"+lt["id"].(string), nil); code != http.StatusConflict {
		t.Fatalf("delete a used loan type = %d, want 409", code)
	}
}

// A loan needs its type and start date. It charges the interest of its type, shows the formula before it
// is saved, and can be corrected, moved to the right person or removed until payroll recovers from it.
func TestEmployeeLoanTermsAndCorrections(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	wrong := client.Employee.Create().SetTenantID(tenant).SetFirstName("Augustine").SaveX(ctx)
	right := client.Employee.Create().SetTenantID(tenant).SetFirstName("Anthony").SaveX(ctx)
	srv := ownerRouter(tenant, NewPayrollSettingsHandler(zap.NewNop(), payrollsettings.NewService(client, uuid.Nil), client).RegisterRoutes)
	defer srv.Close()
	base := srv.URL + "/hrm/payroll-settings"

	code, lt := doJSON(t, http.MethodPost, base+"/loan-types", map[string]any{
		"title": "Welfare loan", "interest_rate": "5", "interest_method": "flat", "interest_period": "once", "installments": 2,
	})
	if code != http.StatusCreated {
		t.Fatalf("create loan type = %d %v", code, lt)
	}
	full := map[string]any{"employee_id": wrong.ID, "loan_type_id": lt["id"], "principal_amount": "7000", "start_date": "2026-12-01"}
	for _, field := range []string{"employee_id", "loan_type_id", "principal_amount", "start_date"} {
		body := map[string]any{}
		for k, v := range full {
			if k != field {
				body[k] = v
			}
		}
		if code, got := doJSON(t, http.MethodPost, base+"/loans", body); code != http.StatusBadRequest {
			t.Errorf("a loan without %s = %d %v, want 400", field, code, got)
		}
	}

	code, plan := doJSON(t, http.MethodPost, base+"/loans/schedule", full)
	if code != http.StatusOK || plan["formula"] == "" || plan["formula"] == nil {
		t.Errorf("schedule = %d %v, want the formula in words", code, plan)
	}
	// 7,000 with 5% once is 7,350, in the two installments of the loan type.
	code, loan := doJSON(t, http.MethodPost, base+"/loans", full)
	if code != http.StatusCreated || loan["monthly_installment"] != "3675.00" || loan["total_interest"] != "350.00" ||
		loan["balance"] != "7350.00" || loan["interest_method"] != "flat" || loan["loan_type"] != "Welfare loan" {
		t.Fatalf("loan with interest = %d %v", code, loan)
	}
	one := base + "/loans/" + loan["id"].(string)

	// Everything can be corrected, the employee included. No interest and one month from now on.
	code, got := doJSON(t, http.MethodPut, one, map[string]any{"employee_id": right.ID, "principal_amount": "7028",
		"no_of_installments": 1, "interest_method": "none", "start_date": "2027-01-01"})
	if code != http.StatusOK || got["employee_id"] != right.ID.String() || got["monthly_installment"] != "7028.00" ||
		got["balance"] != "7028.00" || got["start_date"] != "2027-01-01" {
		t.Fatalf("correct a loan = %d %v", code, got)
	}
	if code, got := doJSON(t, http.MethodPut, one, map[string]any{"is_active": false}); code != http.StatusOK || got["status"] != "stopped" || got["balance"] != "7028.00" {
		t.Fatalf("stop a loan = %d %v", code, got)
	}

	// On a payslip that is not paid it is not removed; after payroll recovered from it, its terms stay.
	loanID := uuid.MustParse(loan["id"].(string))
	slip := client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(right.ID).SaveX(ctx)
	line := client.RecoveryLine.Create().SetTenantID(tenant).SetPayslipID(slip.ID).SetEmployeeID(right.ID).
		SetRecoverableType(recoveryline.RecoverableTypeLoan).SetRecoverableID(loanID).SetAmount(decimal.NewFromInt(100)).SaveX(ctx)
	if code, got := doJSON(t, http.MethodDelete, one, nil); code != http.StatusConflict {
		t.Errorf("remove a loan on a payslip = %d %v, want 409", code, got)
	}
	line.Update().SetApplied(true).ExecX(ctx)
	if code, got := doJSON(t, http.MethodPut, one, map[string]any{"principal_amount": "9000"}); code != http.StatusConflict {
		t.Errorf("change the amount after a recovery = %d %v, want 409", code, got)
	}
	if code, got := doJSON(t, http.MethodPut, one, map[string]any{"monthly_installment": "3000", "is_active": true}); code != http.StatusOK || got["monthly_installment"] != "3000.00" {
		t.Errorf("change the installment after a recovery = %d %v, want it saved", code, got)
	}

	// A loan issued by mistake is removed.
	if _, loan = doJSON(t, http.MethodPost, base+"/loans", full); loan["id"] == nil {
		t.Fatalf("second loan = %v", loan)
	}
	if code, _ := doJSON(t, http.MethodDelete, base+"/loans/"+loan["id"].(string), nil); code != http.StatusNoContent {
		t.Errorf("remove a loan = %d, want 204", code)
	}
}

// Whoever may approve an advance or a loss approves it by recording it. Without a repayment plan it is
// one installment in full.
func TestRecoverableApprovedWhenRecorded(t *testing.T) {
	client := handlersTestClient(t)
	tenant, hr := uuid.New(), uuid.New()
	emp := client.Employee.Create().SetTenantID(tenant).SetFirstName("Victor").SaveX(context.Background())
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			claims := &authclient.Claims{TenantID: tenant.String(), IsPlatformOwner: true}
			claims.Subject = hr.String()
			next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
		})
	})
	NewPayrollHandler(zap.NewNop(), payroll.NewService(client, nil), nil).RegisterRoutes(r)
	srv := httptest.NewServer(r)
	defer srv.Close()
	for _, path := range []string{"/hrm/payroll/advances", "/hrm/payroll/losses-damages"} {
		code, got := doJSON(t, http.MethodPost, srv.URL+path, map[string]any{"employee_id": emp.ID, "amount": "5000", "reason": "x"})
		if code != http.StatusCreated || got["approved"] != true || got["status"] != "scheduled" || got["installment_amount"] != "5000.00" {
			t.Errorf("%s = %d %v, want it approved and due in full", path, code, got)
		}
	}
	if a := client.Advance.Query().OnlyX(context.Background()); a.ApproverID == nil || *a.ApproverID != hr {
		t.Errorf("approver = %v, want the person who recorded it", a.ApproverID)
	}
}

// A record about the person who saves it waits for somebody else: they cannot approve or decline it, and
// changing it puts an approved one back to waiting. The date filter goes by the date the list shows.
func TestOwnAdvanceOrLossNeedsSomebodyElse(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant, login := uuid.New(), uuid.New()
	self := client.Employee.Create().SetTenantID(tenant).SetFirstName("Asha").SaveX(ctx)
	prev := resolveSelfEmployee
	resolveSelfEmployee = func(_ context.Context, _ uuid.UUID, subject string) (uuid.UUID, bool) {
		return self.ID, subject == login.String()
	}
	t.Cleanup(func() { resolveSelfEmployee = prev })
	as := func(user uuid.UUID) *httptest.Server {
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				claims := &authclient.Claims{TenantID: tenant.String(), IsPlatformOwner: true}
				claims.Subject = user.String()
				next.ServeHTTP(w, req.WithContext(authclient.ContextWithClaims(req.Context(), claims)))
			})
		})
		NewPayrollHandler(zap.NewNop(), payroll.NewService(client, nil), nil).RegisterRoutes(r)
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)
		return srv
	}
	own, other := as(login), as(uuid.New())
	kinds := map[string]recoveryline.RecoverableType{
		"/hrm/payroll/advances":       recoveryline.RecoverableTypeAdvance,
		"/hrm/payroll/losses-damages": recoveryline.RecoverableTypeLossDamage,
	}
	for path, kind := range kinds {
		code, got := doJSON(t, http.MethodPost, own.URL+path, map[string]any{"employee_id": self.ID, "amount": "5000", "date": "2026-10-05"})
		if code != http.StatusCreated || got["status"] != "pending" {
			t.Fatalf("%s: own record = %d %v, want it waiting", path, code, got)
		}
		one := fmt.Sprintf("%s/%v", path, got["id"])
		for _, decision := range []string{"/approve", "/disapprove"} {
			if code, got = doJSON(t, http.MethodPost, own.URL+one+decision, nil); code != http.StatusBadRequest {
				t.Errorf("%s%s of an own record = %d %v, want it refused", path, decision, code, got)
			}
		}
		if code, got = doJSON(t, http.MethodPost, other.URL+one+"/approve", nil); code != http.StatusOK || got["status"] != "scheduled" {
			t.Fatalf("%s: approval by somebody else = %d %v", path, code, got)
		}
		if code, got = doJSON(t, http.MethodPut, other.URL+one, map[string]any{"amount": "4000"}); code != http.StatusOK || got["status"] != "scheduled" {
			t.Errorf("%s: change by somebody else = %d %v, want it still approved", path, code, got)
		}
		if code, got = doJSON(t, http.MethodPut, own.URL+one, map[string]any{"amount": "100"}); code != http.StatusOK || got["status"] != "pending" {
			t.Errorf("%s: own change = %d %v, want it waiting again", path, code, got)
		}
		for query, want := range map[string]int{"?from=2026-10-01&to=2026-10-05": 1, "?from=2026-10-06": 0, "?to=2026-10-04": 0} {
			_, got = doJSON(t, http.MethodGet, other.URL+path+query, nil)
			if rows, _ := got["data"].([]any); len(rows) != want {
				t.Errorf("%s%s lists %d records, want %d", path, query, len(rows), want)
			}
		}
		if code, got = doJSON(t, http.MethodPost, other.URL+path, map[string]any{"employee_id": self.ID}); code != http.StatusBadRequest {
			t.Errorf("%s without an amount = %d %v, want it refused", path, code, got)
		}
		if code, got = doJSON(t, http.MethodPut, other.URL+one, map[string]any{"amount": "-5"}); code != http.StatusBadRequest {
			t.Errorf("%s changed to a negative amount = %d %v, want it refused", path, code, got)
		}

		// Payroll works with it: it stays until no payslip has it any more.
		slip := client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(self.ID).SaveX(ctx)
		line := client.RecoveryLine.Create().SetTenantID(tenant).SetPayslipID(slip.ID).SetEmployeeID(self.ID).
			SetRecoverableType(kind).SetRecoverableID(uuid.MustParse(strings.TrimPrefix(one, path+"/"))).SetAmount(decimal.NewFromInt(100)).SaveX(ctx)
		if code, got = doJSON(t, http.MethodDelete, other.URL+one, nil); code != http.StatusBadRequest {
			t.Errorf("%s deleted while on a payslip = %d %v, want it refused", path, code, got)
		}
		client.RecoveryLine.DeleteOne(line).ExecX(ctx)
		if code, got = doJSON(t, http.MethodDelete, other.URL+one, nil); code != http.StatusNoContent {
			t.Errorf("%s deleted = %d %v", path, code, got)
		}
	}
}

// A platform owner who works inside a company changes that company's values. The platform default for
// every company changes only when they ask for it with scope=platform.
func TestPlatformDefaultChangesOnlyOnRequest(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	platform, tenant := uuid.New(), uuid.New()
	set := payrollsettings.NewService(client, platform)
	payrolltest.SeedPlatform(ctx, t, client, set)
	srv := ownerRouter(tenant, NewPayrollSettingsHandler(zap.NewNop(), set, client).RegisterRoutes)
	defer srv.Close()

	comps, err := set.ResolveComponents(ctx, tenant, "")
	if err != nil {
		t.Fatal(err)
	}
	var sacco uuid.UUID
	for _, c := range comps {
		if c.Code == "sacco" {
			sacco = c.Component.ID
		}
	}
	amountOf := func(company uuid.UUID) string {
		t.Helper()
		c, err := set.Component(ctx, company, sacco)
		if err != nil {
			t.Fatal(err)
		}
		return c.Amount.String()
	}
	url := srv.URL + "/hrm/payroll-settings/payroll-components/" + sacco.String()
	if code, got := doJSON(t, http.MethodPut, url, map[string]any{"amount": "500", "is_active": true, "applies_to": "everyone"}); code != http.StatusOK || got["applies_to"] != "everyone" {
		t.Fatalf("company value = %d %v", code, got)
	}
	if own, other := amountOf(tenant), amountOf(uuid.New()); own != "500" || other != "0" {
		t.Errorf("after the company's edit: own %s, another company %s; want 500 and 0", own, other)
	}
	if code, got := doJSON(t, http.MethodPut, url+"?scope=platform", map[string]any{"amount": "200"}); code != http.StatusOK {
		t.Fatalf("platform default = %d %v", code, got)
	}
	if own, other := amountOf(tenant), amountOf(uuid.New()); own != "500" || other != "200" {
		t.Errorf("after the platform edit: own %s, another company %s; want 500 and 200", own, other)
	}
}

// Advances and losses always show a date and keep the reason they were created with.
func TestRecoverableReasonAndDate(t *testing.T) {
	client := handlersTestClient(t)
	tenant := uuid.New()
	emp := client.Employee.Create().SetTenantID(tenant).SetFirstName("A").SaveX(context.Background())
	srv := ownerRouter(tenant, NewPayrollHandler(zap.NewNop(), payroll.NewService(client, nil), nil).RegisterRoutes)
	defer srv.Close()
	code, adv := doJSON(t, http.MethodPost, srv.URL+"/hrm/payroll/advances", map[string]any{
		"employee_id": emp.ID, "amount": "5000", "reason": "School fees",
	})
	if code >= 300 || adv["date"] == nil || adv["date"] == "" || adv["reason"] != "School fees" {
		t.Fatalf("create advance = %d %v", code, adv)
	}
	code, loss := doJSON(t, http.MethodPost, srv.URL+"/hrm/payroll/losses-damages", map[string]any{
		"employee_id": emp.ID, "amount": "800", "reason": "Broken till", "description": "<p>Front desk</p>", "date": "2026-10-05",
	})
	if code >= 300 || loss["reason"] != "Broken till" || loss["date"] != "2026-10-05" {
		t.Fatalf("create loss = %d %v", code, loss)
	}
}
