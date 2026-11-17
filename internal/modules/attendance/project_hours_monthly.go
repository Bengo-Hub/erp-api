package attendance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// MaxProjectHoursMonths caps how many calendar months one ProjectHoursMonthly call may cover.
const MaxProjectHoursMonths = 24

// ErrMonthRange is returned for a reversed month range or one longer than MaxProjectHoursMonths.
var ErrMonthRange = errors.New("attendance: from must not be after to, and the range may cover at most 24 months")

// MonthHours is one calendar month of approved time on a project. ApprovedHours is every approved
// entry; BillableHours the approved entries marked billable; UnbilledBillableHours the billable
// ones no billing run has reserved yet. projects-api reads it for retainer allowances, overage and
// rollover.
type MonthHours struct {
	Month                 string          `json:"month"`
	ApprovedHours         decimal.Decimal `json:"approved_hours"`
	BillableHours         decimal.Decimal `json:"billable_hours"`
	UnbilledBillableHours decimal.Decimal `json:"unbilled_billable_hours"`
}

// ProjectMonths is one project's months, every month of the range in order, zero when no time.
type ProjectMonths struct {
	ProjectID uuid.UUID    `json:"project_id"`
	Months    []MonthHours `json:"months"`
}

// projectHoursMonthlySQL sums regular plus overtime hours of approved timesheets per project and
// calendar month (of the entry's date, as stored) in one grouped query.
const projectHoursMonthlySQL = `SELECT e.project_id,
  to_char(date_trunc('month', e.date AT TIME ZONE 'UTC'), 'YYYY-MM'),
  COALESCE(SUM(COALESCE(e.regular_hours, 0) + COALESCE(e.overtime_hours, 0)), 0)::text,
  COALESCE(SUM(COALESCE(e.regular_hours, 0) + COALESCE(e.overtime_hours, 0)) FILTER (WHERE e.billable), 0)::text,
  COALESCE(SUM(COALESCE(e.regular_hours, 0) + COALESCE(e.overtime_hours, 0)) FILTER (
    WHERE e.billable AND e.metadata->>'billing_ref' IS NULL), 0)::text
FROM timesheet_entries e
JOIN timesheets t ON t.id = e.timesheet_id AND t.tenant_id = $1 AND t.status = 'approved'
WHERE e.tenant_id = $1 AND e.project_id = ANY($2::uuid[])
  AND e.date >= $3 AND e.date < $4
GROUP BY 1, 2`

// monthsBetween lists the YYYY-MM months from the month of from to the month of to, inclusive.
func monthsBetween(from, to time.Time) []string {
	out := []string{}
	for m := firstOfMonth(from); !m.After(to); m = m.AddDate(0, 1, 0) {
		out = append(out, m.Format("2006-01"))
	}
	return out
}

func firstOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// ProjectHoursMonthly sums the approved hours of each project per calendar month from the month
// of from to the month of to (inclusive), in one grouped query. Every project asked comes back, in
// the order asked, with every month of the range (zero when no time).
func (s *Service) ProjectHoursMonthly(ctx context.Context, tenantID uuid.UUID, projectIDs []uuid.UUID, from, to time.Time) ([]ProjectMonths, error) {
	if len(projectIDs) > MaxProjectHoursBatch {
		return nil, fmt.Errorf("attendance: at most %d projects per call", MaxProjectHoursBatch)
	}
	lo, last := firstOfMonth(from), firstOfMonth(to)
	if last.Before(lo) {
		return nil, ErrMonthRange
	}
	months := monthsBetween(lo, last)
	if len(months) > MaxProjectHoursMonths {
		return nil, ErrMonthRange
	}
	if len(projectIDs) == 0 {
		return []ProjectMonths{}, nil
	}
	ids := make([]string, len(projectIDs))
	for i, id := range projectIDs {
		ids[i] = id.String()
	}
	rows, err := s.orm.QueryContext(ctx, projectHoursMonthlySQL, tenantID, ids, lo, last.AddDate(0, 1, 0))
	if err != nil {
		return nil, fmt.Errorf("attendance: monthly project hours: %w", err)
	}
	defer rows.Close()
	type key struct {
		project uuid.UUID
		month   string
	}
	found := map[key]MonthHours{}
	for rows.Next() {
		var (
			pid                          uuid.UUID
			m                            MonthHours
			approved, billable, unbilled string
		)
		if err := rows.Scan(&pid, &m.Month, &approved, &billable, &unbilled); err != nil {
			return nil, fmt.Errorf("attendance: scan monthly project hours: %w", err)
		}
		for dst, v := range map[*decimal.Decimal]string{&m.ApprovedHours: approved, &m.BillableHours: billable, &m.UnbilledBillableHours: unbilled} {
			if *dst, err = decimal.NewFromString(v); err != nil {
				return nil, fmt.Errorf("attendance: monthly project hours value: %w", err)
			}
		}
		found[key{pid, m.Month}] = m
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("attendance: monthly project hours: %w", err)
	}
	out := make([]ProjectMonths, 0, len(projectIDs))
	for _, id := range projectIDs {
		pm := ProjectMonths{ProjectID: id, Months: make([]MonthHours, 0, len(months))}
		for _, month := range months {
			m, ok := found[key{id, month}]
			if !ok {
				m = MonthHours{Month: month, ApprovedHours: decimal.Zero, BillableHours: decimal.Zero, UnbilledBillableHours: decimal.Zero}
			}
			pm.Months = append(pm.Months, m)
		}
		out = append(out, pm)
	}
	return out, nil
}
