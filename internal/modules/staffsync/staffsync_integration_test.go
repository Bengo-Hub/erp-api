package staffsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authoutlet"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/services/usersync"
)

func testClient(t *testing.T) *ent.Client {
	t.Helper()
	url := os.Getenv("ERP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ERP_TEST_DATABASE_URL not set")
	}
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "erp_sync_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE"); _ = admin.Close() })
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	db, err := sql.Open("pgx", url+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Schema.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	return client
}

// A company that gets ERP after its other services starts with no outlet and no employee: the
// first plan change that includes ERP brings both in, once, and never for a plan without ERP.
func TestIntegration_FirstSync(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	tenant, hq, branch := uuid.New(), uuid.New(), uuid.New()
	cook, guest, admin := uuid.New(), uuid.New(), uuid.New()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/api/v1/tenants/cafe/outlets":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": hq, "code": "HQ", "name": "Cafe", "is_hq": true, "status": "active", "timezone": "Africa/Nairobi"},
				{"id": branch, "code": "B", "name": "Hotel", "status": "active"},
			})
		case "/api/v1/s2s/" + tenant.String() + "/users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": cook, "name": "Asha Cook", "email": "asha@cafe.test", "roles": []string{"kitchen"}, "kind": "staff"},
				{"id": guest, "name": "A Guest", "email": "guest@cafe.test", "roles": []string{"customer"}, "kind": "customer"},
				{"id": admin, "name": "Platform", "email": "p@cafe.test", "roles": []string{"admin"}, "kind": "system", "account_type": "system"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc := New(platformauth.NewMemberDirectory(srv.URL, "k"), employees.NewService(client), usersync.NewTenantSyncer(client, zap.NewNop()), zap.NewNop())
	plan := func(yes bool) func(context.Context, uuid.UUID) bool {
		return func(context.Context, uuid.UUID) bool { return yes }
	}

	if ran, err := svc.FirstSync(ctx, tenant, "cafe", plan(false)); err != nil || ran || calls != 0 {
		t.Fatalf("plan without ERP: ran %v calls %d err %v", ran, calls, err)
	}
	if ran, err := svc.FirstSync(ctx, tenant, "cafe", plan(true)); err != nil || !ran {
		t.Fatalf("first sync: ran %v err %v", ran, err)
	}
	if n := client.AuthOutlet.Query().Where(authoutlet.TenantID(tenant)).CountX(ctx); n != 2 {
		t.Fatalf("outlets %d, want 2", n)
	}
	e := client.Employee.Query().Where(employee.TenantID(tenant)).OnlyX(ctx)
	if e.FirstName != "Asha" || e.UserID == nil || *e.UserID != cook || e.OutletID == nil || *e.OutletID != hq {
		t.Fatalf("employee %+v", e)
	}
	before := calls
	if ran, err := svc.FirstSync(ctx, tenant, "cafe", plan(true)); err != nil || ran || calls != before {
		t.Fatalf("second plan change: ran %v err %v", ran, err)
	}
	// HR's button can run any time and only updates.
	res, err := svc.Company(ctx, tenant)
	if err != nil || res.Created != 0 || res.Updated != 1 || res.Skipped != 2 || res.Outlets != 2 || res.Failed != 0 {
		t.Fatalf("repeat: %+v %v", res, err)
	}
	if _, err := New(nil, nil, nil, zap.NewNop()).Company(ctx, tenant); err != ErrNotConfigured {
		t.Fatalf("without auth-api: %v", err)
	}

	// The list shows the staff login with its record, never the guest or the system account.
	logins, err := svc.Logins(ctx, tenant)
	if err != nil || len(logins) != 1 || logins[0].UserID != cook || logins[0].Employee == nil || logins[0].Employee.ID != e.ID {
		t.Fatalf("logins: %+v %v", logins, err)
	}
	if _, err := svc.Link(ctx, tenant, e.ID, guest); err == nil {
		t.Fatal("a guest login was linked to an employee")
	}
	// Taken off the staff list, the login stays away until HR chooses it again.
	client.Employee.UpdateOneID(e.ID).SetDeleted(true).ExecX(ctx)
	if res, err := svc.Company(ctx, tenant); err != nil || res.Created != 0 {
		t.Fatalf("a removed employee came back: %+v %v", res, err)
	}
	if res, err := svc.Company(ctx, tenant, cook); err != nil || res.Created != 1 {
		t.Fatalf("chosen again: %+v %v", res, err)
	}
}
