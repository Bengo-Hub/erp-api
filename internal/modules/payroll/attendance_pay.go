package payroll

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/leave"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

// Pay by attendance. The monthly pay follows the month sheet unless the company chose a fixed pay
// (payrollsettings.AttendancePay): days marked absent, approved unpaid leave and half days come off the
// basic pay by themselves. Allowances stay whole, and consultants are paid their fee.

// attendancePay is a company's rule with what the month says about each person.
type attendancePay struct {
	rule      payrollsettings.AttendancePay
	days      map[uuid.UUID]attendance.PayDays
	monthDays int
}

// follows reports whether attendance changes the pay by itself.
func (a attendancePay) follows() bool { return a.rule.Basis == payrollsettings.PayByAttendance }

// loadAttendancePay reads the rule and the month of the given people.
func (s *Service) loadAttendancePay(ctx context.Context, tenantID uuid.UUID, period time.Time, people map[uuid.UUID]attendance.DayRange) (attendancePay, error) {
	settings := s.paySettings()
	rec, err := settings.AttendancePay(ctx, tenantID)
	if err != nil {
		return attendancePay{}, fmt.Errorf("payroll: pay by attendance: %w", err)
	}
	out := attendancePay{rule: rec.Value, monthDays: employees.MonthEnd(period).Day()}
	unpaid, err := leave.NewService(s.orm, nil).WithSystemTenant(settings.SystemTenant()).UnpaidTypes(ctx, tenantID)
	if err != nil {
		return out, fmt.Errorf("payroll: unpaid leave: %w", err)
	}
	out.days, err = attendance.NewService(s.orm).WithSystemTenant(settings.SystemTenant()).MonthPayDays(ctx, tenantID, period, people, unpaid)
	if err != nil {
		return out, fmt.Errorf("payroll: attendance of the month: %w", err)
	}
	return out, nil
}

// attendanceOfRun is loadAttendancePay for the people on a run, each for the days employed.
func (s *Service) attendanceOfRun(ctx context.Context, p RunParams, emps []*ent.Employee, jobs map[uuid.UUID]employment) (attendancePay, error) {
	people := make(map[uuid.UUID]attendance.DayRange, len(emps))
	for _, e := range emps {
		if job := jobs[e.ID]; !job.notEmployed() && payTypeOf(job.kind) != PayTypeConsultant {
			people[e.ID] = attendance.DayRange{From: job.first, To: job.last}
		}
	}
	return s.loadAttendancePay(ctx, p.TenantID, p.Period, people)
}

// divisor is how many days a monthly pay is spread over.
func (a attendancePay) divisor(emp uuid.UUID) decimal.Decimal {
	n := a.monthDays
	switch planned := a.days[emp].Planned; {
	case a.rule.DayRate == payrollsettings.DayRateFixed:
		n = a.rule.DaysPerMonth
	case a.rule.DayRate == payrollsettings.DayRateWorking && planned > 0:
		n = planned
	}
	return decimal.NewFromInt(int64(n))
}

// dayRate is what one day of a monthly pay is worth.
func (a attendancePay) dayRate(emp uuid.UUID, monthly decimal.Decimal) decimal.Decimal {
	if !monthly.IsPositive() || a.monthDays == 0 {
		return decimal.Zero
	}
	return monthly.Div(a.divisor(emp))
}

