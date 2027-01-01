package attendance

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancerecord"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/leaverequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/offday"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// The day register is the paper attendance sheet: one row per person, one column per day, a mark
// in each. It shows what stations, terminals and phones recorded, and HR can fill in days nobody
// clocked (a sheet kept on paper, a day without power).

// Register marks.
const (
	MarkPresent = "P"
	MarkHalfDay = "H" // read only: a day cut short
	MarkAbsent  = "A"
	MarkOff     = "O"
	MarkLeave   = "L" // read only: approved leave
	MarkClear   = ""  // takes a mark back
)

// sourceRegister marks records written from the register.
const sourceRegister = "register"

// MaxRegisterMarks bounds one save (60 people for a month).
const MaxRegisterMarks = 2000

// RegisterDay is one cell of the register.
type RegisterDay struct {
	Mark string     `json:"mark"`
	In   *time.Time `json:"in,omitempty"`
	Out  *time.Time `json:"out,omitempty"`
	Late int        `json:"late_minutes,omitempty"`
	// Clocked is true for a day with a clock-in; its mark cannot be changed here.
	Clocked bool `json:"clocked,omitempty"`
}

// RegisterRow is one person's month.
type RegisterRow struct {
	EmployeeID uuid.UUID              `json:"employee_id"`
	Name       string                 `json:"name"`
	Number     string                 `json:"employee_number,omitempty"`
	Left       bool                   `json:"left,omitempty"`
	Days       map[string]RegisterDay `json:"days"` // by YYYY-MM-DD
	Totals     map[string]int         `json:"totals"`
}

// Register is a month of attendance.
type Register struct {
	Month string        `json:"month"`
	Days  int           `json:"days"`
	Rows  []RegisterRow `json:"rows"`
}

// RegisterMark is one change to the register.
type RegisterMark struct {
	EmployeeID uuid.UUID
	Date       time.Time
	Mark       string
}

// RegisterSkip is a change that was not made, with the reason.
type RegisterSkip struct {
	EmployeeID uuid.UUID `json:"employee_id"`
	Date       string    `json:"date"`
	Reason     string    `json:"reason"`
}

// RegisterResult is the outcome of a save.
type RegisterResult struct {
	Saved   int            `json:"saved"`
	Skipped []RegisterSkip `json:"skipped"`
}

// MonthRegister returns the register of one month for the staff of an outlet, or of the company.
// People who left are listed for the months they still worked in.
func (s *Service) MonthRegister(ctx context.Context, tenantID uuid.UUID, month time.Time, outletID *uuid.UUID) (*Register, error) {
	from := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	kept, err := s.hoursKept(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	q := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false),
		employee.Or(employee.Terminated(false), employee.TerminatedAtGTE(from)), kept)
	if outletID != nil {
		q = q.Where(employee.Or(employee.OutletIDIsNil(), employee.OutletID(*outletID)))
	}
	emps, err := q.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: register staff: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(emps))
	rows := make(map[uuid.UUID]*RegisterRow, len(emps))
	for _, e := range emps {
		if personName(e) == "" {
			continue
		}
		r := &RegisterRow{EmployeeID: e.ID, Name: personName(e), Left: e.Terminated,
			Days: map[string]RegisterDay{}, Totals: map[string]int{}}
		if e.EmployeeNumber != nil {
			r.Number = *e.EmployeeNumber
		}
		ids, rows[e.ID] = append(ids, e.ID), r
	}
	out := &Register{Month: from.Format("2006-01"), Days: to.AddDate(0, 0, -1).Day(), Rows: []RegisterRow{}}
	if len(ids) == 0 {
		return out, nil
	}
	facts, err := s.readMonth(ctx, tenantID, ids, from, to)
	if err != nil {
		return nil, err
	}
	for _, o := range facts.off {
		rows[o.EmployeeID].Days[dateOnly(o.Date).Format(time.DateOnly)] = RegisterDay{Mark: MarkOff}
	}
	for _, l := range facts.leave {
		for d := maxTime(dateOnly(l.StartDate), from); d.Before(to) && !d.After(dateOnly(l.EndDate)); d = d.AddDate(0, 0, 1) {
			rows[l.EmployeeID].Days[d.Format(time.DateOnly)] = RegisterDay{Mark: MarkLeave}
		}
	}
	for _, r := range facts.records {
		rows[r.EmployeeID].Days[dateOnly(r.Date).Format(time.DateOnly)] = RegisterDay{
			Mark: markOf(r.Status), In: r.CheckIn, Out: r.CheckOut, Late: metaInt(r.Metadata, "late_minutes"), Clocked: r.CheckIn != nil}
	}
	for _, id := range ids {
		for _, d := range rows[id].Days {
			rows[id].Totals[d.Mark]++
		}
		out.Rows = append(out.Rows, *rows[id])
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		return strings.ToLower(out.Rows[i].Name) < strings.ToLower(out.Rows[j].Name)
	})
	return out, nil
}

