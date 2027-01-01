package attendance

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancedevice"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/authoutlet"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/leaverequest"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// A clock-in station is one shared tablet, phone or computer at the workplace. HR registers it
// (an attendance device of mode kiosk) and opens its link on the device once. Staff tap their name,
// type their PIN and are clocked in or out; nobody signs in, and staff without a login can use it.

// metaStationKey holds the SHA-256 of the station's secret in the device metadata.
const metaStationKey = "station_key_hash"

// How often a wrong PIN may be typed before the person has to wait.
const (
	clockPINMaxTries = 5
	clockPINLock     = 5 * time.Minute
)

// Station errors, mapped to HTTP statuses by the handler.
var (
	ErrUnknownStation = errors.New("attendance: this station is not registered or was switched off")
	ErrPINNotSet      = errors.New("attendance: choose a PIN first")
	ErrPINWrong       = errors.New("attendance: wrong PIN")
	ErrPINLocked      = errors.New("attendance: too many wrong PINs")
)

// Station states of a person on the current work day.
const (
	StationOut  = "out"  // not clocked in yet
	StationIn   = "in"   // at work
	StationDone = "done" // clocked out
)

// StationPerson is one name on the station.
type StationPerson struct {
	ID     uuid.UUID  `json:"id"`
	Name   string     `json:"name"`
	State  string     `json:"state"`
	In     *time.Time `json:"in,omitempty"`
	Out    *time.Time `json:"out,omitempty"`
	HasPIN bool       `json:"has_pin"`
	// ShiftStart and ShiftEnd are the planned hours, HH:MM; empty when nothing is planned.
	ShiftStart string `json:"shift_start,omitempty"`
	ShiftEnd   string `json:"shift_end,omitempty"`
	// Away is "leave" or "day_off" for someone not expected today. They can still clock in.
	Away string `json:"away,omitempty"`
}

// StationView is everything the station shows.
type StationView struct {
	Name     string          `json:"name"`
	Outlet   string          `json:"outlet,omitempty"`
	Timezone string          `json:"timezone"`
	Now      time.Time       `json:"now"`
	AskPIN   bool            `json:"ask_pin"`
	Photo    bool            `json:"photo"`
	Staff    []StationPerson `json:"staff"`
}

// StationClockInput is one tap on the station.
type StationClockInput struct {
	EmployeeID uuid.UUID
	Out        bool
	PIN        string
	// NewPIN is the PIN someone without one chooses with their first clock-in.
	NewPIN string
}

// StationClockResult tells the person what was recorded.
type StationClockResult struct {
	Name        string    `json:"name"`
	Out         bool      `json:"out"`
	At          time.Time `json:"at"`
	LateMinutes int       `json:"late_minutes"`
	Seconds     int       `json:"seconds_worked"`
}

func hashStationSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// CreateStation registers a station and returns its token, which is shown once.
func (s *Service) CreateStation(ctx context.Context, tenantID uuid.UUID, name string, outletID *uuid.UUID) (*ent.AttendanceDevice, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", refuse.Because("Give the station a name")
	}
	if outletID != nil {
		ok, err := s.orm.AuthOutlet.Query().Where(authoutlet.TenantID(tenantID), authoutlet.ID(*outletID)).Exist(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("attendance: station outlet: %w", err)
		}
		if !ok {
			return nil, "", refuse.Because("That outlet is not one of yours")
		}
	}
	secret, err := newStationSecret()
	if err != nil {
		return nil, "", err
	}
	dev, err := s.orm.AttendanceDevice.Create().SetTenantID(tenantID).
		SetSerialNumber("STN-" + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:12])).
		SetName(name).SetMode(attendancedevice.ModeKiosk).SetNillableOutletID(outletID).
		SetMetadata(map[string]any{metaStationKey: hashStationSecret(secret)}).Save(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("attendance: create station: %w", err)
	}
	return dev, dev.SerialNumber + "." + secret, nil
}

// RelinkStation gives a station a new token. The device that used the old one stops working.
func (s *Service) RelinkStation(ctx context.Context, tenantID, id uuid.UUID) (*ent.AttendanceDevice, string, error) {
	dev, err := s.getDevice(ctx, tenantID, id)
	if err != nil {
		return nil, "", err
	}
	if dev.Mode != attendancedevice.ModeKiosk {
		return nil, "", ErrDeviceNotFound
	}
	secret, err := newStationSecret()
	if err != nil {
		return nil, "", err
	}
	meta := map[string]any{}
	for k, v := range dev.Metadata {
		meta[k] = v
	}
	meta[metaStationKey] = hashStationSecret(secret)
	if dev, err = dev.Update().SetMetadata(meta).Save(ctx); err != nil {
		return nil, "", fmt.Errorf("attendance: relink station: %w", err)
	}
	return dev, dev.SerialNumber + "." + secret, nil
}

func newStationSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("attendance: station secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// StationByToken finds the active station a token belongs to.
func (s *Service) StationByToken(ctx context.Context, token string) (*ent.AttendanceDevice, error) {
	serial, secret, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || serial == "" || secret == "" {
		return nil, ErrUnknownStation
	}
	dev, err := s.orm.AttendanceDevice.Query().Where(attendancedevice.SerialNumber(serial),
		attendancedevice.ModeEQ(attendancedevice.ModeKiosk), attendancedevice.Active(true)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrUnknownStation
	}
	if err != nil {
		return nil, fmt.Errorf("attendance: station lookup: %w", err)
	}
	want := metaString(dev.Metadata, metaStationKey)
	if want == "" || subtle.ConstantTimeCompare([]byte(want), []byte(hashStationSecret(secret))) != 1 {
		return nil, ErrUnknownStation
	}
	return dev, nil
}

// stationStaff is who clocks in on a station: current staff of its outlet and those without an
// outlet, or everyone when the station has none, whose hours are kept.
func (s *Service) stationStaff(ctx context.Context, dev *ent.AttendanceDevice) (*ent.EmployeeQuery, error) {
	kept, err := s.hoursKept(ctx, dev.TenantID)
	if err != nil {
		return nil, err
	}
	return currentStaff(s.orm.Employee.Query(), dev.TenantID, dev.OutletID).Where(kept), nil
}

func personName(e *ent.Employee) string {
	return strings.Join(strings.Fields(e.FirstName+" "+e.LastName), " ")
}

// Station returns what the station shows: its staff by name, each with today's state and hours.
func (s *Service) Station(ctx context.Context, dev *ent.AttendanceDevice) (*StationView, error) {
	st, err := s.GetSettings(ctx, dev.TenantID)
	if err != nil {
		return nil, err
	}
	zones, err := s.loadZones(ctx, dev.TenantID)
	if err != nil {
		return nil, fmt.Errorf("attendance: zones: %w", err)
	}
	loc := zones.Named(dev.Timezone, dev.OutletID)
	now := time.Now()
	view := &StationView{Name: dev.Name, Timezone: loc.String(), Now: now.UTC(), AskPIN: st.StationPIN, Photo: st.StationPhoto,
		Staff: []StationPerson{}}
	if dev.OutletID != nil {
		if o, err := s.orm.AuthOutlet.Query().Where(authoutlet.TenantID(dev.TenantID), authoutlet.ID(*dev.OutletID)).Only(ctx); err == nil {
			view.Outlet = o.Name
		}
	}
	staff, err := s.stationStaff(ctx, dev)
	if err != nil {
		return nil, err
	}
	rows, err := staff.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: station staff: %w", err)
	}
	emps := make([]*ent.Employee, 0, len(rows))
	for _, e := range rows {
		if personName(e) != "" {
			emps = append(emps, e)
		}
	}
	days, err := s.dayStates(ctx, dev.TenantID, emps, now, st, zones)
	if err != nil {
		return nil, err
	}
	for _, e := range emps {
		p := days[e.ID]
		p.ID, p.Name, p.HasPIN = e.ID, personName(e), e.ClockPinHash != nil
		view.Staff = append(view.Staff, p)
	}
	sort.Slice(view.Staff, func(i, j int) bool {
		return strings.ToLower(view.Staff[i].Name) < strings.ToLower(view.Staff[j].Name)
	})
	return view, nil
}

