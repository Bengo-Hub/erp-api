package attendance

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Bengo-Hub/httpware/geo"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
)

// Self clock-in errors, mapped to HTTP statuses by the handler.
var (
	ErrOutsideFence  = errors.New("attendance: you are outside every work site")
	ErrNoWorkSite    = errors.New("no work site is drawn yet, so a clock-in from a phone or browser cannot be checked. Use the clock-in station, or ask HR to draw the work site")
	ErrPhotoRequired = errors.New("attendance: a photo is required to clock in or out")
	ErrNotClockedIn  = errors.New("attendance: no clock-in found for today")
	ErrBadLocation   = errors.New("attendance: a valid location is required")
	ErrClockedIn     = errors.New("attendance: already clocked in today")
)

// How a person's attendance is kept (employee metadata attendance_mode). Anyone else clocks in at
// the work site.
const (
	AttendanceModeField = "field" // may clock in anywhere, every punch geo-tagged
	AttendanceModeNone  = "none"  // hours are not followed: not on stations, never marked absent
)

// SelfClockInput is an ESS clock-in or clock-out from a phone or browser.
type SelfClockInput struct {
	Lat, Lng  float64
	AccuracyM float64
	PhotoURL  string
	Note      string
	Source    string // mobile | web
}

// FenceResult is the geo-fence outcome returned to the caller and kept on the punch.
type FenceResult struct {
	Checked   bool       `json:"checked"`
	Inside    bool       `json:"inside"`
	DistanceM float64    `json:"distance_m"`
	SiteID    *uuid.UUID `json:"site_id,omitempty"`
	SiteName  string     `json:"site_name,omitempty"`
}

// SelfClockResult is the response of a self clock-in or clock-out.
type SelfClockResult struct {
	Record  *ent.AttendanceRecord `json:"record"`
	Fence   FenceResult           `json:"fence"`
	Flagged bool                  `json:"flagged"`
}

// geoDecision is what a fence check means for a punch under the tenant's geo mode. Pure. A place that
// could not be checked, because no work site is drawn, is treated like one outside: nobody knows that
// the person is at work.
func geoDecision(mode string, field bool, f FenceResult) (flagged, blocked bool) {
	if field || mode == GeoModeOff || f.Inside {
		return false, false
	}
	if mode == GeoModeBlock {
		return false, true
	}
	return true, false
}

// toleranceFor is the fence tolerance for a fix: the reported accuracy capped by the tenant
// tolerance (a poor fix earns no more slack than HR allows).
func toleranceFor(accuracyM, maxM float64) float64 {
	if accuracyM <= 0 || math.IsNaN(accuracyM) {
		return 0
	}
	return math.Min(accuracyM, maxM)
}

// checkFence tests a point against the sites with httpware/geo.
func checkFence(p geo.Point, sites []*ent.WorkSite, toleranceM float64) FenceResult {
	if len(sites) == 0 {
		return FenceResult{}
	}
	fences := make([]geo.Fence, len(sites))
	for i, w := range sites {
		fences[i] = fenceOf(w)
	}
	idx, c, ok := geo.Nearest(p, fences, toleranceM)
	if !ok {
		return FenceResult{}
	}
	id := sites[idx].ID
	return FenceResult{Checked: true, Inside: c.Inside, DistanceM: math.Round(c.DistanceM*10) / 10,
		SiteID: &id, SiteName: sites[idx].Name}
}

// geoTag is what a punch keeps of where it was made.
func geoTag(p geo.Point, accuracyM float64, f FenceResult, field bool) map[string]any {
	tag := map[string]any{"lat": p.Lat, "lng": p.Lng, "accuracy_m": accuracyM,
		"checked": f.Checked, "inside": f.Inside, "distance_m": f.DistanceM, "field": field}
	if f.SiteID != nil {
		tag["site_id"] = f.SiteID.String()
		tag["site_name"] = f.SiteName
	}
	return tag
}

func attendanceMode(emp *ent.Employee) string {
	if v, ok := emp.Metadata["attendance_mode"].(string); ok {
		return v
	}
	return "site"
}

