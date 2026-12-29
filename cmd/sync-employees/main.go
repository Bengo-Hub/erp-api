// Command sync-employees works on a company's employee roster from auth-api's member list
// (GET /api/v1/s2s/{tenant}/users, X-API-Key: INTERNAL_SERVICE_KEY). It mirrors the cmd/seed
// bootstrap (config.Load + Ent over the runtime DSN). It has three modes:
//
//   - default (backfill, writes): the company sync of internal/modules/staffsync, the same as the
//     "Bring in staff from logins" button: outlets first, then every staff login. System
//     accounts and members whose roles are all non-staff (the staff role policy, see
//     GET /business/staff-roles) are skipped. Then keyless junk employees (user_id IS NULL and
//     blank names) are soft-deleted.
//   - --review-non-staff (read only): lists, per company, the current employee records whose SSO
//     member is not staff (all roles non-staff, a customer kind or a system account) with their
//     payslip, contract and attendance counts. "candidate" rows have no such history and are the
//     ones HR may remove after review. Nothing is changed or deleted.
//   - --link-sole-outlet (dry run unless --apply): for a company with exactly one active outlet,
//     links every current employee without an outlet to it. Companies with no outlet or several
//     are left alone. Safe to repeat.
//
// Usage:
//
//	INTERNAL_SERVICE_KEY=... AUTH_SERVICE_URL=https://sso... \
//	  go run ./cmd/sync-employees [--review-non-staff | --link-sole-outlet [--apply]] <tenant-slug-or-id> | --all
//
// It DOES NOT hardcode any tenant id or user data, and is intended to be run manually after
// review, NOT against prod automatically.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/joho/godotenv"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/config"
	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authtenant"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/staffsync"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/services/usersync"
)

type target struct {
	tenantID uuid.UUID
	ref      string // slug or id passed to the S2S endpoint
}

func main() {
	_ = godotenv.Load()

	all := flag.Bool("all", false, "every tenant in the local auth_tenant shadow table")
	review := flag.Bool("review-non-staff", false, "read only: list employee records whose SSO member is not staff")
	linkOutlet := flag.Bool("link-sole-outlet", false, "link employees without an outlet to the company's only outlet (dry run unless --apply)")
	apply := flag.Bool("apply", false, "with --link-sole-outlet: write the links")
	flag.Parse()
	arg := strings.TrimSpace(flag.Arg(0))

	if !*all && arg == "" {
		log.Fatalf("usage: sync-employees [--review-non-staff | --link-sole-outlet [--apply]] <tenant-slug-or-id> | --all")
	}
	if *review && *linkOutlet {
		log.Fatalf("--review-non-staff and --link-sole-outlet are separate runs")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	// Runtime DSN (pgbouncer): the default mode is a read+write backfill against live tables.
	sqlDB, err := sql.Open("pgx", cfg.Postgres.DSN())
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, sqlDB)))
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	// The staff role policy is the inherited setting: platform row, then the company's override.
	platformTenant, _ := uuid.Parse(cfg.Payroll.SystemTenantID)
	svc := employees.NewService(client).WithSystemTenant(platformTenant).
		WithStaffRoles(doctemplates.NewService(client, platformTenant).EffectiveStaffRoles)

	targets, err := resolveTargets(ctx, client, *all, arg)
	if err != nil {
		log.Fatal(err)
	}

	if *linkOutlet {
		linkSoleOutlets(ctx, svc, targets, *apply)
		return
	}

	members := platformauth.NewMemberDirectory(cfg.Auth.ServiceURL, cfg.Auth.APIKey).WithTimeout(20 * time.Second)
	if members == nil {
		log.Fatalf("INTERNAL_SERVICE_KEY and AUTH_SERVICE_URL are required for the auth-api member list")
	}
	zlog, err := zap.NewProduction()
	if err != nil {
		log.Fatal(err)
	}
	syncer := staffsync.New(members, svc, usersync.NewTenantSyncer(client, zlog), zlog)
	if *review {
		reviewNonStaff(ctx, svc, syncer, targets)
		return
	}
	backfill(ctx, svc, syncer, targets)
}

