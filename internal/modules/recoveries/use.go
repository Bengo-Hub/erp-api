// Package recoveries tells how far payroll is with something it takes back from the pay: a loan, a
// staff purchase, an advance. What payroll has touched can no longer be changed or removed freely.
package recoveries

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
)

// Use says how far payroll is with one recoverable.
type Use struct {
	Recovered bool // a posted payroll took an installment
	OnDraft   bool // a payslip that is not posted yet has an installment
}

// Uses looks up recoverables of one type.
func Uses(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, kind recoveryline.RecoverableType, ids ...uuid.UUID) (map[uuid.UUID]Use, error) {
	out := map[uuid.UUID]Use{}
	if len(ids) == 0 {
		return out, nil
	}
	lines, err := orm.RecoveryLine.Query().Where(recoveryline.TenantID(tenantID),
		recoveryline.RecoverableTypeEQ(kind), recoveryline.RecoverableIDIn(ids...)).
		Select(recoveryline.FieldID, recoveryline.FieldRecoverableID, recoveryline.FieldPayslipID, recoveryline.FieldApplied).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("recoveries: %w", err)
	}
	drafts := map[uuid.UUID][]uuid.UUID{} // payslip -> recoverables
	slips := []uuid.UUID{}
	for _, l := range lines {
		if l.Applied {
			u := out[l.RecoverableID]
			u.Recovered = true
			out[l.RecoverableID] = u
			continue
		}
		if len(drafts[l.PayslipID]) == 0 {
			slips = append(slips, l.PayslipID)
		}
		drafts[l.PayslipID] = append(drafts[l.PayslipID], l.RecoverableID)
	}
	if len(slips) == 0 {
		return out, nil
	}
	// A deleted payslip keeps its lines, but it recovers nothing.
	open, err := orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.IDIn(slips...), payslip.DeleteStatus(false)).IDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("recoveries: payslips: %w", err)
	}
	for _, slip := range open {
		for _, id := range drafts[slip] {
			u := out[id]
			u.OnDraft = true
			out[id] = u
		}
	}
	return out, nil
}