// monthFacts is what is recorded for people in [from, to): days off, approved leave that touches it
// and attendance.
type monthFacts struct {
	off     []*ent.OffDay
	leave   []*ent.LeaveRequest
	records []*ent.AttendanceRecord
}

func (s *Service) readMonth(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID, from, to time.Time) (f monthFacts, err error) {
	if f.off, err = s.orm.OffDay.Query().Where(offday.TenantID(tenantID), offday.EmployeeIDIn(ids...),
		offday.DateGTE(from), offday.DateLT(to)).All(ctx); err != nil {
		return f, fmt.Errorf("attendance: days off: %w", err)
	}
	if f.leave, err = s.orm.LeaveRequest.Query().Where(leaverequest.TenantID(tenantID), leaverequest.EmployeeIDIn(ids...),
		leaverequest.StatusEQ(leaverequest.StatusApproved), leaverequest.StartDateLT(to), leaverequest.EndDateGTE(from)).All(ctx); err != nil {
		return f, fmt.Errorf("attendance: leave: %w", err)
	}
	if f.records, err = s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID),
		attendancerecord.EmployeeIDIn(ids...), attendancerecord.DateGTE(from), attendancerecord.DateLT(to)).All(ctx); err != nil {
		return f, fmt.Errorf("attendance: records: %w", err)
	}
	return f, nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func markOf(st attendancerecord.Status) string {
	switch st {
	case attendancerecord.StatusAbsent:
		return MarkAbsent
	case attendancerecord.StatusHalfDay:
		return MarkHalfDay
	}
	return MarkPresent
}

