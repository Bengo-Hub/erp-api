package exits

import (
	"context"
	"errors"
	"fmt"
	"time"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// metaEndedByExit marks a contract an exit ended, so a reinstatement can bring it back.
const metaEndedByExit = "ended_by_exit"

// Close marks the person as left now instead of waiting for the hourly job.
func (s *Service) Close(ctx context.Context, tenantID, id uuid.UUID) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.Status != employeeexit.StatusOpen {
		return nil, refuse.Because("only an open exit can be closed")
	}
	if !utcDay(x.LastWorkingDay).Before(s.today(ctx, tenantID)) {
		return nil, refuse.Because("the last working day (%s) has not passed yet", x.LastWorkingDay.Format("2 January 2006"))
	}
	if err := s.close(ctx, x); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, id)
}

// close ends the employment: the person is marked as left on their last day (which publishes
// erp.employee.upserted for POS, projects and logistics) and their running contracts end. Clearance
// points that are still open can be finished afterwards.
func (s *Service) close(ctx context.Context, x *ent.EmployeeExit) error {
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("exits: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := tx.EmployeeExit.Update().Where(employeeexit.ID(x.ID), employeeexit.StatusEQ(employeeexit.StatusOpen)).
		SetStatus(employeeexit.StatusClosed).SetClosedAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return fmt.Errorf("exits: close: %w", err)
	}
	if n == 0 {
		return nil // closed or cancelled meanwhile
	}
	if _, err := tx.Employee.UpdateOneID(x.EmployeeID).Where(employee.TenantID(x.TenantID)).
		SetTerminated(true).SetTerminatedAt(x.LastWorkingDay).Save(ctx); err != nil {
		return fmt.Errorf("exits: mark as left: %w", err)
	}
	running, err := tx.Contract.Query().Where(contract.TenantID(x.TenantID), contract.EmployeeID(x.EmployeeID), contract.Status("active")).All(ctx)
	if err != nil {
		return fmt.Errorf("exits: contracts: %w", err)
	}
	for _, c := range running {
		if err := tx.Contract.UpdateOneID(c.ID).SetStatus("terminated").SetMetadata(withMeta(c.Metadata, metaEndedByExit, x.ID.String())).Exec(ctx); err != nil {
			return fmt.Errorf("exits: end contract: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("exits: commit: %w", err)
	}
	if s.closed != nil {
		s.closed(ctx, x.TenantID, x.ID)
	}
	return nil
}

// withMeta copies a metadata map with one key set, or removed when value is empty.
func withMeta(meta map[string]any, key, value string) map[string]any {
	out := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		out[k] = v
	}
	if value == "" {
		delete(out, key)
	} else {
		out[key] = value
	}
	return out
}

// Reinstate puts a person who left back on staff. Exits whose final pay was not posted for payment
// are called off, and the contracts they ended run again; an exit that was paid stays as the record
// of the earlier employment.
func (s *Service) Reinstate(ctx context.Context, tenantID, employeeID uuid.UUID) error {
	e, err := s.emp.Get(ctx, tenantID, employeeID)
	if err != nil {
		return err
	}
	if !e.Terminated {
		return nil
	}
	rows, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeID(employeeID),
		employeeexit.StatusEQ(employeeexit.StatusClosed)).All(ctx)
	if err != nil {
		return fmt.Errorf("exits: reinstate: %w", err)
	}
	ended := map[string]bool{}
	for _, x := range rows {
		paid, err := s.paid(ctx, x)
		if err != nil {
			return err
		}
		if paid {
			continue
		}
		if err := s.cancel(ctx, x, "Reinstated"); err != nil {
			return err
		}
		ended[x.ID.String()] = true
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("exits: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Employee.UpdateOneID(employeeID).Where(employee.TenantID(tenantID)).
		SetTerminated(false).ClearTerminatedAt().Save(ctx); err != nil {
		return fmt.Errorf("exits: reinstate: %w", err)
	}
	if len(ended) > 0 {
		old, err := tx.Contract.Query().Where(contract.TenantID(tenantID), contract.EmployeeID(employeeID), contract.Status("terminated")).All(ctx)
		if err != nil {
			return fmt.Errorf("exits: contracts: %w", err)
		}
		for _, c := range old {
			by, _ := c.Metadata[metaEndedByExit].(string)
			if !ended[by] {
				continue
			}
			if err := tx.Contract.UpdateOneID(c.ID).SetStatus("active").SetMetadata(withMeta(c.Metadata, metaEndedByExit, "")).Exec(ctx); err != nil {
				return fmt.Errorf("exits: contract back: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("exits: commit: %w", err)
	}
	return nil
}

// CloseDue closes every open exit whose last working day has passed where the company is. One
// failure does not stop the others.
func (s *Service) CloseDue(ctx context.Context) (int, error) {
	// No zone is more than 14 hours ahead of UTC; the exact day is checked per company below.
	rows, err := s.orm.EmployeeExit.Query().Where(employeeexit.StatusEQ(employeeexit.StatusOpen),
		employeeexit.LastWorkingDayLT(utcDay(time.Now().UTC().Add(14*time.Hour)))).
		Order(ent.Asc(employeeexit.FieldLastWorkingDay)).Limit(500).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("exits: due: %w", err)
	}
	today := map[uuid.UUID]time.Time{}
	closed := 0
	var failed []error
	for _, x := range rows {
		if err := ctx.Err(); err != nil {
			return closed, err
		}
		day, ok := today[x.TenantID]
		if !ok {
			day = s.today(ctx, x.TenantID)
			today[x.TenantID] = day
		}
		if !utcDay(x.LastWorkingDay).Before(day) {
			continue
		}
		if err := s.close(ctx, x); err != nil {
			failed = append(failed, fmt.Errorf("exit %s: %w", x.ID, err))
			continue
		}
		closed++
	}
	return closed, errors.Join(failed...)
}

// closeInterval is how often the job looks; an hour keeps the day change of every zone close.
const closeInterval = time.Hour

// StartCloseJob runs CloseDue every hour until ctx ends; one pod does it per hour.
func (s *Service) StartCloseJob(ctx context.Context, log *zap.Logger) {
	log = log.Named("exits.close_job")
	run := func() {
		if !sharedcache.ClaimPeriod(ctx, "erp:exits-close", closeInterval) {
			return
		}
		n, err := s.CloseDue(ctx)
		if err != nil {
			log.Error("closing exits failed", zap.Int("closed", n), zap.Error(err))
			return
		}
		if n > 0 {
			log.Info("exits closed", zap.Int("closed", n))
		}
	}
	go func() {
		first := time.NewTimer(45 * time.Second)
		defer first.Stop()
		tick := time.NewTicker(closeInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-first.C:
				run()
			case <-tick.C:
				run()
			}
		}
	}()
}
