// Package seatreport tells subscriptions-api how many active employees each tenant has, so
// plans with an employee limit bill the extra employees (C35). ERP owns the count;
// subscriptions only stores and bills it. Payroll and hiring are never blocked.
package seatreport

import (
	"context"
	"time"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
)

// Reporter is the subscriptions client call used here.
type Reporter interface {
	Enabled() bool
	ReportSeats(ctx context.Context, tenantID uuid.UUID, metric string, count int) error
}

// Cron reports the counts on a fixed interval. One replica does each run (ClaimPeriod).
type Cron struct {
	orm      *ent.Client
	rep      Reporter
	log      *zap.Logger
	interval time.Duration
}

// NewCron builds the cron. interval <= 0 defaults to 6 hours.
func NewCron(orm *ent.Client, rep Reporter, log *zap.Logger, interval time.Duration) *Cron {
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	return &Cron{orm: orm, rep: rep, log: log.Named("seatreport.cron"), interval: interval}
}

// Start launches the cron goroutine; it stops when ctx is cancelled.
func (c *Cron) Start(ctx context.Context) {
	if c.rep == nil || !c.rep.Enabled() {
		c.log.Info("seat report cron disabled: subscriptions client not configured")
		return
	}
	go func() {
		timer := time.NewTimer(2 * time.Minute)
		defer timer.Stop()
		ticker := time.NewTicker(c.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				c.runOnce(ctx)
			case <-ticker.C:
				c.runOnce(ctx)
			}
		}
	}()
	c.log.Info("seat report cron started", zap.Duration("interval", c.interval))
}

type tenantCount struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Count    int       `json:"count"`
}

// Counts returns the active (not terminated, not deleted) employee count of every tenant that
// has employee records, including tenants whose employees have all left (count 0), using two
// grouped queries rather than one query per tenant.
func Counts(ctx context.Context, orm *ent.Client) (map[uuid.UUID]int, error) {
	var all []tenantCount
	if err := orm.Employee.Query().Where(employee.Deleted(false)).
		GroupBy(employee.FieldTenantID).Aggregate(ent.Count()).Scan(ctx, &all); err != nil {
		return nil, err
	}
	var active []tenantCount
	if err := orm.Employee.Query().Where(employee.Deleted(false), employee.Terminated(false)).
		GroupBy(employee.FieldTenantID).Aggregate(ent.Count()).Scan(ctx, &active); err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]int, len(all))
	for _, t := range all {
		out[t.TenantID] = 0
	}
	for _, t := range active {
		out[t.TenantID] = t.Count
	}
	return out, nil
}

func (c *Cron) runOnce(ctx context.Context) {
	if !sharedcache.ClaimPeriod(ctx, "erp:seat-report", c.interval) {
		return
	}
	counts, err := Counts(ctx, c.orm)
	if err != nil {
		c.log.Error("employee counts failed", zap.Error(err))
		return
	}
	sent, failed := 0, 0
	for tenantID, n := range counts {
		if ctx.Err() != nil {
			return
		}
		if err := c.rep.ReportSeats(ctx, tenantID, "employees", n); err != nil {
			failed++
			c.log.Warn("employee count not reported", zap.String("tenant_id", tenantID.String()), zap.Error(err))
			continue
		}
		sent++
	}
	c.log.Info("employee counts reported", zap.Int("sent", sent), zap.Int("failed", failed))
}
