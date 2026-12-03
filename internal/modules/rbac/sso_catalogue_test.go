package rbac

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bengo-Hub/erp-api/internal/rolesync"
)

// authSyncRequest is a verbatim copy of auth-api's syncServiceRolesRequest
// (internal/httpapi/handlers/rbac_handler.go). DisallowUnknownFields proves every field sent is one
// auth reads.
type authSyncRequest struct {
	Service  string `json:"service"`
	Complete bool   `json:"complete"`
	Roles    []struct {
		RoleCode    string   `json:"role_code"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Scope       string   `json:"scope"`
		Permissions []string `json:"permissions"`
		Customer    bool     `json:"customer"`
	} `json:"roles"`
}

func decodeAuthSync(t *testing.T, body []byte) authSyncRequest {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req authSyncRequest
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("auth would not decode the payload: %v\n%s", err, body)
	}
	return req
}

// The push is every built-in role with the seed's name and scope erp, as the seed's one-shot push
// sent it, now complete and with the permission codes read from the database.
func TestSSOCataloguePayload(t *testing.T) {
	body, err := rolesync.Payload(ServiceTag, ssoCatalogueFrom(map[string][]string{
		"hr_manager": {"hrm.leave.view", "hrm.employee.view"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	req := decodeAuthSync(t, body)
	if req.Service != "erp" || !req.Complete || len(req.Roles) != len(builtInRoleCodes) {
		t.Fatalf("request = %+v", req)
	}
	var codes []string
	for _, r := range req.Roles {
		codes = append(codes, r.RoleCode)
		if r.Scope != "erp" || r.Customer || r.Description != "" {
			t.Errorf("role %+v", r)
		}
		switch r.RoleCode {
		case "hr_manager":
			if r.Name != "Hr Manager" || !slices.Equal(r.Permissions, []string{"hrm.employee.view", "hrm.leave.view"}) {
				t.Errorf("hr_manager = %+v", r)
			}
		case "erp_admin":
			if r.Name != "Erp Admin" || len(r.Permissions) != 0 {
				t.Errorf("erp_admin = %+v", r)
			}
		}
	}
	want := BuiltInRoleCodes()
	slices.Sort(want)
	if !slices.Equal(codes, want) {
		t.Fatalf("codes %v, want %v", codes, want)
	}
}

// Without a database the roles are still pushed (no permissions), and no error is reported.
func TestSSOCatalogueWithoutClient(t *testing.T) {
	called := false
	roles := SSOCatalogue(context.Background(), nil, func(error) { called = true })
	if len(roles) != len(builtInRoleCodes) || called {
		t.Fatalf("roles=%d onErr=%v", len(roles), called)
	}
}

// fakeAPIKey is a test fixture, not a credential.
const fakeAPIKey = "fixture-key" // secret-scan:allow

func catalogueSyncer(url string, attempts int) *rolesync.Syncer {
	return rolesync.New(rolesync.Config{AuthURL: url, APIKey: fakeAPIKey, Service: ServiceTag, MaxAttempts: attempts,
		BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond, CallTimeout: time.Second},
		func(context.Context) ([]rolesync.Role, error) { return ssoCatalogueFrom(nil), nil })
}

// A failing auth is retried with the key and a decodable body each time, then the push succeeds.
func TestSSOCatalogueSyncRetries(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != rolesync.SyncPath || r.Header.Get("X-API-Key") != fakeAPIKey {
			t.Errorf("bad request %s key=%q", r.URL.Path, r.Header.Get("X-API-Key"))
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		decodeAuthSync(t, buf.Bytes())
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"synced":true}`))
	}))
	defer srv.Close()
	if err := catalogueSyncer(srv.URL, 6).Sync(context.Background()); err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

// An auth that never recovers gets exactly the configured attempts, then an error; a 400 is not retried.
func TestSSOCatalogueSyncGivesUp(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := catalogueSyncer(srv.URL, 4).Sync(context.Background()); err == nil || calls != 4 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}

	var bad int32
	srv400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&bad, 1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv400.Close()
	if err := catalogueSyncer(srv400.URL, 4).Sync(context.Background()); err == nil || bad != 1 {
		t.Fatalf("err=%v calls=%d", err, bad)
	}
}
