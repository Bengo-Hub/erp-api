// Command migrate applies the erp-api Atlas versioned migrations to Postgres.
// It is the production migration entrypoint (the HTTP server never auto-migrates in
// prod — see cmd/server). Mirrors inventory-service/cmd/migrate.
//
// Usage:
//
//	POSTGRES_MIGRATE_URL=postgres://... go run ./cmd/migrate
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/joho/godotenv"

	"github.com/Bengo-Hub/erp-api/internal/config"
	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/migrate"
)

// migrationLockKey serialises concurrent migration runs (any constant unique to this service).
const migrationLockKey int64 = 0x6572705f6d696772 // "erp_migr"

func main() {
	_ = godotenv.Load()

	// migrate connects DIRECTLY to postgresql (bypasses pgbouncer) per platform convention.
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	dsn := cfg.Postgres.MigrateDSN()
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/bengo_erp?sslmode=disable"
	}

	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()

	if err := sqlDB.Ping(); err != nil {
		log.Fatalf("db ping: %v", err)
	}

	ctx := context.Background()
	// One connection, so the advisory lock and every migration statement share one session; the
	// lock makes concurrent runs (two replicas' init containers) apply migrations one at a time.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	if _, err := sqlDB.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockKey); err != nil {
		log.Fatalf("acquire migration lock: %v", err)
	}
	unlock := func() {
		if _, err := sqlDB.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", migrationLockKey); err != nil {
			log.Printf("release migration lock: %v", err)
		}
	}

	drv := entsql.OpenDB(dialect.Postgres, sqlDB)
	client := ent.NewClient(ent.Driver(drv))
	defer func() { _ = client.Close() }()

	if err := dropRetiredIndexes(ctx, sqlDB); err != nil {
		unlock()
		log.Fatalf("drop retired indexes: %v", err)
	}
	if err := fringeBenefitOff(ctx, sqlDB); err != nil {
		unlock()
		log.Fatalf("switch fringe benefit off: %v", err)
	}
	if err := client.Schema.Create(ctx, schema.WithDir(migrate.Dir)); err != nil {
		unlock()
		log.Fatalf("apply migrations: %v", err)
	}
	unlock()

	fmt.Println("erp-api migrations applied successfully")
}

// retiredIndexes are unique indexes the schema no longer declares. The online diff never drops an
// index (WithDropIndex is off), so one that would now reject valid rows is dropped here first.
//
//   - timesheetentry_tenant_id_timesheet_id_date: one entry per date allowed a single project a
//     day. Entries are now unique per (date, project, task), the index Schema.Create adds below.
var retiredIndexes = []string{"timesheetentry_tenant_id_timesheet_id_date"}

// retiredColumns are columns the schema no longer declares. The online diff never drops a column
// (WithDropColumn is off), so each is dropped here, idempotently.
//
//   - company_settings.officer_remuneration_policy: the officer pay policy is now the inherited
//     AppSetting "officer_remuneration" (platform default, company override), 2026-12-02.
var retiredColumns = [][2]string{{"company_settings", "officer_remuneration_policy"}}

// fringeBenefitOff undoes the first default of the fringe benefit switch. The column came with "true"
// for every loan and loan type already there, which nobody chose. It acts only while the column still
// has that default, so a switch HR turns on later stays on.
func fringeBenefitOff(ctx context.Context, db *sql.DB) error {
	for _, table := range []string{"employee_loans", "loan_types"} {
		var old bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = 'fringe_benefit' AND column_default = 'true')`,
			table).Scan(&old); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		if !old {
			continue
		}
		if _, err := db.ExecContext(ctx, `UPDATE "`+table+`" SET "fringe_benefit" = false WHERE "fringe_benefit"`); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		if _, err := db.ExecContext(ctx, `ALTER TABLE "`+table+`" ALTER COLUMN "fringe_benefit" SET DEFAULT false`); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

func dropRetiredIndexes(ctx context.Context, db *sql.DB) error {
	for _, name := range retiredIndexes {
		if _, err := db.ExecContext(ctx, `DROP INDEX IF EXISTS "`+name+`"`); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, c := range retiredColumns {
		if _, err := db.ExecContext(ctx, `ALTER TABLE IF EXISTS "`+c[0]+`" DROP COLUMN IF EXISTS "`+c[1]+`"`); err != nil {
			return fmt.Errorf("%s.%s: %w", c[0], c[1], err)
		}
	}
	return nil
}