// dayStates answers for several people at once where they are in their current work day. A night
// shift that started yesterday still counts as the current one.
func (s *Service) dayStates(ctx context.Context, tenantID uuid.UUID, emps []*ent.Employee, now time.Time, st Settings, zones *tenantZones) (map[uuid.UUID]StationPerson, error) {
	out := make(map[uuid.UUID]StationPerson, len(emps))
	if len(emps) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(emps))
	keys := make([]empDay, 0, 2*len(emps))
	var lo, hi time.Time
	for i, e := range emps {
		ids[i] = e.ID
		d := localDate(now, zones.For(e.OutletID))
		prev := d.AddDate(0, 0, -1)
		keys = append(keys, empDay{e.ID, prev}, empDay{e.ID, d})
		if lo.IsZero() || prev.Before(lo) {
			lo = prev
		}
		if d.After(hi) {
			hi = d
		}
	}
	shifts, err := s.resolveShifts(ctx, tenantID, keys, st)
	if err != nil {
		return nil, err
	}
	recs, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID),
		attendancerecord.EmployeeIDIn(ids...), attendancerecord.CheckInNotNil(),
		attendancerecord.DateGTE(lo), attendancerecord.DateLT(hi.AddDate(0, 0, 1))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: station records: %w", err)
	}
	byDay := make(map[empDay]*ent.AttendanceRecord, len(recs))
	for _, r := range recs {
		byDay[empDay{r.EmployeeID, dateOnly(r.Date)}] = r
	}
	leaves, err := s.orm.LeaveRequest.Query().Where(leaverequest.TenantID(tenantID), leaverequest.EmployeeIDIn(ids...),
		leaverequest.StatusEQ(leaverequest.StatusApproved),
		leaverequest.StartDateLT(hi.AddDate(0, 0, 1)), leaverequest.EndDateGTE(lo)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: station leave: %w", err)
	}
	for i, e := range emps {
		yesterday, today := keys[2*i], keys[2*i+1]
		day := today
		day.Day = attributeWorkDate(now, today.Day, shifts[yesterday], st, zones.For(e.OutletID, shifts[yesterday].OutletID))
		ds := shifts[day]
		p := StationPerson{State: StationOut, ShiftStart: ds.Start, ShiftEnd: ds.End}
		if ds.Off {
			p.Away, p.ShiftStart, p.ShiftEnd = "day_off", "", ""
		}
		for _, l := range leaves {
			if l.EmployeeID == e.ID && !dateOnly(l.StartDate).After(day.Day) && !dateOnly(l.EndDate).Before(day.Day) {
				p.Away = "leave"
			}
		}
		if r := byDay[day]; r != nil {
			p.State, p.In = StationIn, r.CheckIn
			// Ending a shift on the till may only be a handover. Whoever stays at work clocks out
			// here later, which moves the end of the day.
			if r.CheckOut != nil && r.Metadata[metaOutSource] != string(attendancepunch.SourcePos) {
				p.State, p.Out = StationDone, r.CheckOut
			}
		}
		out[e.ID] = p
	}
	return out, nil
}

// StationClock clocks a person in or out on a station after checking their PIN. photo stores the
// picture and returns its key, or "" without one; it runs only once the PIN is right.
func (s *Service) StationClock(ctx context.Context, dev *ent.AttendanceDevice, in StationClockInput, photo func() string) (*StationClockResult, error) {
	st, err := s.GetSettings(ctx, dev.TenantID)
	if err != nil {
		return nil, err
	}
	emp, err := s.stationEmployee(ctx, dev, in.EmployeeID)
	if err != nil {
		return nil, err
	}
	if st.StationPIN {
		if err := s.checkClockPIN(ctx, emp, in.PIN, in.NewPIN); err != nil {
			return nil, err
		}
	}
	photoURL := ""
	if st.StationPhoto {
		photoURL = photo()
	}
	return s.clockAt(ctx, emp, clockAtInput{Source: attendancepunch.SourceKiosk, Device: dev, Out: in.Out, At: time.Now().UTC(),
		PhotoURL: photoURL, NoPhoto: st.StationPhoto && photoURL == "", Extra: map[string]any{"station": dev.Name}}, st)
}

// stationEmployee loads someone who may clock in on the station.
func (s *Service) stationEmployee(ctx context.Context, dev *ent.AttendanceDevice, id uuid.UUID) (*ent.Employee, error) {
	staff, err := s.stationStaff(ctx, dev)
	if err != nil {
		return nil, err
	}
	emp, err := staff.Where(employee.ID(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrEmployeeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("attendance: station employee: %w", err)
	}
	return emp, nil
}

// clockAtInput is a clock-in or clock-out made at the workplace: on a station or on the till.
type clockAtInput struct {
	Source   attendancepunch.Source
	Device   *ent.AttendanceDevice // the station; nil for the till
	Out      bool
	At       time.Time
	PhotoURL string
	NoPhoto  bool           // a photo was wanted and is missing
	Extra    map[string]any // kept on the punch
}

// clockAt records a clock-in or clock-out made at the workplace.
func (s *Service) clockAt(ctx context.Context, emp *ent.Employee, in clockAtInput, st Settings) (*StationClockResult, error) {
	record, punch := map[string]any{}, map[string]any{}
	for k, v := range in.Extra {
		punch[k] = v
	}
	if in.PhotoURL != "" {
		punch["photo_url"] = in.PhotoURL
		if in.Out {
			record["photo_out_url"] = in.PhotoURL
		} else {
			record["photo_in_url"] = in.PhotoURL
		}
	}
	if in.NoPhoto {
		punch["photo_missing"], record["photo_missing"], record[metaFlagged] = true, true, true
	}
	if in.Out {
		if err := s.refuseInstantOut(ctx, emp, in.At, st); err != nil {
			return nil, err
		}
	}
	rec, err := s.clock(ctx, emp.TenantID, emp, clockEvent{Out: in.Out, At: in.At, Source: in.Source, Device: in.Device,
		Flagged: in.NoPhoto, Record: record, Punch: punch})
	if err != nil {
		return nil, err
	}
	res := &StationClockResult{Name: personName(emp), Out: in.Out, At: in.At, Seconds: rec.TotalSecondsWorked}
	if !in.Out {
		res.LateMinutes = metaInt(rec.Metadata, "late_minutes")
	}
	return res, nil
}

// refuseInstantOut stops a double tap from clocking someone out right after they came in.
func (s *Service) refuseInstantOut(ctx context.Context, emp *ent.Employee, now time.Time, st Settings) error {
	window := time.Duration(st.PunchPairWindowMinutes) * time.Minute
	if window <= 0 {
		return nil
	}
	justIn, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(emp.TenantID), attendancerecord.EmployeeID(emp.ID),
		attendancerecord.CheckInGT(now.Add(-window)), attendancerecord.CheckOutIsNil()).Exist(ctx)
	if err != nil {
		return fmt.Errorf("attendance: last clock-in: %w", err)
	}
	if justIn {
		return refuse.Because("You clocked in a moment ago")
	}
	return nil
}