// SelfClock clocks the caller's own employee in (out=false) or out. Outside every site, or without
// any site to check against, the tenant geo mode decides: off ignores it, flag accepts and flags the
// punch and record for HR review (AnswerFlag), block refuses. Field staff are never flagged or
// blocked; their punches are tagged.
func (s *Service) SelfClock(ctx context.Context, tenantID, empID uuid.UUID, out bool, in SelfClockInput) (*SelfClockResult, error) {
	p := geo.Point{Lat: in.Lat, Lng: in.Lng}
	if !geo.Valid(p) || (p.Lat == 0 && p.Lng == 0) {
		return nil, ErrBadLocation
	}
	st, err := s.GetSettings(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if st.RequirePhoto && in.PhotoURL == "" {
		return nil, ErrPhotoRequired
	}
	emp, err := s.loadEmployee(ctx, tenantID, empID)
	if err != nil {
		return nil, err
	}
	field := attendanceMode(emp) == AttendanceModeField
	var fence FenceResult
	if st.GeoMode != GeoModeOff || field {
		sites, err := s.sitesFor(ctx, tenantID, emp.OutletID)
		if err != nil {
			return nil, fmt.Errorf("attendance: work sites: %w", err)
		}
		fence = checkFence(p, sites, toleranceFor(in.AccuracyM, st.GeoToleranceM))
	}
	flagged, blocked := geoDecision(st.GeoMode, field, fence)
	if blocked {
		if !fence.Checked {
			return &SelfClockResult{Fence: fence}, ErrNoWorkSite
		}
		return &SelfClockResult{Fence: fence}, ErrOutsideFence
	}
	geoMeta := geoTag(p, in.AccuracyM, fence, field)
	punchMeta := map[string]any{"geo": geoMeta}
	if in.PhotoURL != "" {
		punchMeta["photo_url"] = in.PhotoURL
	}
	if in.Note != "" {
		punchMeta["note"] = in.Note
	}
	source := attendancepunch.SourceMobile
	if in.Source == "web" {
		source = attendancepunch.SourceWeb
	}
	recMeta := map[string]any{"geo": geoMeta}
	if out {
		recMeta["geo_out"] = geoMeta
	} else {
		recMeta["geo_in"] = geoMeta
	}
	if in.PhotoURL != "" {
		if out {
			recMeta["photo_out_url"] = in.PhotoURL
		} else {
			recMeta["photo_in_url"] = in.PhotoURL
		}
	}
	if flagged {
		recMeta[metaFlagged] = true
	}
	if field {
		recMeta["attendance_mode"] = AttendanceModeField
	}

	rec, err := s.clock(ctx, tenantID, emp, clockEvent{Out: out, At: time.Now().UTC(), Source: source, Flagged: flagged,
		Lat: fmt.Sprintf("%.6f", in.Lat), Lng: fmt.Sprintf("%.6f", in.Lng), Record: recMeta, Punch: punchMeta})
	if errors.Is(err, ErrClockedIn) {
		return &SelfClockResult{Record: rec, Fence: fence}, err
	}
	if err != nil {
		return nil, err
	}
	return &SelfClockResult{Record: rec, Fence: fence, Flagged: flagged}, nil
}

// SelfToday is the ESS view of today: the record, the planned shift, the sites and the policy.
type SelfToday struct {
	Record *ent.AttendanceRecord `json:"record"`
	Shift  DayShift              `json:"shift"`
	Sites  []WorkSiteView        `json:"sites"`
	Policy map[string]any        `json:"policy"`
}

// Today returns the caller's attendance state for the current work day.
func (s *Service) Today(ctx context.Context, tenantID, empID uuid.UUID) (*SelfToday, error) {
	emp, err := s.loadEmployee(ctx, tenantID, empID)
	if err != nil {
		return nil, err
	}
	dc, err := s.resolveDay(ctx, tenantID, emp, nil, time.Time{}, time.Now(), nil, false)
	if err != nil {
		return nil, err
	}
	rec, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID),
		attendancerecord.EmployeeID(empID), attendancerecord.Date(dc.WorkDate)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("attendance: today record: %w", err)
	}
	sites, err := s.sitesFor(ctx, tenantID, emp.OutletID)
	if err != nil {
		return nil, fmt.Errorf("attendance: work sites: %w", err)
	}
	shift := dc.Shift
	if rec != nil {
		shift = workedShift(dc.input(rec.CheckIn, rec.CheckOut))
	}
	return &SelfToday{Record: rec, Shift: shift, Sites: WorkSiteViews(sites), Policy: map[string]any{
		"geo_mode": dc.Settings.GeoMode, "geo_tolerance_m": dc.Settings.GeoToleranceM,
		"require_photo": dc.Settings.RequirePhoto, "attendance_mode": attendanceMode(emp),
		"work_date": dc.WorkDate.Format("2006-01-02"),
	}}, nil
}
