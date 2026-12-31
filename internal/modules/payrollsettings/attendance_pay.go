package payrollsettings

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeyAttendancePay is the app setting that says how attendance changes the monthly pay. The platform's
// row is the default for every company.
const KeyAttendancePay = "payroll.attendance_pay"

// What the monthly pay follows.
const (
	PayByAttendance = "attendance" // days marked absent and unpaid leave come off by themselves
	PayFixed        = "fixed"      // the full month; absence comes off only when HR approves a deduction
)

// What one day of a monthly salary is worth: the salary divided by these days.
const (
	DayRateCalendar = "calendar_days" // the days of the month
	DayRateWorking  = "working_days"  // the days the person is planned to work that month, public holidays included
	DayRateFixed    = "fixed_days"    // the same number every month (days_per_month)
)

// What a planned day pays when nobody clocked in or filled in the month sheet.
const (
	EmptyDaysPaid   = "paid"
	EmptyDaysUnpaid = "unpaid"
	EmptyDaysBlock  = "block" // the person is left out of the run until the days are filled in
)

// AttendancePay is how a company turns attendance into pay.
type AttendancePay struct {
	Basis          string `json:"basis"`
	DayRate        string `json:"day_rate"`
	DaysPerMonth   int    `json:"days_per_month"`
	EmptyDays      string `json:"empty_days"`
	HalfDayPercent int    `json:"half_day_percent"` // what a day cut short still pays
}

// DefaultAttendancePay follows attendance at the salary divided by the days of the month, as the part
// of a month somebody joins or leaves in is paid. Kenyan law names no divisor, only that a day of
// absence costs at most a day's wages (Employment Act 2007, section 19(1)(c)).
func DefaultAttendancePay() AttendancePay {
	return AttendancePay{Basis: PayByAttendance, DayRate: DayRateCalendar, DaysPerMonth: 26, EmptyDays: EmptyDaysPaid, HalfDayPercent: 50}
}

// Validate refuses values that cannot be meant.
func (a AttendancePay) Validate() error {
	switch {
	case a.Basis != PayByAttendance && a.Basis != PayFixed:
		return errors.New("choose whether the pay follows attendance or is the same every month")
	case a.DayRate != DayRateCalendar && a.DayRate != DayRateWorking && a.DayRate != DayRateFixed:
		return errors.New("choose how the pay of one day is worked out")
	case a.DaysPerMonth < 20 || a.DaysPerMonth > 31:
		return errors.New("days per month must be between 20 and 31")
	case a.EmptyDays != EmptyDaysPaid && a.EmptyDays != EmptyDaysUnpaid && a.EmptyDays != EmptyDaysBlock:
		return errors.New("choose what happens to days that are not filled in")
	case a.HalfDayPercent < 0 || a.HalfDayPercent > 100:
		return errors.New("the pay of a half day must be between 0 and 100 percent")
	}
	return nil
}

var attendancePaySpec = inherited.Spec[AttendancePay]{
	Key: KeyAttendancePay, Default: DefaultAttendancePay,
	Validate: func(v AttendancePay) error { return v.Validate() },
}

// AttendancePay is the company's effective rule with the source of each field.
func (s *Service) AttendancePay(ctx context.Context, tenantID uuid.UUID) (inherited.Record[AttendancePay], error) {
	return attendancePaySpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
}

// SaveAttendancePay stores a company's (or, for the platform tenant, the platform's) changes.
func (s *Service) SaveAttendancePay(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[AttendancePay], error) {
	return attendancePaySpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
}

// ResetAttendancePay drops the company's own rule, so it inherits the platform's again.
func (s *Service) ResetAttendancePay(ctx context.Context, tenantID uuid.UUID) (inherited.Record[AttendancePay], error) {
	return attendancePaySpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
}