// unpaidTime lists what the month takes off a person's basic pay. The amounts add up to the pay of the
// days employed less the unpaid days, rounded once, so they agree with a sheet that multiplies the
// monthly pay by the paid days.
func (a attendancePay) unpaidTime(emp uuid.UUID, job employment, monthly decimal.Decimal) []LabeledAmount {
	d, basic := a.days[emp], job.share(monthly)
	if !a.follows() || !basic.IsPositive() {
		return nil
	}
	type part struct {
		what string
		days decimal.Decimal
	}
	parts := []part{{"Absent", decimal.NewFromInt(int64(len(d.Absent)))}, {what: "Unpaid leave"}, {what: "Half days"}, {what: "Days not filled in"}}
	for _, l := range d.UnpaidLeave {
		// A leave of two weeks takes two weeks of calendar days, but only the working days among them
		// when a day is priced by working days.
		if l.Planned || a.rule.DayRate == payrollsettings.DayRateCalendar {
			parts[1].days = parts[1].days.Add(l.Share)
		}
	}
	halfUnpaid := decimal.NewFromInt(int64(100 - a.rule.HalfDayPercent)).Div(decimal.NewFromInt(100))
	parts[2].days = halfUnpaid.Mul(decimal.NewFromInt(int64(len(d.HalfDays))))
	emptyPaid := a.rule.EmptyDays != payrollsettings.EmptyDaysUnpaid
	if !emptyPaid {
		parts[3].days = decimal.NewFromInt(int64(len(d.Empty)))
	}
	missed := decimal.Zero
	for _, p := range parts {
		missed = missed.Add(p.days)
	}
	if !missed.IsPositive() {
		return nil
	}
	// Somebody who did not work at all is not paid for the days off in between either.
	if d.Idle && (len(d.Empty) == 0 || !emptyPaid) {
		return []LabeledAmount{{Label: "No day worked this month", Amount: basic}}
	}
	due, gone, taken := job.unrounded(monthly), decimal.Zero, decimal.Zero
	var out []LabeledAmount
	for _, p := range parts {
		if !p.days.IsPositive() {
			continue
		}
		gone = gone.Add(p.days)
		left := decimal.Max(decimal.Zero, due.Sub(monthly.Mul(gone).Div(a.divisor(emp)))).Round(2)
		amount := basic.Sub(left).Sub(taken)
		taken = taken.Add(amount)
		if amount.IsPositive() {
			unit := "days"
			if p.days.Equal(decimal.NewFromInt(1)) {
				unit = "day"
			}
			out = append(out, LabeledAmount{Label: fmt.Sprintf("%s (%s %s)", p.what, p.days, unit), Amount: amount})
		}
	}
	return out
}

// blocked reports a person who gets no payslip before the empty days are filled in.
func (a attendancePay) blocked(emp uuid.UUID) bool {
	return a.follows() && a.rule.EmptyDays == payrollsettings.EmptyDaysBlock && len(a.days[emp].Empty) > 0
}

// emptyMessage names the days nobody clocked in or filled in and says what they pay; "" when there
// are none.
func (a attendancePay) emptyMessage(emp uuid.UUID) string {
	empty := a.days[emp].Empty
	if !a.follows() || len(empty) == 0 {
		return ""
	}
	what := "The month sheet is empty for " + dayList(empty) + ". "
	switch a.rule.EmptyDays {
	case payrollsettings.EmptyDaysBlock:
		return what + "Fill it in and run the payroll again to pay this person."
	case payrollsettings.EmptyDaysUnpaid:
		return what + "These days are not paid. Fill them in if the person worked or had a day off."
	}
	return what + "These days are paid. Fill them in before you send the payroll for approval."
}

// reviewMessage names the days that are paid although something about them is open; "" when there are
// none or attendance does not change the pay.
func (a attendancePay) reviewMessage(emp uuid.UUID) string {
	days := a.days[emp].Review
	if !a.follows() || len(days) == 0 {
		return ""
	}
	var parts []string
	if d := days[attendance.ReviewFlagged]; len(d) > 0 {
		parts = append(parts, "Flagged clock-ins nobody has answered: "+dayList(d)+".")
	}
	if d := days[attendance.ReviewNoClockOut]; len(d) > 0 {
		parts = append(parts, "No clock-out: "+dayList(d)+".")
	}
	return strings.Join(parts, " ") + " These days are paid in full. Check them under Attendance Records before you send the payroll for approval."
}

// dayList names days of one month: "27, 28 and 29 December".
func dayList(days []time.Time) string {
	const most = 8
	if len(days) > most {
		return fmt.Sprintf("%d days from %s to %s", len(days), days[0].Format("2 January"), days[len(days)-1].Format("2 January"))
	}
	names := make([]string, len(days))
	for i, d := range days {
		names[i] = fmt.Sprint(d.Day())
	}
	month := days[0].Format(" January")
	if len(names) == 1 {
		return names[0] + month
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + month
}
