package leave

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/leavecategory"
	"github.com/Bengo-Hub/erp-api/internal/ent/leaveentitlement"
)

// ErrEntitlementNotFound is returned for an entitlement id the tenant does not have.
var ErrEntitlementNotFound = errors.New("entitlement not found")

// DeleteEntitlement removes a person's own entitlement and, like the daily accrual, sets their
// existing balance of that type and year back to the type's days plus what was brought forward.
// Days already taken stay. A missing balance is not created.
func (s *Service) DeleteEntitlement(ctx context.Context, tenantID, id uuid.UUID) error {
	row, err := s.orm.LeaveEntitlement.Query().
		Where(leaveentitlement.TenantID(tenantID), leaveentitlement.ID(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return ErrEntitlementNotFound
	}
	if err != nil {
		return fmt.Errorf("leave: load entitlement: %w", err)
	}
	if err := s.orm.LeaveEntitlement.DeleteOne(row).Exec(ctx); err != nil {
		return fmt.Errorf("leave: delete entitlement: %w", err)
	}
	book, err := s.openYear(ctx, s.orm, tenantID, row.Year, row.EmployeeID)
	if err != nil {
		return err
	}
	p := personType{row.EmployeeID, row.CategoryID}
	if book.balances[row.Year][p] == nil {
		return nil
	}
	cat, err := s.orm.LeaveCategory.Query().Where(leavecategory.ID(row.CategoryID),
		leavecategory.TenantIDIn(tenantID, s.systemTenant)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("leave: load leave type: %w", err)
	}
	if cat, err = s.withChanges(ctx, s.orm, tenantID, cat); err != nil {
		return err
	}
	return book.writeBalance(ctx, s.orm, tenantID, p, book.entitled(p, cat))
}
