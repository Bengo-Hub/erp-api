package attendance

import (
	"context"
	"fmt"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/offday"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/ent/timesheet"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Days worth a look before they are paid. The records list filters on them and the payroll preview
// names them, so a flagged clock-in reaches the people who decide about it.
const (
	ReviewFlagged    = "flagged"      // clocked in or out away from work, or without the photo asked for
	ReviewNoClockOut = "no_clock_out" // clocked in and never out
	reviewAny        = "any"
)

// Record metadata of a flag and its answer.
const (
	metaFlagged    = "flagged"
	metaFlagAnswer = "flag_answer"
)

// openTooLong is how long after a clock-in a missing clock-out counts as forgotten. No shift lasts
// that long, so somebody on a night shift is not listed while still at work.
const openTooLong = 16 * time.Hour

// reviewsOf lists why a record is worth a look. A day that is not paid needs none.
func reviewsOf(r *ent.AttendanceRecord, now time.Time) []string {
	out := []string{}
	if r.Status == attendancerecord.StatusAbsent {
		return out
	}
	if r.Metadata[metaFlagged] == true {
		out = append(out, ReviewFlagged)
	}
	if r.CheckIn != nil && r.CheckOut == nil && r.CheckIn.Before(now.Add(-openTooLong)) {
		out = append(out, ReviewNoClockOut)
	}
	return out
}

// reviewFilter is reviewsOf as a query.
func reviewFilter(what string, now time.Time) (predicate.AttendanceRecord, error) {
	paid := attendancerecord.StatusNEQ(attendancerecord.StatusAbsent)
	flagged := attendancerecord.And(paid, func(s *entsql.Selector) {
		s.Where(sqljson.ValueEQ(s.C(attendancerecord.FieldMetadata), true, sqljson.Path(metaFlagged)))
	})
	open := attendancerecord.And(paid, attendancerecord.CheckInLT(now.Add(-openTooLong)), attendancerecord.CheckOutIsNil())
	switch what {
	case ReviewFlagged:
		return flagged, nil
	case ReviewNoClockOut:
		return open, nil
	case reviewAny:
		return attendancerecord.Or(flagged, open), nil
	}
	return nil, refuse.Because("review must be %s, %s or %s", ReviewFlagged, ReviewNoClockOut, reviewAny)
}

// FlagAnswer is what a manager decides about a flagged day.
type FlagAnswer struct {
	AtWork bool
	Note   string
	By     *uuid.UUID
}

// AnswerFlag settles a flagged day. At work keeps it as it is. Not at work takes the clock-in back, so
// the day counts as absent; the times stay in corrections[], and the person can still ask for a
// correction.
func (s *Service) AnswerFlag(ctx context.Context, tenantID, recordID uuid.UUID, a FlagAnswer) (*ent.AttendanceRecord, error) {
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rec, err := tx.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID), attendancerecord.ID(recordID)).ForUpdate().Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: load record: %w", err)
	}
	if rec.Metadata[metaFlagged] != true {
		return nil, refuse.Because("This day is not waiting for an answer.")
	}
	now := time.Now().UTC()
	meta := make(map[string]any, len(rec.Metadata)+2)
	for k, v := range rec.Metadata {
		meta[k] = v
	}
	meta[metaFlagged] = false
	answer := map[string]any{"at_work": a.AtWork, "at": now.Format(time.RFC3339)}
	if a.By != nil {
		answer["by"] = a.By.String()
	}
	note := strings.TrimSpace(a.Note)
	if note != "" {
		answer["note"] = note
	}
	meta[metaFlagAnswer] = answer
	u := rec.Update()
	if !a.AtWork {
		reason := note
		if reason == "" {
			reason = "Not at work"
		}
		appendCorrection(meta, map[string]any{"reason": reason, "before": timesMap(rec.CheckIn, rec.CheckOut, string(rec.Status)),
			"after": timesMap(nil, nil, string(attendancerecord.StatusAbsent)), "applied_at": now.Format(time.RFC3339)})
		meta["late_minutes"], meta["early_leave_minutes"], meta["early_leave"] = 0, 0, false
		u = u.ClearCheckIn().ClearCheckOut().SetStatus(attendancerecord.StatusAbsent).
			SetTotalSecondsWorked(0).SetRegularHours(decimal.Zero).SetOvertimeHours(decimal.Zero)
	}
	row, err := u.SetMetadata(meta).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: answer the flag: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("attendance: commit: %w", err)
	}
	row = row.Unwrap()
	s.publishRecord(ctx, row)
	if !a.AtWork {
		s.tellRefused(ctx, row, note)
	}
	return row, nil
}

// tellRefused lets the person know that the day is not paid, while they still remember it and can ask for
// a correction. The answer stands when the message cannot be sent.
func (s *Service) tellRefused(ctx context.Context, rec *ent.AttendanceRecord, note string) {
	day := rec.Date.Format("2 January 2006")
	message := "Your clock-in on " + day + " was not accepted, so the day counts as absent."
	if note != "" {
		message += " Reason: " + strings.TrimSuffix(note, ".") + "."
	}
	err := s.notices.RequestNotification(ctx, rec.TenantID, rec.ID.String(), events.NotificationRequest{
		UserID: rec.EmployeeID.String(), NotificationType: "hrm.clock_in_refused", Page: "/ess",
		Title:   "Your clock-in on " + day + " was not accepted",
		Message: message + " If you were at work, ask for a correction.",
		Data:    map[string]any{"record_id": rec.ID.String(), "date": rec.Date.Format("2006-01-02")},
	})
	if err != nil {
		s.log.Warn("attendance: tell about a refused clock-in", zap.String("record_id", rec.ID.String()), zap.Error(err))
	}
}

// Whose record it is, for the handlers that keep people from deciding about themselves.

// RecordEmployee is the person an attendance record is about.
func (s *Service) RecordEmployee(ctx context.Context, tenantID, id uuid.UUID) (uuid.UUID, error) {
	r, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID), attendancerecord.ID(id)).
		Select(attendancerecord.FieldID, attendancerecord.FieldEmployeeID).Only(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("attendance: whose record: %w", err)
	}
	return r.EmployeeID, nil
}

// OffDayEmployee is the person who has the day off.
func (s *Service) OffDayEmployee(ctx context.Context, tenantID, id uuid.UUID) (uuid.UUID, error) {
	r, err := s.orm.OffDay.Query().Where(offday.TenantID(tenantID), offday.ID(id)).
		Select(offday.FieldID, offday.FieldEmployeeID).Only(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("attendance: whose day off: %w", err)
	}
	return r.EmployeeID, nil
}

// TimesheetEmployee is the person whose hours a timesheet holds.
func (s *Service) TimesheetEmployee(ctx context.Context, tenantID, id uuid.UUID) (uuid.UUID, error) {
	r, err := s.orm.Timesheet.Query().Where(timesheet.TenantID(tenantID), timesheet.ID(id)).
		Select(timesheet.FieldID, timesheet.FieldEmployeeID).Only(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("attendance: whose timesheet: %w", err)
	}
	return r.EmployeeID, nil
}
