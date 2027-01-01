package attendance

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
)

// DayRange is the part of a month a person was employed, both days included.
type DayRange struct{ From, To time.Time }

// PayDays is what a month of attendance and leave says about one person's pay. Only days the person
// was employed are listed, each in one list at most.
type PayDays struct {
	// Planned counts the days of the whole month the person was meant to work: public holidays on
	// such days are in it, days off are not.
	Planned     int
	Absent      []time.Time // marked absent, without approved leave
	UnpaidLeave []UnpaidLeaveDay
	HalfDays    []time.Time // cut short, although a full day was planned
	Empty       []time.Time // planned and over, but nobody clocked in or filled in the month sheet
	// Idle is true when the month shows no work, no paid leave and no day that may still be worked.
	// The empty days say how much of that is only not known.
	Idle bool
	// Review lists the days that are paid but worth a look first, by reason (review.go).
	Review map[string][]time.Time
}

// UnpaidLeaveDay is one day of approved unpaid leave, or half of one.
type UnpaidLeaveDay struct {
	Date    time.Time
	Share   decimal.Decimal
	Planned bool // the person would have worked that day
}

// leaveDay is how much of one day a person's approved leave takes.
type leaveDay struct{ paid, unpaid decimal.Decimal }

// MonthPayDays reads what payroll needs to know about a month for the people on it. unpaid are the
// leave types whose days are not paid. Attendance counts for the people whose hours are kept, once the
// company has recorded any in that month; for everybody else only leave does.
func (s *Service) MonthPayDays(ctx context.Context, tenantID uuid.UUID, month time.Time, people map[uuid.UUID]DayRange, unpaid map[uuid.UUID]bool) (map[uuid.UUID]PayDays, error) {
	out := make(map[uuid.UUID]PayDays, len(people))
	if len(people) == 0 {
		return out, nil
	}
	from := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	ids := make([]uuid.UUID, 0, len(people))
	for id := range people {
		ids = append(ids, id)
	}
	plans, err := s.plannedDays(ctx, tenantID, ids, from, to.AddDate(0, 0, -1))
	if err != nil {
		return nil, err
	}
	facts, err := s.readMonth(ctx, tenantID, ids, from, to)
	if err != nil {
		return nil, err
	}
	inUse := len(facts.records) > 0
	if !inUse {
		if inUse, err = s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID),
			attendancerecord.DateGTE(from), attendancerecord.DateLT(to)).Exist(ctx); err != nil {
			return nil, fmt.Errorf("attendance: records: %w", err)
		}
	}
	tracked := map[uuid.UUID]bool{}
	if inUse {
		kept, err := s.hoursKept(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		keptIDs, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(ids...), kept).IDs(ctx)
		if err != nil {
			return nil, fmt.Errorf("attendance: whose hours are kept: %w", err)
		}
		for _, id := range keptIDs {
			tracked[id] = true
		}
	}
	zones, err := s.loadZones(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("attendance: zones: %w", err)
	}
	today := localDate(time.Now(), zones.For())

	off := map[empDay]bool{}
	for _, o := range facts.off {
		off[empDay{o.EmployeeID, dateOnly(o.Date)}] = true
	}
	onLeave := map[empDay]leaveDay{}
	for _, l := range facts.leave {
		start, end := dateOnly(l.StartDate), dateOnly(l.EndDate)
		for d := maxTime(start, from); d.Before(to) && !d.After(end); d = d.AddDate(0, 0, 1) {
			share := decimal.NewFromInt(1)
			if (l.StartHalfDay && d.Equal(start)) || (l.EndHalfDay && d.Equal(end)) {
				share = decimal.NewFromFloat(0.5)
			}
			k := empDay{l.EmployeeID, d}
			day := onLeave[k]
			if unpaid[l.CategoryID] {
				day.unpaid = day.unpaid.Add(share)
			} else {
				day.paid = day.paid.Add(share)
			}
			onLeave[k] = day
		}
	}
	status := map[empDay]attendancerecord.Status{}
	for _, r := range facts.records {
		if tracked[r.EmployeeID] {
			status[empDay{r.EmployeeID, dateOnly(r.Date)}] = r.Status
		}
	}
	for _, id := range ids {
		out[id] = payDays(id, plans[id], people[id], off, onLeave, status, tracked[id], today)
	}
	sort.Slice(facts.records, func(i, j int) bool { return facts.records[i].Date.Before(facts.records[j].Date) })
	now := time.Now()
	for _, r := range facts.records {
		d, mine := dateOnly(r.Date), people[r.EmployeeID]
		if !tracked[r.EmployeeID] || d.Before(dateOnly(mine.From)) || d.After(dateOnly(mine.To)) {
			continue
		}
		for _, why := range reviewsOf(r, now) {
			p := out[r.EmployeeID]
			if p.Review == nil {
				p.Review = map[string][]time.Time{}
			}
			p.Review[why] = append(p.Review[why], d)
			out[r.EmployeeID] = p
		}
	}
	return out, nil
}

// payDays sorts the days of one person's month. Work done on a day of leave wins over the leave, and
// approved leave wins over an absent mark. Days from today on count as worked until they are over.
func payDays(id uuid.UUID, plan []PlannedDay, employed DayRange, off map[empDay]bool, onLeave map[empDay]leaveDay,
	status map[empDay]attendancerecord.Status, tracked bool, today time.Time) PayDays {
	one := decimal.NewFromInt(1)
	out := PayDays{Idle: true}
	from, to := dateOnly(employed.From), dateOnly(employed.To)
	for _, d := range plan {
		k := empDay{id, dateOnly(d.Date)}
		planned := !d.Rest && !off[k]
		if planned {
			out.Planned++
		}
		if k.Day.Before(from) || k.Day.After(to) {
			continue
		}
		st, recorded := status[k]
		worked := recorded && st != attendancerecord.StatusAbsent
		leave, away := onLeave[k]
		switch {
		case away && leave.unpaid.IsPositive() && !(worked && leave.unpaid.Equal(one)):
			out.UnpaidLeave = append(out.UnpaidLeave, UnpaidLeaveDay{Date: k.Day, Share: leave.unpaid, Planned: planned})
			if leave.unpaid.LessThan(one) {
				out.Idle = false
			}
		case away || worked:
			out.Idle = false
			if !away && st == attendancerecord.StatusHalfDay && d.Reason != DayReasonHalf {
				out.HalfDays = append(out.HalfDays, k.Day)
			}
		case recorded && !off[k]:
			out.Absent = append(out.Absent, k.Day)
		case planned && d.Share.IsPositive():
			if tracked && k.Day.Before(today) {
				out.Empty = append(out.Empty, k.Day)
			} else {
				out.Idle = false
			}
		}
	}
	return out
}
