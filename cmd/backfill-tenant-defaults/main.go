// Command backfill-tenant-defaults gives one company the general_hr_settings row (statutory toggles on)
// when it has none. Everything else is a platform row every company inherits. An existing row is left
// as it is.
//
// Usage:
//
//	POSTGRES_MIGRATE_URL=postgres://... go run ./cmd/backfill-tenant-defaults <tenant-slug-or-id>
package main

import (
	"context"
	"database/sql"
	"flag"
	"log"
	"strings"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/joho/godotenv"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/config"
	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authtenant"
	"github.com/Bengo-Hub/erp-api/internal/ent/generalhrsettings"
)

func main() {
	_ = godotenv.Load()
	flag.Parse()
	arg := strings.TrimSpace(flag.Arg(0))
	if arg == "" {
		log.Fatalf("usage: backfill-tenant-defaults <tenant-slug-or-id>")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	dsn := cfg.Postgres.MigrateDSN()
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, sqlDB)))
	defer func() { _ = client.Close() }()

	ctx := context.Background()

	tenantID, err := resolveTenantID(ctx, client, arg)
	if err != nil {
		log.Fatalf("resolve tenant %q: %v", arg, err)
	}

	if err := ensureGeneralHRSettings(ctx, client, tenantID); err != nil {
		log.Fatalf("ensureGeneralHRSettings: %v", err)
	}

	log.Printf("backfill-tenant-defaults: done for tenant %s", tenantID)
}

func resolveTenantID(ctx context.Context, client *ent.Client, arg string) (uuid.UUID, error) {
	if tid, err := uuid.Parse(arg); err == nil {
		return tid, nil
	}
	t, err := client.AuthTenant.Query().Where(authtenant.Slug(arg)).Only(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	return t.ID, nil
}

// ensureGeneralHRSettings creates a default statutory-toggle row (all ON) for the tenant if one
// doesn't already exist. Mirrors the shape of a properly onboarded tenant's row.
func ensureGeneralHRSettings(ctx context.Context, client *ent.Client, tenantID uuid.UUID) error {
	exists, err := client.GeneralHRSettings.Query().
		Where(generalhrsettings.TenantID(tenantID)).Exist(ctx)
	if err != nil {
		return err
	}
	if exists {
		log.Printf("  skip general_hr_settings (already configured)")
		return nil
	}
	_, err = client.GeneralHRSettings.Create().
		SetTenantID(tenantID).
		SetOvertimeNormalDays(decimal.Zero).
		SetOvertimeNonWorkingDays(decimal.Zero).
		SetOvertimeHolidays(decimal.Zero).
		SetPartialMonths("prorate_calendar").
		SetRoundOffCurrency("KES").
		SetRoundOffAmount(decimal.Zero).
		SetAllowBackwardsPayroll(false).
		SetPayeEnabled(true).
		SetNssfEnabled(true).
		SetShifEnabled(true).
		SetHousingLevyEnabled(true).
		SetNitaEnabled(true).
		Save(ctx)
	if err != nil {
		return err
	}
	log.Printf("  seeded general_hr_settings (statutory toggles ON)")
	return nil
}