// checkClockPIN compares the PIN, or keeps the one the person chooses when they have none yet.
func (s *Service) checkClockPIN(ctx context.Context, emp *ent.Employee, pin, newPIN string) error {
	now := time.Now().UTC()
	if emp.ClockPinLockedUntil != nil && emp.ClockPinLockedUntil.After(now) {
		return ErrPINLocked
	}
	if emp.ClockPinHash == nil {
		if newPIN == "" {
			return ErrPINNotSet
		}
		if err := validClockPIN(newPIN); err != nil {
			return err
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(newPIN), bcrypt.DefaultCost)
		if err != nil {
			return fmt.Errorf("attendance: hash pin: %w", err)
		}
		// Only while there is still none: of two people choosing at once, the first one counts.
		n, err := s.orm.Employee.Update().Where(employee.ID(emp.ID), employee.TenantID(emp.TenantID), employee.ClockPinHashIsNil()).
			SetClockPinHash(string(hash)).SetClockPinFailures(0).ClearClockPinLockedUntil().Save(ctx)
		if err != nil {
			return fmt.Errorf("attendance: save pin: %w", err)
		}
		if n == 0 {
			return ErrPINWrong
		}
		return nil
	}
	if bcrypt.CompareHashAndPassword([]byte(*emp.ClockPinHash), []byte(pin)) != nil {
		row, err := s.orm.Employee.UpdateOneID(emp.ID).AddClockPinFailures(1).Save(ctx)
		if err != nil {
			return fmt.Errorf("attendance: count wrong pin: %w", err)
		}
		if row.ClockPinFailures < clockPINMaxTries {
			return ErrPINWrong
		}
		if err := row.Update().SetClockPinFailures(0).SetClockPinLockedUntil(now.Add(clockPINLock)).Exec(ctx); err != nil {
			return fmt.Errorf("attendance: lock pin: %w", err)
		}
		return ErrPINLocked
	}
	if emp.ClockPinFailures > 0 || emp.ClockPinLockedUntil != nil {
		if err := emp.Update().SetClockPinFailures(0).ClearClockPinLockedUntil().Exec(ctx); err != nil {
			return fmt.Errorf("attendance: clear wrong pins: %w", err)
		}
	}
	return nil
}

// validClockPIN wants 4 to 6 digits that are not all the same.
func validClockPIN(pin string) error {
	if len(pin) < 4 || len(pin) > 6 || strings.Trim(pin, "0123456789") != "" {
		return refuse.Because("The PIN must be 4 to 6 digits")
	}
	if strings.Count(pin, pin[:1]) == len(pin) {
		return refuse.Because("Choose a PIN with different digits")
	}
	return nil
}

// ResetClockPIN forgets someone's PIN, so they choose a new one with their next clock-in.
func (s *Service) ResetClockPIN(ctx context.Context, tenantID, empID uuid.UUID) error {
	n, err := s.orm.Employee.Update().Where(employee.TenantID(tenantID), employee.ID(empID)).
		ClearClockPinHash().SetClockPinFailures(0).ClearClockPinLockedUntil().Save(ctx)
	if err != nil {
		return fmt.Errorf("attendance: reset pin: %w", err)
	}
	if n == 0 {
		return ErrEmployeeNotFound
	}
	return nil
}
