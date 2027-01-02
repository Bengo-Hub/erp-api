package leave

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

// AccrueResult reports rows processed by an accrual run.
type AccrueResult struct {
	Year      int
	Processed int
}

// balancesPerInsert keeps one insert far below the database's limit of values in a statement.
const balancesPerInsert = 500

// AccrueYear gives every active employee the days of the year for each active leave type: their own
// days (what HR set, else the type's days, counted by month in the year they join) and what they bring
// forward. It may run any number of times: days taken stay, and only what changed is written.
// Directors and shareholders get days only when the company gives them (OfficerPay.FollowLeave) or
// they also work as staff.
func (s *Service) AccrueYear(ctx context.Context, tenantID uuid.UUID, year int) (AccrueResult, error) {
	res := AccrueResult{Year: year}
	officers, err := employees.OfficerPaySpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
	if err != nil {
		return res, fmt.Errorf("leave: rules for directors: %w", err)
	}
	people, err := s.orm.Employee.Query().
		Where(employee.TenantID(tenantID), employee.Deleted(false), employee.Terminated(false),
			employees.UnderStaffRules(officers.Value.FollowLeave)).
		IDs(ctx)
	if err != nil {
		return res, fmt.Errorf("leave: accrual employees: %w", err)
	}
	// Every active type the company uses: its own and the inherited ones, with its changes.
	cats, err := s.ListCategories(ctx, tenantID)
	if err != nil {
		return res, fmt.Errorf("leave: accrual categories: %w", err)
	}
	book, err := s.openYear(ctx, s.orm, tenantID, year)
	if err != nil {
		return res, err
	}

	var missing []*ent.LeaveBalanceCreate
	for _, id := range people {
		for _, cat := range cats {
			if !cat.IsActive {
				continue
			}
			p := personType{id, cat.ID}
			entitled := book.entitled(p, cat)
			if book.balances[year][p] == nil {
				missing = append(missing, newBalance(s.orm, tenantID, p, year, entitled))
			} else if err := book.writeBalance(ctx, s.orm, tenantID, p, entitled); err != nil {
				return res, err
			}
			res.Processed++
		}
	}
	for len(missing) > 0 {
		n := min(len(missing), balancesPerInsert)
		if err := s.orm.LeaveBalance.CreateBulk(missing[:n]...).Exec(ctx); err != nil {
			return res, fmt.Errorf("leave: accrual create balances: %w", err)
		}
		missing = missing[n:]
	}
	return res, nil
}

// AccrueAllTenants runs accrual for every company with employees, for the daily job.
func (s *Service) AccrueAllTenants(ctx context.Context, year int) (int, error) {
	// Every company with employees: inherited types need no own row to accrue.
	tenantIDs, err := s.orm.Employee.Query().
		Where(employee.Deleted(false), employee.Terminated(false)).
		GroupBy(employee.FieldTenantID).Strings(ctx)
	if err != nil {
		return 0, fmt.Errorf("leave: accrual tenants: %w", err)
	}
	// One company's failure does not stop the others; the run reports all of them.
	total := 0
	var failed []error
	for _, t := range tenantIDs {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		tid, perr := uuid.Parse(t)
		if perr != nil || tid == s.systemTenant {
			continue
		}
		res, rerr := s.AccrueYear(ctx, tid, year)
		if rerr != nil {
			failed = append(failed, fmt.Errorf("tenant %s: %w", tid, rerr))
			continue
		}
		total += res.Processed
	}
	return total, errors.Join(failed...)
}
