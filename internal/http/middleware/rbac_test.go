package middleware

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestMapGlobalRolesToERP(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"superuser maps to erp_admin", []string{"superuser"}, []string{"erp_admin"}},
		{"admin maps to erp_admin", []string{"admin"}, []string{"erp_admin"}},
		{"legacy superusers group maps to erp_admin", []string{"superusers"}, []string{"erp_admin"}},
		{"case-insensitive", []string{"Admin", "SUPERUSER"}, []string{"erp_admin"}},
		{"erp role passes through", []string{"hr_manager"}, []string{"hr_manager"}},
		{"known erp role passes through", []string{"finance_manager"}, []string{"finance_manager"}},
		{"mixed dedupes admin", []string{"superuser", "admin", "payroll_manager"}, []string{"erp_admin", "payroll_manager"}},
		{"blanks skipped", []string{"", "  ", "hr_viewer"}, []string{"hr_viewer"}},
		{"empty input", nil, []string{}},
		{"non-hrm role defaults to staff", []string{"cashier"}, []string{"staff"}},
		{"multiple non-hrm roles dedupe to one staff", []string{"rider", "driver", "waiter"}, []string{"staff"}},
		{"non-hrm role case-insensitive", []string{"Cashier"}, []string{"staff"}},
		{"mixed hrm + non-hrm keeps both", []string{"hr_manager", "cashier"}, []string{"hr_manager", "staff"}},
		{"erp_admin maps to erp_admin", []string{" ERP_Admin "}, []string{"erp_admin"}},
		{"isp_admin is staff", []string{"isp_admin"}, []string{"staff"}},
		{"library_admin is staff", []string{"library_admin"}, []string{"staff"}},
		{"hadia_admin is staff", []string{"hadia_admin"}, []string{"staff"}},
		{"digitika_admin is staff", []string{"digitika_admin"}, []string{"staff"}},
		{"marketflow_admin is staff", []string{"marketflow_admin"}, []string{"staff"}},
		{"administrator is staff", []string{"administrator"}, []string{"staff"}},
		{"admin of another service next to admin", []string{"admin", "isp_admin"}, []string{"erp_admin", "staff"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MapGlobalRolesToERP(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("MapGlobalRolesToERP(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestStaffRolesOnly: a non-staff role never reaches the mapping, so a customer's login shadow
// gets no "staff" role, while a customer who is also staff keeps the staff role.
func TestStaffRolesOnly(t *testing.T) {
	nonStaff := func(r string) bool { return r == "customer" || r == "student" }
	cases := []struct {
		in, want []string
	}{
		{[]string{"customer"}, []string{}},
		{[]string{"customer", "student"}, []string{}},
		{[]string{"customer", "cashier"}, []string{"staff"}},
		{[]string{"student", "hr_manager"}, []string{"hr_manager"}},
		{[]string{"superuser"}, []string{"erp_admin"}},
	}
	for _, c := range cases {
		if got := MapGlobalRolesToERP(StaffRolesOnly(nonStaff, c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %v, want %v", c.in, got, c.want)
		}
	}
}

func bearer(payload string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	seg := base64.RawURLEncoding.EncodeToString([]byte(payload))
	r.Header.Set("Authorization", "Bearer eyJhbGciOiJSUzI1NiJ9."+seg+".sig")
	return r
}

// TestIsSystemAccountToken: only account_type "system" marks a platform-management account; a
// missing claim (older tokens, a superuser person) is a person.
func TestIsSystemAccountToken(t *testing.T) {
	cases := []struct {
		name string
		r    *http.Request
		want bool
	}{
		{"system", bearer(`{"sub":"x","account_type":"system"}`), true},
		{"system any case", bearer(`{"account_type":" System "}`), true},
		{"person", bearer(`{"account_type":"person"}`), false},
		{"no claim, superuser", bearer(`{"roles":["superuser"],"email":"owner@gmail.example"}`), false},
		{"bad payload", bearer(`not json`), false},
		{"no header", httptest.NewRequest(http.MethodGet, "/", nil), false},
	}
	for _, c := range cases {
		if got := IsSystemAccountToken(c.r); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	apiKey := httptest.NewRequest(http.MethodGet, "/", nil)
	apiKey.Header.Set("Authorization", "Basic abc")
	if IsSystemAccountToken(apiKey) {
		t.Error("non-bearer header read as a system token")
	}
}
