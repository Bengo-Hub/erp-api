package attendance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Bengo-Hub/httpware/settings"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent/appsetting"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// SettingsKey is the AppSetting key holding a tenant's attendance settings.
const SettingsKey = "hrm.attendance_settings"

// Geo modes for self clock-in outside every work site.
const (
	GeoModeOff   = "off"   // no fence check
	GeoModeFlag  = "flag"  // accept and flag the punch for HR review
	GeoModeBlock = "block" // refuse the punch
)

// Settings is the tenant's attendance policy. Every threshold the attendance code uses comes
// from here (or from a more specific attendance rule), never from a constant in code.
type Settings struct {
	GeoMode                string          `json:"geo_mode"`
	GeoToleranceM          float64         `json:"geo_tolerance_m"`
	RequirePhoto           bool            `json:"require_photo"`
	DeviceOnlineMinutes    int             `json:"device_online_minutes"`
	AutoAbsentEnabled      bool            `json:"auto_absent_enabled"`
	AutoAbsentTime         string          `json:"auto_absent_time"`
	OTThresholdHours       decimal.Decimal `json:"ot_threshold_hours"`
	OTMaxHours             decimal.Decimal `json:"ot_max_hours"`
	MinWorkHours           decimal.Decimal `json:"min_work_hours"`
	OTMultiplier           decimal.Decimal `json:"ot_multiplier"`
	HolidayMultiplier      decimal.Decimal `json:"holiday_multiplier"`
	EarlyLeaveGraceMinutes int             `json:"early_leave_grace_minutes"`
	PunchPairWindowMinutes int             `json:"punch_pair_window_minutes"`
	// OvernightCutoffHours is how long after a night shift's end a punch still belongs to the
	// shift's start day.
	OvernightCutoffHours int `json:"overnight_cutoff_hours"`
	// DefaultWorkingDays applies to a shift that has no per-day schedule.
	DefaultWorkingDays []string `json:"default_working_days"`
	// PayrollOvertimeEnabled pays overtime and holiday work as earnings in the payroll run.
	PayrollOvertimeEnabled bool `json:"payroll_overtime_enabled"`
	// OvertimeRequiresApproval pays at most the approved overtime request hours for a day. Without it
	// clocking out late is enough to be paid more, so it is on unless a company turns it off.
	OvertimeRequiresApproval bool `json:"overtime_requires_approval"`
	// StandardMonthlyHours turns a monthly salary into an hourly rate when the employee's
	// shift does not give weekly hours.
	StandardMonthlyHours decimal.Decimal `json:"standard_monthly_hours"`
	// StationPIN asks staff for their own PIN on a clock-in station.
	StationPIN bool `json:"station_pin"`
	// StationPhoto takes a picture with every clock-in and clock-out on a station. Off unless a
	// company asks for it. One without a picture (no camera, camera refused) still counts and is
	// flagged for HR.
	StationPhoto bool `json:"station_photo"`
	// TillClock lets a shift started or ended on the till (POS) clock the person in or out.
	TillClock bool `json:"till_clock"`
	// MatchShift fills in the shift from the time somebody comes in, when nothing was planned for them
	// or they came for another shift.
	MatchShift bool `json:"match_shift"`
}

// DefaultSettings is what a tenant gets until HR saves its own.
func DefaultSettings() Settings {
	return Settings{
		GeoMode:                  GeoModeFlag,
		GeoToleranceM:            50,
		DeviceOnlineMinutes:      3,
		AutoAbsentTime:           "23:00",
		OTThresholdHours:         decimal.NewFromInt(8),
		OTMaxHours:               decimal.NewFromInt(4),
		MinWorkHours:             decimal.NewFromInt(6),
		OTMultiplier:             decimal.NewFromFloat(1.5),
		HolidayMultiplier:        decimal.NewFromInt(2),
		EarlyLeaveGraceMinutes:   10,
		PunchPairWindowMinutes:   2,
		OvernightCutoffHours:     4,
		DefaultWorkingDays:       []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday"},
		StandardMonthlyHours:     decimal.NewFromInt(195), // 45 hours a week, 52 weeks over 12 months
		StationPIN:               true,
		TillClock:                true,
		OvertimeRequiresApproval: true,
		MatchShift:               true,
	}
}

