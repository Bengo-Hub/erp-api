package seatreport

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// seatTestClient opens a throwaway schema on ERP_TEST_DATABASE_URL (skips without it).
func seatTestClient(t *testing.T) *ent.Client {
	t.Helper()
	url := os.Getenv("ERP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ERP_TEST_DATABASE_URL not set")
	}
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "erp_seat_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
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

func TestCountsActiveEmployeesPerTenant(t *testing.T) {
	orm := seatTestClient(t)
	ctx := context.Background()
	a, b := uuid.New(), uuid.New()
	add := func(tenant uuid.UUID, terminated, deleted bool) {
		if _, err := orm.Employee.Create().SetTenantID(tenant).SetTerminated(terminated).SetDeleted(deleted).Save(ctx); err != nil {
			t.Fatal(err)
		}
	}
	add(a, false, false)
	add(a, false, false)
	add(a, true, false) // left: not counted
	add(a, false, true) // deleted: not counted
	add(b, true, false) // tenant whose staff have all left reports 0

	got, err := Counts(ctx, orm)
	if err != nil {
		t.Fatal(err)
	}
	if got[a] != 2 {
		t.Fatalf("tenant a: got %d, want 2", got[a])
	}
	if n, ok := got[b]; !ok || n != 0 {
		t.Fatalf("tenant b: got %d (present %v), want 0", n, ok)
	}
}
