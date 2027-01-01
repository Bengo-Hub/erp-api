package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancepunch"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
)

// metaOutSource on a day's record says which way the last clock-out came in (a punch source).
const metaOutSource = "out_source"

// clockEvent is one clock-in or clock-out that already passed the checks of the way it came in:
// the own phone (location), a clock-in station (PIN) or the till (the till's own login).
type clockEvent struct {
	Out     bool
	At      time.Time
	Source  attendancepunch.Source
	Device  *ent.AttendanceDevice // the station; nil for the others
	Flagged bool
	Lat     string // decimal degrees, empty without a location
	Lng     string
	Record  map[string]any // merged into the day's record
	Punch   map[string]any // kept on the punch
}

// clock writes the event to the person's work day and keeps a punch for it. A clock-in on a day
// that already has one answers ErrClockedIn with that record; a clock-out without a clock-in
// answers ErrNotClockedIn. A second clock-out moves the end of the day, like on a terminal.
func (s *Service) clock(ctx context.Context, tenantID uuid.UUID, emp *ent.Employee, ev clockEvent) (*ent.AttendanceRecord, error) {
	dc, err := s.resolveDay(ctx, tenantID, emp, nil, time.Time{}, ev.At, nil, false)
	if err != nil {
		return nil, err
	}
	open, err := s.orm.AttendanceRecord.Query().Where(
		attendancerecord.TenantID(tenantID), attendancerecord.EmployeeID(emp.ID),
		attendancerecord.Date(dc.WorkDate), attendancerecord.CheckInNotNil()).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("attendance: open record: %w", err)
	}
	var rec *ent.AttendanceRecord
	status := 0
	if ev.Out {
		if open == nil {
			return nil, ErrNotClockedIn
		}
		if open.Metadata[metaFlagged] == true {
			ev.Record[metaFlagged] = true
		}
		ev.Record[metaOutSource] = string(ev.Source)
		status = stateOut
		rec, err = s.CheckOutWith(ctx, tenantID, open.ID, ev.At, ev.Record)
	} else {
		if open != nil {
			return open, ErrClockedIn
		}
		rec, err = s.CheckIn(ctx, tenantID, CheckInInput{EmployeeID: emp.ID, Date: dc.WorkDate, CheckIn: ev.At,
			Source: string(ev.Source), GPSLat: ev.Lat, GPSLng: ev.Lng, Metadata: ev.Record})
	}
	if err != nil {
		return nil, err
	}
	b := s.orm.AttendancePunch.Create().SetTenantID(tenantID).SetDevicePin(emp.ID.String()).
		SetEmployeeID(emp.ID).SetPunchedAt(ev.At).SetStatus(status).
		SetSource(ev.Source).SetProcessed(true).SetAttendanceRecordID(rec.ID).
		SetFlagged(ev.Flagged).SetMetadata(ev.Punch)
	if ev.Device != nil {
		b = b.SetDeviceID(ev.Device.ID).SetDeviceSn(ev.Device.SerialNumber)
	}
	if err := b.OnConflictColumns(attendancepunch.FieldDeviceSn, attendancepunch.FieldDevicePin, attendancepunch.FieldPunchedAt).
		DoNothing().Exec(ctx); err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Warn("clock punch row not written", zap.String("source", string(ev.Source)), zap.Error(err))
	}
	return rec, nil
}
