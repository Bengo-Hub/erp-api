package handlers

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	authclient "github.com/Bengo-Hub/shared-auth-client"
)

// Only another service may ask, and somebody without an employee record is simply not followed.
func TestTillCheckCallers(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()
	path, ask := "/hrm/attendance/till-check", `{"auth_user_id":"`+user.String()+`"}`

	signed := &authclient.Claims{TenantID: tenant.String()}
	signed.Subject = user.String()
	if code, _ := selfCall(selfRouter(t, nil, signed, nil), http.MethodPost, path, ask, tenant); code != http.StatusForbidden {
		t.Fatalf("a signed-in user may not ask: %d", code)
	}
	h := selfRouter(t, nil, serviceClaims(), nil)
	code, body := selfCall(h, http.MethodPost, path, ask, tenant)
	if code != http.StatusOK || body["follows"] != false || body["counts"] != false {
		t.Fatalf("no employee record: %d %v", code, body)
	}
	if code, _ := selfCall(h, http.MethodPost, path, ask, uuid.Nil); code != http.StatusBadRequest {
		t.Fatalf("no company named: %d", code)
	}
}

func TestIntegration_TillCheck(t *testing.T) {
	client := handlersTestClient(t)
	ctx := context.Background()
	tenant, user := uuid.New(), uuid.New()
	emp := client.Employee.Create().SetTenantID(tenant).SetFirstName("Wafula").SaveX(ctx)
	client.WorkSite.Create().SetTenantID(tenant).SetName("Main gate").SetCenterLat(-1.2921).SetCenterLng(36.8219).SetRadiusM(100).ExecX(ctx)
	h := selfRouter(t, client, serviceClaims(), map[string]uuid.UUID{user.String(): emp.ID})
	for _, tc := range []struct {
		name, rest, reason string
		counts             bool
	}{
		{"nothing known", ``, "location_needed", false},
		{"own till", `,"own_till":true`, "", true},
		{"at the gate", `,"location":{"lat":-1.2925,"lng":36.8219,"accuracy_m":20}`, "", true},
		{"at home", `,"location":{"lat":-1.3021,"lng":36.8219,"accuracy_m":20}`, "outside", false},
	} {
		code, body := selfCall(h, http.MethodPost, "/hrm/attendance/till-check", `{"auth_user_id":"`+user.String()+`"`+tc.rest+`}`, tenant)
		reason, _ := body["reason"].(string)
		if code != http.StatusOK || body["follows"] != true || body["counts"] != tc.counts || reason != tc.reason || body["state"] != "out" {
			t.Errorf("%s: %d %v", tc.name, code, body)
		}
	}
}