// Validate checks settings before they are saved.
func (st Settings) Validate() error {
	switch st.GeoMode {
	case GeoModeOff, GeoModeFlag, GeoModeBlock:
	default:
		return errors.New("geo_mode must be off, flag or block")
	}
	if st.GeoToleranceM < 0 || st.DeviceOnlineMinutes < 1 {
		return errors.New("geo_tolerance_m cannot be negative and device_online_minutes must be at least 1")
	}
	if _, err := time.Parse("15:04", st.AutoAbsentTime); err != nil {
		return errors.New("auto_absent_time must be HH:MM")
	}
	if !st.StandardMonthlyHours.IsPositive() {
		return errors.New("standard_monthly_hours must be above 0")
	}
	for _, d := range []decimal.Decimal{st.OTThresholdHours, st.OTMaxHours, st.MinWorkHours, st.OTMultiplier, st.HolidayMultiplier} {
		if d.IsNegative() {
			return errors.New("hours and multipliers cannot be negative")
		}
	}
	if st.EarlyLeaveGraceMinutes < 0 || st.PunchPairWindowMinutes < 0 || st.OvernightCutoffHours < 0 || st.OvernightCutoffHours > 12 {
		return errors.New("grace and window minutes cannot be negative; overnight_cutoff_hours is 0 to 12")
	}
	valid := map[string]bool{}
	for _, d := range weekdayToScheduleDay {
		valid[d] = true
	}
	for _, d := range st.DefaultWorkingDays {
		if !valid[d] {
			return fmt.Errorf("default_working_days: %q is not a weekday name", d)
		}
	}
	return nil
}

// settingsSpec layers the attendance settings: the default above, then what the platform set, then
// what the company changed. A company keeps following the platform for the rest.
var settingsSpec = inherited.Spec[Settings]{Key: SettingsKey, Default: DefaultSettings, Validate: Settings.Validate}

// SystemTenant is the platform's own tenant, whose rows every company inherits.
func (s *Service) SystemTenant() uuid.UUID { return s.systemTenant }

// GetSettings returns the attendance settings that apply to the tenant.
func (s *Service) GetSettings(ctx context.Context, tenantID uuid.UUID) (Settings, error) {
	rec, err := s.LayeredSettings(ctx, tenantID)
	if err != nil {
		return DefaultSettings(), err
	}
	return rec.Value, nil
}

// LayeredSettings is GetSettings with the source of every field.
func (s *Service) LayeredSettings(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Settings], error) {
	rec, err := settingsSpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
	if err != nil {
		return rec, fmt.Errorf("attendance: load settings: %w", err)
	}
	return rec, nil
}

// SaveSettings applies a partial JSON patch and stores only what differs from the inherited values.
func (s *Service) SaveSettings(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[Settings], error) {
	return settingsSpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
}

// ResetSettings goes back to the inherited values.
func (s *Service) ResetSettings(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Settings], error) {
	return settingsSpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
}

// autoAbsentTenants lists the companies with current staff that mark absences on their own, each
// with its settings, read in two queries however many companies there are.
func (s *Service) autoAbsentTenants(ctx context.Context) (map[uuid.UUID]Settings, error) {
	rows, err := s.orm.AppSetting.Query().
		Where(appsetting.AppKey(SettingsKey), appsetting.TenantIDNotNil()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: list settings: %w", err)
	}
	stored := make(map[uuid.UUID]settings.Fields, len(rows))
	for _, r := range rows {
		var f settings.Fields
		if r.Value != "" && json.Unmarshal([]byte(r.Value), &f) == nil {
			stored[*r.TenantID] = f
		}
	}
	var staffed []struct {
		TenantID uuid.UUID `json:"tenant_id"`
	}
	if err := s.orm.Employee.Query().Where(employee.Deleted(false), employee.Terminated(false)).
		GroupBy(employee.FieldTenantID).Scan(ctx, &staffed); err != nil {
		return nil, fmt.Errorf("attendance: list companies: %w", err)
	}
	out := map[uuid.UUID]Settings{}
	for _, t := range staffed {
		rec, err := settings.Overlay(DefaultSettings(), stored[s.systemTenant], stored[t.TenantID])
		if err != nil {
			s.log.Warn("attendance settings not readable", zap.String("tenant", t.TenantID.String()), zap.Error(err))
			continue
		}
		if rec.Value.AutoAbsentEnabled {
			out[t.TenantID] = rec.Value
		}
	}
	return out, nil
}