// resolveTargets is every tenant of the local auth_tenant shadow (--all) or the one named.
func resolveTargets(ctx context.Context, client *ent.Client, all bool, arg string) ([]target, error) {
	if !all {
		tid, err := resolveTenantID(ctx, client, arg)
		if err != nil {
			return nil, fmt.Errorf("resolve tenant %q: %w", arg, err)
		}
		return []target{{tenantID: tid, ref: arg}}, nil
	}
	tenants, err := client.AuthTenant.Query().All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list local tenants: %w", err)
	}
	var out []target
	for _, t := range tenants {
		ref := t.Slug
		if ref == "" {
			ref = t.ID.String()
		}
		out = append(out, target{tenantID: t.ID, ref: ref})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--all: no tenants found in the local auth_tenant shadow")
	}
	return out, nil
}

func backfill(ctx context.Context, svc *employees.Service, syncer *staffsync.Service, targets []target) {
	totals := map[employees.SyncOutcome]int{}
	totalDeleted := 0
	for _, t := range targets {
		res, err := syncer.Company(ctx, t.tenantID)
		if err != nil {
			log.Printf("tenant %s: sync failed: %v (skipping)", t.ref, err)
			continue
		}
		for outcome, n := range res.Outcomes {
			totals[outcome] += n
		}
		deleted, derr := svc.SoftDeleteBlankPlaceholders(ctx, t.tenantID)
		if derr != nil {
			log.Printf("tenant %s: soft-delete blank placeholders failed: %v", t.ref, derr)
		}
		totalDeleted += deleted
		log.Printf("tenant %s (%s): outlets %d, %v, failed %d, blank placeholders soft_deleted: %d", t.ref, t.tenantID, res.Outlets, res.Outcomes, res.Failed, deleted)
	}
	log.Printf("sync-employees complete: tenants %d, %v, blank placeholders soft_deleted: %d", len(targets), totals, totalDeleted)
}

func reviewNonStaff(ctx context.Context, svc *employees.Service, syncer *staffsync.Service, targets []target) {
	type tenantReport struct {
		Tenant     string                       `json:"tenant"`
		TenantID   uuid.UUID                    `json:"tenant_id"`
		Employees  []employees.NonStaffEmployee `json:"employees"`
		Candidates int                          `json:"candidates"`
	}
	var report []tenantReport
	for _, t := range targets {
		// Every member: the review looks for employee records of non-staff members.
		list, err := syncer.Members(ctx, t.tenantID, t.ref, "")
		if err != nil {
			log.Printf("tenant %s: list members failed: %v (skipping)", t.ref, err)
			continue
		}
		rows, err := svc.NonStaffReview(ctx, t.tenantID, list)
		if err != nil {
			log.Printf("tenant %s: review failed: %v", t.ref, err)
			continue
		}
		if len(rows) == 0 {
			continue
		}
		r := tenantReport{Tenant: t.ref, TenantID: t.tenantID, Employees: rows}
		for _, row := range rows {
			if row.Candidate {
				r.Candidates++
			}
		}
		report = append(report, r)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		log.Fatal(err)
	}
	log.Printf("review complete (read only, nothing changed): %d companies with non-staff employee records", len(report))
}

func linkSoleOutlets(ctx context.Context, svc *employees.Service, targets []target, apply bool) {
	mode := "dry run (pass --apply to write)"
	if apply {
		mode = "applied"
	}
	total := 0
	for _, t := range targets {
		outlet, n, err := svc.SoleOutletBackfill(ctx, t.tenantID, apply)
		if err != nil {
			log.Printf("tenant %s: %v", t.ref, err)
			continue
		}
		if outlet == nil {
			continue // no outlet, or several: links are an explicit choice
		}
		total += n
		log.Printf("tenant %s (%s): outlet %s, employees linked: %d", t.ref, t.tenantID, outlet, n)
	}
	log.Printf("link-sole-outlet %s: %d employees", mode, total)
}

// resolveTenantID resolves a slug/UUID arg to the tenant UUID using the local auth_tenant
// shadow (slug) or by parsing the arg directly (UUID).
func resolveTenantID(ctx context.Context, client *ent.Client, arg string) (uuid.UUID, error) {
	if tid, err := uuid.Parse(arg); err == nil {
		return tid, nil
	}
	t, err := client.AuthTenant.Query().Where(authtenant.Slug(arg)).Only(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("tenant slug not found in local shadow (run the tenant-sync first): %w", err)
	}
	return t.ID, nil
}