// metaInt reads a whole number from record metadata, which is a float64 once it was stored.
func metaInt(meta map[string]any, key string) int {
	switch v := meta[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

// RegisterAuthor is who fills in the sheet. EmployeeID is their own staff record, Nil without one.
type RegisterAuthor struct {
	UserID     *uuid.UUID
	EmployeeID uuid.UUID
}

// SaveRegister writes marks for days without a clock-in. A present day carries no hours, because
// the sheet does not say when the person came and went. A day somebody clocked in stays as it is.
// A mark can pay a day, so nobody marks their own: that takes a correction another person approves.
func (s *Service) SaveRegister(ctx context.Context, tenantID uuid.UUID, marks []RegisterMark, by RegisterAuthor) (*RegisterResult, error) {
	res := &RegisterResult{Skipped: []RegisterSkip{}}
	if len(marks) == 0 {
		return res, nil
	}
	if len(marks) > MaxRegisterMarks {
		return nil, refuse.Because("Save at most %d days at a time", MaxRegisterMarks)
	}
	zones, err := s.loadZones(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("attendance: zones: %w", err)
	}
	today := localDate(time.Now(), zones.For())
	want := map[empDay]string{}
	empIDs := map[uuid.UUID]bool{}
	var lo, hi time.Time
	for _, m := range marks {
		switch m.Mark {
		case MarkPresent, MarkAbsent, MarkOff, MarkClear:
		default:
			return nil, refuse.Because("Use P for present, A for absent, O for a day off, or leave the day empty")
		}
		d := dateOnly(m.Date)
		want[empDay{m.EmployeeID, d}] = m.Mark
		empIDs[m.EmployeeID] = true
		if lo.IsZero() || d.Before(lo) {
			lo = d
		}
		if d.After(hi) {
			hi = d
		}
	}
	ids := make([]uuid.UUID, 0, len(empIDs))
	for id := range empIDs {
		ids = append(ids, id)
	}
	emps, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false), employee.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: register staff: %w", err)
	}
	outlets := make(map[uuid.UUID]*uuid.UUID, len(emps))
	for _, e := range emps {
		outlets[e.ID] = e.OutletID
	}
	recs, err := s.orm.AttendanceRecord.Query().Where(attendancerecord.TenantID(tenantID), attendancerecord.EmployeeIDIn(ids...),
		attendancerecord.DateGTE(lo), attendancerecord.DateLT(hi.AddDate(0, 0, 1))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: register records: %w", err)
	}
	have := make(map[empDay]*ent.AttendanceRecord, len(recs))
	for _, r := range recs {
		have[empDay{r.EmployeeID, dateOnly(r.Date)}] = r
	}
	offs, err := s.orm.OffDay.Query().Where(offday.TenantID(tenantID), offday.EmployeeIDIn(ids...),
		offday.DateGTE(lo), offday.DateLT(hi.AddDate(0, 0, 1))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: register days off: %w", err)
	}
	off := make(map[empDay]uuid.UUID, len(offs))
	for _, o := range offs {
		off[empDay{o.EmployeeID, dateOnly(o.Date)}] = o.ID
	}

	meta := map[string]any{"source": sourceRegister}
	if by.UserID != nil {
		meta["marked_by"] = by.UserID.String()
	}
	var newRecs []*ent.AttendanceRecordCreate
	var newOffs []*ent.OffDayCreate
	var dropRecs, dropOffs []uuid.UUID
	var present, absent []uuid.UUID // existing records whose status changes
	for k, mark := range want {
		skip := func(reason string) {
			res.Skipped = append(res.Skipped, RegisterSkip{EmployeeID: k.Emp, Date: k.Day.Format(time.DateOnly), Reason: reason})
		}
		outlet, known := outlets[k.Emp]
		if !known {
			skip("not one of your staff")
			continue
		}
		if k.Emp == by.EmployeeID {
			skip("somebody else has to fill in your own days")
			continue
		}
		rec := have[k]
		if rec != nil && rec.CheckIn != nil {
			skip("clocked in that day")
			continue
		}
		if k.Day.After(today) && (mark == MarkPresent || mark == MarkAbsent) {
			skip("the day has not come yet")
			continue
		}
		offID, isOff := off[k]
		if isOff && mark != MarkOff {
			dropOffs = append(dropOffs, offID)
		}
		switch mark {
		case MarkOff, MarkClear:
			if rec != nil {
				dropRecs = append(dropRecs, rec.ID)
			}
			if mark == MarkOff && !isOff {
				newOffs = append(newOffs, s.orm.OffDay.Create().SetTenantID(tenantID).SetEmployeeID(k.Emp).SetDate(k.Day))
			}
		default:
			status := attendancerecord.StatusPresent
			if mark == MarkAbsent {
				status = attendancerecord.StatusAbsent
			}
			switch {
			case rec == nil:
				newRecs = append(newRecs, s.orm.AttendanceRecord.Create().SetTenantID(tenantID).SetEmployeeID(k.Emp).
					SetNillableOutletID(outlet).SetDate(k.Day).SetStatus(status).SetMetadata(meta))
			case rec.Status == status:
			case mark == MarkAbsent:
				absent = append(absent, rec.ID)
			default:
				present = append(present, rec.ID)
			}
		}
		res.Saved++
	}
	sort.Slice(res.Skipped, func(i, j int) bool { return res.Skipped[i].Date < res.Skipped[j].Date })

	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("attendance: register: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if len(dropRecs) > 0 {
		if _, err := tx.AttendanceRecord.Delete().Where(attendancerecord.TenantID(tenantID), attendancerecord.IDIn(dropRecs...),
			attendancerecord.CheckInIsNil()).Exec(ctx); err != nil {
			return nil, fmt.Errorf("attendance: register clear: %w", err)
		}
	}
	if len(dropOffs) > 0 {
		if _, err := tx.OffDay.Delete().Where(offday.TenantID(tenantID), offday.IDIn(dropOffs...)).Exec(ctx); err != nil {
			return nil, fmt.Errorf("attendance: register clear days off: %w", err)
		}
	}
	for _, ch := range []struct {
		ids    []uuid.UUID
		status attendancerecord.Status
	}{{present, attendancerecord.StatusPresent}, {absent, attendancerecord.StatusAbsent}} {
		if len(ch.ids) == 0 {
			continue
		}
		if err := tx.AttendanceRecord.Update().Where(attendancerecord.TenantID(tenantID), attendancerecord.IDIn(ch.ids...),
			attendancerecord.CheckInIsNil()).SetStatus(ch.status).SetMetadata(meta).Exec(ctx); err != nil {
			return nil, fmt.Errorf("attendance: register change: %w", err)
		}
	}
	// Somebody may clock in between the read above and this write; their record wins.
	for i := 0; i < len(newRecs); i += registerChunk {
		if err := tx.AttendanceRecord.CreateBulk(newRecs[i:min(i+registerChunk, len(newRecs))]...).
			OnConflictColumns(attendancerecord.FieldTenantID, attendancerecord.FieldEmployeeID, attendancerecord.FieldDate).
			DoNothing().Exec(ctx); err != nil {
			return nil, fmt.Errorf("attendance: register save: %w", err)
		}
	}
	for i := 0; i < len(newOffs); i += registerChunk {
		if err := tx.OffDay.CreateBulk(newOffs[i:min(i+registerChunk, len(newOffs))]...).
			OnConflictColumns(offday.FieldTenantID, offday.FieldEmployeeID, offday.FieldDate).
			DoNothing().Exec(ctx); err != nil {
			return nil, fmt.Errorf("attendance: register save days off: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("attendance: register commit: %w", err)
	}
	return res, nil
}

// registerChunk is how many rows one insert carries.
const registerChunk = 500
