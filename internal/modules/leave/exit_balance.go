package leave

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/leavebalance"
	"github.com/Bengo-Hub/erp-api/internal/ent/leaverequest"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
)

// ExitLeave is what one leave type is worth to a person who leaves.
type ExitLeave struct {
	CategoryID     uuid.UUID       `json:"category_id"`
	Category       string          `json:"category"`
	PerYear        decimal.Decimal `json:"per_year"`
	BroughtForward decimal.Decimal `json:"brought_forward"`
	Earned         decimal.Decimal `json:"earned"` // brought forward plus the months of the exit year
	Taken          decimal.Decimal `json:"taken"`
	Unused         decimal.Decimal `json:"unused"` // below zero when leave was taken in advance
}

// ExitBalance works out the leave a person earned up to the last day and has not taken. Only paid
// types whose days carry over count: that is annual leave, which is earned. Sick, maternity or
// compassionate leave is a right to be away, not pay that is owed.
func (s *Service) ExitBalance(ctx context.Context, tenantID, employeeID uuid.UUID, rates finalpay.Settings, joined *time.Time, lastDay time.Time) ([]ExitLeave, error) {
	cats, err := s.ListCategories(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("leave: exit balance: %w", err)
	}
	year := lastDay.Year()
	out := []ExitLeave{}
	for _, c := range cats {
		if !c.IsActive || !c.IsPaid || !c.AllowCarryover {
			continue
		}
		perYear, carried, err := s.entitlementParts(ctx, tenantID, employeeID, c, year, year-1)
		if err != nil {
			return nil, err
		}
		l := ExitLeave{CategoryID: c.ID, Category: c.Name, PerYear: perYear, BroughtForward: carried,
			Earned: finalpay.EarnedLeave(rates, perYear, carried, joined, lastDay)}
		bal, err := s.orm.LeaveBalance.Query().Where(leavebalance.TenantID(tenantID), leavebalance.EmployeeID(employeeID),
			leavebalance.CategoryID(c.ID), leavebalance.Year(year)).First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return nil, fmt.Errorf("leave: exit balance: %w", err)
		}
		if bal != nil {
			l.Taken = bal.DaysTaken
		}
		// Leave approved for after the last day will not be taken.
		later, err := s.orm.LeaveRequest.Query().Where(leaverequest.TenantID(tenantID), leaverequest.EmployeeID(employeeID),
			leaverequest.CategoryID(c.ID), leaverequest.StatusEQ(leaverequest.StatusApproved),
			leaverequest.StartDateGTE(utcDay(lastDay).AddDate(0, 0, 1)),
			leaverequest.StartDateLT(time.Date(year+1, time.January, 1, 0, 0, 0, 0, time.UTC))).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("leave: exit balance: %w", err)
		}
		for _, r := range later {
			l.Taken = l.Taken.Sub(r.DaysRequested)
		}
		l.Unused = l.Earned.Sub(l.Taken)
		out = append(out, l)
	}
	return out, nil
}
