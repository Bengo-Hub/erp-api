package employees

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
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
)

// staffTestClient opens a throwaway schema on ERP_TEST_DATABASE_URL (skips without it).
func staffTestClient(t *testing.T) *ent.Client {
	t.Helper()
	url := os.Getenv("ERP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ERP_TEST_DATABASE_URL not set")
	}
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "erp_staff_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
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

func addTenant(t *testing.T, c *ent.Client, slug string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if err := c.AuthTenant.Create().SetID(id).SetSlug(slug).SetName(slug).Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	return id
}

func addOutlet(t *testing.T, c *ent.Client, tenant uuid.UUID, name string, hq bool, status string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if err := c.AuthOutlet.Create().SetID(id).SetTenantID(tenant).SetName(name).SetIsHq(hq).SetStatus(status).
		Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestProjectAuthMember covers every SSO path's decision on Postgres: staff are created and kept
// in step, customers and system accounts never get an Employee or a CustomUser, an event without
// roles only updates, and a removed record is never re-created.
func TestProjectAuthMember(t *testing.T) {
	c := staffTestClient(t)
	ctx := context.Background()
	tenant := addTenant(t, c, "acme")
	svc := NewService(c)

	member := func(roles []string) AuthMember {
		id := uuid.New()
		return AuthMember{TenantID: tenant, AuthUserID: id, Email: id.String()[:8] + "@acme.test", FullName: "Jane " + id.String()[:8], Roles: roles}
	}
	customUsers := func() int {
		n, err := c.CustomUser.Query().Count(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A customer never becomes an employee, and gets no login shadow here.
	cust := member([]string{"customer"})
	row, out, err := svc.ProjectAuthMember(ctx, cust)
	if err != nil || row != nil || out != SyncSkippedNonStaff {
		t.Fatalf("customer: row=%v out=%s err=%v", row, out, err)
	}
	if customUsers() != 0 {
		t.Fatal("customer got a CustomUser")
	}

	// A system account never becomes an employee, even with superuser.
	sys := member([]string{"superuser", "admin"})
	sys.AccountType = AccountTypeSystem
	if row, out, err = svc.ProjectAuthMember(ctx, sys); err != nil || row != nil || out != SyncSkippedSystem {
		t.Fatalf("system: row=%v out=%s err=%v", row, out, err)
	}

	// A person with superuser alone is staff (the platform owner is staff of his company).
	owner := member([]string{"superuser"})
	if row, out, err = svc.ProjectAuthMember(ctx, owner); err != nil || row == nil || out != SyncCreated {
		t.Fatalf("superuser person: row=%v out=%s err=%v", row, out, err)
	}

	// Roles unknown (an email change) and no record: nothing is created.
	unknown := member(nil)
	if row, out, err = svc.ProjectAuthMember(ctx, unknown); err != nil || row != nil || out != SyncSkippedRolesUnknown {
		t.Fatalf("unknown: row=%v out=%s err=%v", row, out, err)
	}

	// Staff are created, then updated (no duplicate) by an event without roles.
	staff := member([]string{"cashier", "customer"})
	first, out, err := svc.ProjectAuthMember(ctx, staff)
	if err != nil || first == nil || out != SyncCreated {
		t.Fatalf("staff create: out=%s err=%v", out, err)
	}
	staff.Roles, staff.FullName = nil, "Jane Wanjiru"
	again, out, err := svc.ProjectAuthMember(ctx, staff)
	if err != nil || again == nil || again.ID != first.ID || out != SyncUpdated || again.LastName != "Wanjiru" {
		t.Fatalf("staff update: row=%v out=%s err=%v", again, out, err)
	}

	// HR's legal name and work email stay when the login changes later; what HR left alone follows.
	hr := member([]string{"waiter"})
	hr.FullName = "Brian"
	named, _, err := svc.ProjectAuthMember(ctx, hr)
	if err != nil {
		t.Fatal(err)
	}
	named.Update().SetFirstName("Brian").SetLastName("Odhiambo Otieno").ExecX(ctx)
	hr.FullName, hr.Email = "Brayo", "new-"+hr.Email
	if named, _, err = svc.ProjectAuthMember(ctx, hr); err != nil || named.FirstName != "Brian" || named.LastName != "Odhiambo Otieno" || named.Email != hr.Email {
		t.Fatalf("login renamed after HR edited the name: %s %s %s, %v", named.FirstName, named.LastName, named.Email, err)
	}

	// Staff turned customer: the record is kept untouched for review.
	staff.Roles, staff.FullName = []string{"customer"}, "Changed Name"
	kept, out, err := svc.ProjectAuthMember(ctx, staff)
	if err != nil || kept == nil || kept.ID != first.ID || out != SyncKeptNonStaff || kept.LastName != "Wanjiru" {
		t.Fatalf("staff turned customer: row=%v out=%s err=%v", kept, out, err)
	}

	// A removed (soft-deleted) employee is never re-created by a later event.
	if err := svc.SoftDelete(ctx, tenant, first.ID); err != nil {
		t.Fatal(err)
	}
	staff.Roles = []string{"cashier"}
	if _, _, err := svc.ProjectAuthMember(ctx, staff); err != nil {
		t.Fatal(err)
	}
	n, err := c.Employee.Query().Where(employee.TenantID(tenant), employee.Email(staff.Email)).Count(ctx)
	if err != nil || n != 1 {
		t.Fatalf("records for the removed person = %d, %v", n, err)
	}
	if e, _ := c.Employee.Get(ctx, first.ID); !e.Deleted {
		t.Fatal("removed employee was restored")
	}

	// The company policy decides: a tenant listing no non-staff roles makes a customer staff.
	open := NewService(c).WithStaffRoles(func(context.Context, uuid.UUID) StaffRoles { return StaffRoles{} })
	if row, out, err = open.ProjectAuthMember(ctx, member([]string{"customer"})); err != nil || row == nil || out != SyncCreated {
		t.Fatalf("custom policy: row=%v out=%s err=%v", row, out, err)
	}

	// A POS staff purchase vouches for staff when no roles are known.
	vouched := member(nil)
	vouched.VouchedStaff = true
	if row, out, err = svc.ProjectAuthMember(ctx, vouched); err != nil || row == nil || out != SyncCreated {
		t.Fatalf("vouched: row=%v out=%s err=%v", row, out, err)
	}
}

// TestSoleOutletLinking: with one outlet every new employee is linked to it (HR create and SSO
// sync) and the backfill links the rest once; a second outlet leaves existing links alone and
// new employees get the HQ default or no outlet.
func TestSoleOutletLinking(t *testing.T) {
	c := staffTestClient(t)
	ctx := context.Background()
	tenant := addTenant(t, c, "single")
	svc := NewService(c)

	// Records from before the outlet existed.
	old, err := svc.Create(ctx, tenant, CreateInput{FirstName: "Old", LastName: "Hand"})
	if err != nil || old.OutletID != nil {
		t.Fatalf("no outlet yet: %v %v", old, err)
	}
	gone, err := svc.Create(ctx, tenant, CreateInput{FirstName: "Gone", LastName: "Away"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SoftDelete(ctx, tenant, gone.ID); err != nil {
		t.Fatal(err)
	}
	addOutlet(t, c, tenant, "Archived", false, "archived") // not active: never a default
	only := addOutlet(t, c, tenant, "Main", false, "active")

	hr, err := svc.Create(ctx, tenant, CreateInput{FirstName: "New", LastName: "Hire"})
	if err != nil || hr.OutletID == nil || *hr.OutletID != only {
		t.Fatalf("HR create: outlet %v, %v", hr.OutletID, err)
	}
	sso, _, err := svc.ProjectAuthMember(ctx, AuthMember{TenantID: tenant, AuthUserID: uuid.New(), Email: "s@x.test", FullName: "Sso Staff", Roles: []string{"cashier"}})
	if err != nil || sso.OutletID == nil || *sso.OutletID != only {
		t.Fatalf("SSO create: %v %v", sso, err)
	}

	// Dry run counts, apply links, a repeat links nothing.
	if o, n, err := svc.SoleOutletBackfill(ctx, tenant, false); err != nil || o == nil || *o != only || n != 1 {
		t.Fatalf("dry run: %v %d %v", o, n, err)
	}
	if e, _ := c.Employee.Get(ctx, old.ID); e.OutletID != nil {
		t.Fatal("dry run wrote")
	}
	if _, n, err := svc.SoleOutletBackfill(ctx, tenant, true); err != nil || n != 1 {
		t.Fatalf("apply: %d %v", n, err)
	}
	if _, n, err := svc.SoleOutletBackfill(ctx, tenant, true); err != nil || n != 0 {
		t.Fatalf("repeat: %d %v", n, err)
	}
	if e, _ := c.Employee.Get(ctx, gone.ID); e.OutletID != nil {
		t.Fatal("a deleted employee was linked")
	}

	// A second outlet: existing links stay, the backfill stands down, no HQ means no default.
	second := addOutlet(t, c, tenant, "Branch", false, "active")
	if o, n, err := svc.SoleOutletBackfill(ctx, tenant, true); err != nil || o != nil || n != 0 {
		t.Fatalf("two outlets backfill: %v %d %v", o, n, err)
	}
	if e, _ := c.Employee.Get(ctx, old.ID); e.OutletID == nil || *e.OutletID != only {
		t.Fatal("existing link changed")
	}
	none, err := svc.Create(ctx, tenant, CreateInput{FirstName: "Needs", LastName: "Choice"})
	if err != nil || none.OutletID != nil {
		t.Fatalf("two outlets, no HQ: %v %v", none.OutletID, err)
	}
	chosen, err := svc.Create(ctx, tenant, CreateInput{FirstName: "Chose", LastName: "Branch", OutletID: &second})
	if err != nil || chosen.OutletID == nil || *chosen.OutletID != second {
		t.Fatalf("explicit choice: %v %v", chosen.OutletID, err)
	}
	// An HQ becomes the default for new employees.
	if err := c.AuthOutlet.UpdateOneID(only).SetIsHq(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	hq, err := svc.Create(ctx, tenant, CreateInput{FirstName: "Hq", LastName: "Default"})
	if err != nil || hq.OutletID == nil || *hq.OutletID != only {
		t.Fatalf("HQ default: %v %v", hq.OutletID, err)
	}
	// An outlet auth-api names wins over the default; a later sync without one keeps it.
	m := AuthMember{TenantID: tenant, AuthUserID: uuid.New(), Email: "t@x.test", FullName: "T T", Roles: []string{"cashier"}, OutletID: &second}
	if row, _, err := svc.ProjectAuthMember(ctx, m); err != nil || row.OutletID == nil || *row.OutletID != second {
		t.Fatalf("named outlet: %v %v", row, err)
	}
	m.OutletID = nil
	if row, _, err := svc.ProjectAuthMember(ctx, m); err != nil || row.OutletID == nil || *row.OutletID != second {
		t.Fatalf("sync without outlet moved the link: %v %v", row, err)
	}
}
