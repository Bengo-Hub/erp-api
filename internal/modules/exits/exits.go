// Package exits runs a person's way out of the company: the resignation or the employer's notice,
// the clearance list, the final pay HR confirms for payroll, the exit interview and the certificate
// of service. The person stays on staff until the last working day has passed; a job then marks them
// as left, which closes their POS credit and rider work through the staff event.
package exits

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/exitclearance"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/checklists"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/leave"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Zoner tells a company's time zone.
type Zoner interface {
	TenantZone(ctx context.Context, tenantID uuid.UUID) *time.Location
}

// Service runs exits. Every query is tenant-scoped.
type Service struct {
	orm    *ent.Client
	emp    *employees.Service
	pay    *payroll.Service
	rates  *payrollsettings.Service
	leave  *leave.Service
	lists  *checklists.Service
	zones  Zoner
	notify *events.Notifications                                 // optional
	closed func(ctx context.Context, tenantID, exitID uuid.UUID) // optional
}

// OnClosed sets who hears that somebody's employment has ended, so their documents can go to them.
func (s *Service) OnClosed(f func(ctx context.Context, tenantID, exitID uuid.UUID)) { s.closed = f }

// Deps are the modules an exit works with.
type Deps struct {
	Employees  *employees.Service
	Payroll    *payroll.Service
	Rates      *payrollsettings.Service
	Leave      *leave.Service
	Checklists *checklists.Service
	Zones      Zoner
	Notify     *events.Notifications
}

// NewService builds the service.
func NewService(orm *ent.Client, d Deps) *Service {
	return &Service{orm: orm, emp: d.Employees, pay: d.Payroll, rates: d.Rates, leave: d.Leave,
		lists: d.Checklists, zones: d.Zones, notify: d.Notify}
}

// Final pay states shown on a list.
const (
	PayNotConfirmed = "not_confirmed"
	PayConfirmed    = "confirmed"
	PayOnPayslip    = "on_payslip"
)

// View is an exit as a list shows it.
type View struct {
	ID       uuid.UUID        `json:"id"`
	Employee employees.Person `json:"employee"`
	Kind     string           `json:"kind"`
	Status   string           `json:"status"`
	// NoticeDate and LastWorkingDay are YYYY-MM-DD.
	NoticeDate          string     `json:"notice_date,omitempty"`
	LastWorkingDay      string     `json:"last_working_day"`
	Reason              string     `json:"reason,omitempty"`
	CancelReason        string     `json:"cancel_reason,omitempty"`
	RequestedByEmployee bool       `json:"requested_by_employee"`
	ClearanceTotal      int        `json:"clearance_total"`
	ClearanceDone       int        `json:"clearance_done"`
	FinalPayState       string     `json:"final_pay_state"`
	ClosedAt            *time.Time `json:"closed_at,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

// Detail is one exit with everything HR works on.
type Detail struct {
	View
	DateJoined     string                `json:"date_joined,omitempty"`
	Clearance      []ClearanceView       `json:"clearance"`
	FinalPay       *finalpay.Statement   `json:"final_pay,omitempty"`
	FinalPayslipID *uuid.UUID            `json:"final_payslip_id,omitempty"`
	Interview      *schema.ExitInterview `json:"interview,omitempty"`
	// Interviewer is the name of the person who held the interview.
	Interviewer string `json:"interviewer,omitempty"`
	// Questions are the company's interview questions, for the form.
	Questions []string `json:"questions,omitempty"`
}

const isoDay = "2006-01-02"

func dayOf(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format(isoDay)
}

func utcDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// today is the company's calendar date.
func (s *Service) today(ctx context.Context, tenantID uuid.UUID) time.Time {
	return utcDay(time.Now().In(s.zones.TenantZone(ctx, tenantID)))
}

// Filter narrows a list of exits.
type Filter struct {
	Status string
	Kind   string
	People people.Filter
	// From and To pick the exits whose last working day is in the range.
	From, To *time.Time
}

// List returns one page of exits, the latest last working day first.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, f Filter, limit, offset int) ([]View, int, error) {
	q := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), f.People.On(tenantID, employeeexit.FieldEmployeeID))
	if f.Status != "" {
		st := employeeexit.Status(f.Status)
		if err := employeeexit.StatusValidator(st); err != nil {
			return nil, 0, refuse.Because("unknown status %q", f.Status)
		}
		q = q.Where(employeeexit.StatusEQ(st))
	}
	if f.Kind != "" {
		q = q.Where(employeeexit.Kind(f.Kind))
	}
	if f.From != nil {
		q = q.Where(employeeexit.LastWorkingDayGTE(*f.From))
	}
	if f.To != nil {
		q = q.Where(employeeexit.LastWorkingDayLT(f.To.AddDate(0, 0, 1)))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("exits: count: %w", err)
	}
	rows, err := q.Order(ent.Desc(employeeexit.FieldLastWorkingDay), ent.Desc(employeeexit.FieldCreatedAt)).
		Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("exits: list: %w", err)
	}
	views, err := s.views(ctx, tenantID, rows)
	return views, total, err
}

// Counts is how many exits wait for something.
type Counts struct {
	Requested int `json:"requested"` // resignations HR has not accepted yet
	Open      int `json:"open"`
	Leaving   int `json:"leaving_this_month"`
}

// Summary counts the exits in progress.
func (s *Service) Summary(ctx context.Context, tenantID uuid.UUID) (Counts, error) {
	var out Counts
	now := s.today(ctx, tenantID)
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		into  *int
		query *ent.EmployeeExitQuery
	}{
		{&out.Requested, s.orm.EmployeeExit.Query().Where(employeeexit.StatusEQ(employeeexit.StatusRequested))},
		{&out.Open, s.orm.EmployeeExit.Query().Where(employeeexit.StatusEQ(employeeexit.StatusOpen))},
		{&out.Leaving, s.orm.EmployeeExit.Query().Where(employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed),
			employeeexit.LastWorkingDayGTE(first), employeeexit.LastWorkingDayLT(first.AddDate(0, 1, 0)))},
	} {
		n, err := c.query.Where(employeeexit.TenantID(tenantID)).Count(ctx)
		if err != nil {
			return out, fmt.Errorf("exits: summary: %w", err)
		}
		*c.into = n
	}
	return out, nil
}

func (s *Service) views(ctx context.Context, tenantID uuid.UUID, rows []*ent.EmployeeExit) ([]View, error) {
	out := make([]View, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	exitIDs, empIDs := make([]uuid.UUID, len(rows)), make([]uuid.UUID, len(rows))
	for i, x := range rows {
		exitIDs[i], empIDs[i] = x.ID, x.EmployeeID
	}
	people, err := s.emp.People(ctx, tenantID, empIDs...)
	if err != nil {
		return nil, err
	}
	points, err := s.orm.ExitClearance.Query().Where(exitclearance.TenantID(tenantID), exitclearance.ExitIDIn(exitIDs...)).
		Select(exitclearance.FieldExitID, exitclearance.FieldStatus).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: clearance: %w", err)
	}
	total, done := map[uuid.UUID]int{}, map[uuid.UUID]int{}
	for _, p := range points {
		total[p.ExitID]++
		if p.Status != exitclearance.StatusPending {
			done[p.ExitID]++
		}
	}
	for _, x := range rows {
		last := x.LastWorkingDay
		v := View{ID: x.ID, Employee: people[x.EmployeeID], Kind: x.Kind, Status: string(x.Status),
			NoticeDate: dayOf(x.NoticeDate), LastWorkingDay: dayOf(&last), Reason: x.Reason, CancelReason: x.CancelReason,
			RequestedByEmployee: x.RequestedByEmployee, ClearanceTotal: total[x.ID], ClearanceDone: done[x.ID],
			FinalPayState: payState(x), ClosedAt: x.ClosedAt, CreatedAt: x.CreatedAt}
		out = append(out, v)
	}
	return out, nil
}

func payState(x *ent.EmployeeExit) string {
	switch {
	case x.FinalPayslipID != nil:
		return PayOnPayslip
	case x.FinalPay.Confirmed():
		return PayConfirmed
	}
	return PayNotConfirmed
}

func (s *Service) load(ctx context.Context, tenantID, id uuid.UUID) (*ent.EmployeeExit, error) {
	return s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.ID(id)).Only(ctx)
}

// Get returns one exit with its clearance list.
func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return s.detail(ctx, x)
}

func (s *Service) detail(ctx context.Context, x *ent.EmployeeExit) (*Detail, error) {
	views, err := s.views(ctx, x.TenantID, []*ent.EmployeeExit{x})
	if err != nil {
		return nil, err
	}
	points, err := s.orm.ExitClearance.Query().Where(exitclearance.TenantID(x.TenantID), exitclearance.ExitID(x.ID)).
		Order(ent.Asc(exitclearance.FieldPosition), ent.Asc(exitclearance.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: clearance: %w", err)
	}
	clearance, err := s.clearanceViews(ctx, x.TenantID, points)
	if err != nil {
		return nil, err
	}
	list, err := s.lists.Exit(ctx, x.TenantID)
	if err != nil {
		return nil, fmt.Errorf("exits: checklist: %w", err)
	}
	out := &Detail{View: views[0], DateJoined: dayOf(views[0].Employee.DateJoined), Clearance: clearance,
		FinalPay: x.FinalPay, FinalPayslipID: x.FinalPayslipID, Interview: x.Interview, Questions: list.Value.Questions}
	if x.Interview != nil && x.Interview.HeldBy != nil {
		people, err := s.emp.People(ctx, x.TenantID, *x.Interview.HeldBy)
		if err != nil {
			return nil, err
		}
		out.Interviewer = people[*x.Interview.HeldBy].Name
	}
	return out, nil
}

// Input is what HR or the leaver enters about an exit.
type Input struct {
	EmployeeID     uuid.UUID
	Kind           string
	NoticeDate     *time.Time
	LastWorkingDay time.Time
	Reason         string
}

// check validates the dates and kind against the person's employment.
func (s *Service) check(ctx context.Context, tenantID uuid.UUID, in *Input) (employees.Person, error) {
	var none employees.Person
	if !finalpay.ValidKind(in.Kind) {
		return none, refuse.Because("choose how the employment ends")
	}
	if in.LastWorkingDay.IsZero() {
		return none, refuse.Because("the last working day is required")
	}
	in.LastWorkingDay = utcDay(in.LastWorkingDay)
	if in.NoticeDate != nil {
		d := utcDay(*in.NoticeDate)
		in.NoticeDate = &d
		if d.After(in.LastWorkingDay) {
			return none, refuse.Because("the notice cannot be after the last working day")
		}
	}
	if len(in.Reason) > 4000 {
		return none, refuse.Because("the reason is longer than 4000 characters")
	}
	if in.LastWorkingDay.After(time.Now().AddDate(2, 0, 0)) {
		return none, refuse.Because("the last working day is more than two years away")
	}
	people, err := s.emp.People(ctx, tenantID, in.EmployeeID)
	if err != nil {
		return none, err
	}
	p, ok := people[in.EmployeeID]
	if !ok {
		return none, refuse.Because("employee not found")
	}
	if p.DateJoined != nil && in.LastWorkingDay.Before(utcDay(*p.DateJoined)) {
		return none, refuse.Because("the last working day is before %s joined (%s)", p.Name, p.DateJoined.Format("2 January 2006"))
	}
	return p, nil
}

// inProgress is the person's exit that is requested or open.
func (s *Service) inProgress(ctx context.Context, tenantID, employeeID uuid.UUID) (*ent.EmployeeExit, error) {
	x, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeID(employeeID),
		employeeexit.StatusIn(employeeexit.StatusRequested, employeeexit.StatusOpen)).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return x, err
}

// Open starts an exit HR decided on or was told about, with the company's clearance list.
func (s *Service) Open(ctx context.Context, tenantID uuid.UUID, in Input, by *uuid.UUID) (*Detail, error) {
	p, err := s.check(ctx, tenantID, &in)
	if err != nil {
		return nil, err
	}
	if p.Terminated {
		return nil, refuse.Because("%s is already marked as left; reinstate them first to correct their exit", p.Name)
	}
	if cur, err := s.inProgress(ctx, tenantID, in.EmployeeID); err != nil {
		return nil, err
	} else if cur != nil && cur.Status == employeeexit.StatusRequested {
		return nil, refuse.Because("%s has sent a resignation; accept or decline it", p.Name)
	} else if cur != nil {
		return nil, refuse.Because("%s already has an exit in progress", p.Name)
	}
	points, err := s.points(ctx, tenantID, in.Kind)
	if err != nil {
		return nil, err
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	x, err := tx.EmployeeExit.Create().SetTenantID(tenantID).SetEmployeeID(in.EmployeeID).SetKind(in.Kind).
		SetStatus(employeeexit.StatusOpen).SetNillableNoticeDate(in.NoticeDate).SetLastWorkingDay(in.LastWorkingDay).
		SetReason(in.Reason).SetNillableCreatedBy(by).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: open: %w", err)
	}
	if err := addPoints(ctx, tx, x, points, 0); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("exits: commit: %w", err)
	}
	s.tellManager(ctx, tenantID, x, p, fmt.Sprintf("%s is leaving on %s. Plan the handover of their work.", p.Name, in.LastWorkingDay.Format("2 January 2006")))
	return s.detail(ctx, x)
}

// Resign records a resignation the person sends in self-service. It takes effect when HR accepts it.
func (s *Service) Resign(ctx context.Context, tenantID uuid.UUID, in Input, by *uuid.UUID) (*Detail, error) {
	today := s.today(ctx, tenantID)
	in.Kind, in.NoticeDate = finalpay.KindResignation, &today
	p, err := s.check(ctx, tenantID, &in)
	if err != nil {
		return nil, err
	}
	if in.LastWorkingDay.Before(today) {
		return nil, refuse.Because("the last working day cannot be in the past")
	}
	if cur, err := s.inProgress(ctx, tenantID, in.EmployeeID); err != nil {
		return nil, err
	} else if cur != nil {
		return nil, refuse.Because("you already have an exit in progress")
	}
	x, err := s.orm.EmployeeExit.Create().SetTenantID(tenantID).SetEmployeeID(in.EmployeeID).SetKind(in.Kind).
		SetStatus(employeeexit.StatusRequested).SetNoticeDate(today).SetLastWorkingDay(in.LastWorkingDay).
		SetReason(in.Reason).SetRequestedByEmployee(true).SetNillableCreatedBy(by).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: resign: %w", err)
	}
	s.tellManager(ctx, tenantID, x, p, fmt.Sprintf("%s has resigned and asks to leave on %s.", p.Name, in.LastWorkingDay.Format("2 January 2006")))
	return s.own(ctx, x)
}

// Accept turns a resignation into a running exit, with the last working day HR agreed to.
func (s *Service) Accept(ctx context.Context, tenantID, id uuid.UUID, lastDay *time.Time) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.Status != employeeexit.StatusRequested {
		return nil, refuse.Because("this exit is not waiting for an answer")
	}
	in := Input{EmployeeID: x.EmployeeID, Kind: x.Kind, NoticeDate: x.NoticeDate, LastWorkingDay: x.LastWorkingDay}
	if lastDay != nil {
		in.LastWorkingDay = *lastDay
	}
	p, err := s.check(ctx, tenantID, &in)
	if err != nil {
		return nil, err
	}
	points, err := s.points(ctx, tenantID, x.Kind)
	if err != nil {
		return nil, err
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// The status in the condition makes two people accepting at once create one clearance list.
	n, err := tx.EmployeeExit.Update().Where(employeeexit.ID(x.ID), employeeexit.StatusEQ(employeeexit.StatusRequested)).
		SetStatus(employeeexit.StatusOpen).SetLastWorkingDay(in.LastWorkingDay).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: accept: %w", err)
	}
	if n == 0 {
		return nil, refuse.Because("this exit is not waiting for an answer")
	}
	if err := addPoints(ctx, tx, x, points, 0); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("exits: commit: %w", err)
	}
	s.tell(ctx, tenantID, x.ID, p.UserID, "Resignation accepted",
		"Your resignation is accepted. Your last working day is "+in.LastWorkingDay.Format("2 January 2006")+".")
	return s.Get(ctx, tenantID, id)
}

// Update changes the kind, dates or reason of a running exit.
func (s *Service) Update(ctx context.Context, tenantID, id uuid.UUID, in Input) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.Status != employeeexit.StatusOpen {
		return nil, refuse.Because("only an open exit can be changed")
	}
	in.EmployeeID = x.EmployeeID
	if _, err := s.check(ctx, tenantID, &in); err != nil {
		return nil, err
	}
	moved := in.Kind != x.Kind || !in.LastWorkingDay.Equal(utcDay(x.LastWorkingDay)) || dayOf(in.NoticeDate) != dayOf(x.NoticeDate)
	if moved && x.FinalPay.Confirmed() {
		return nil, refuse.Because("the final pay is confirmed for these dates; reopen it before you change them")
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	u := tx.EmployeeExit.UpdateOneID(x.ID).SetKind(in.Kind).SetLastWorkingDay(in.LastWorkingDay).SetReason(in.Reason)
	if in.NoticeDate == nil {
		u = u.ClearNoticeDate()
	} else {
		u = u.SetNoticeDate(*in.NoticeDate)
	}
	if _, err := u.Save(ctx); err != nil {
		return nil, fmt.Errorf("exits: update: %w", err)
	}
	if in.Kind != x.Kind {
		if err := s.swapPoints(ctx, tx, x, in.Kind); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("exits: commit: %w", err)
	}
	return s.Get(ctx, tenantID, id)
}

// Cancel calls an exit off, or declines a resignation. The person stays on staff.
func (s *Service) Cancel(ctx context.Context, tenantID, id uuid.UUID, reason string) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.Status != employeeexit.StatusRequested && x.Status != employeeexit.StatusOpen {
		return nil, refuse.Because("only an exit in progress can be cancelled; reinstate the person to undo one that is closed")
	}
	if err := s.cancel(ctx, x, reason); err != nil {
		return nil, err
	}
	if people, err := s.emp.People(ctx, tenantID, x.EmployeeID); err == nil && x.RequestedByEmployee {
		text := "Your resignation was not accepted."
		if x.Status == employeeexit.StatusOpen {
			text = "Your exit was cancelled. You stay on staff."
		}
		if reason != "" {
			text += " " + reason
		}
		s.tell(ctx, tenantID, x.ID, people[x.EmployeeID].UserID, "Resignation", text)
	}
	return s.Get(ctx, tenantID, id)
}

// cancel ends an exit whose final pay was not posted for payment, and drops its draft payslip line
// by removing the payslip that is not posted yet: the next payroll writes it again.
func (s *Service) cancel(ctx context.Context, x *ent.EmployeeExit, reason string) error {
	if len(reason) > 500 {
		return refuse.Because("the reason is longer than 500 characters")
	}
	if err := s.releasePayslip(ctx, x); err != nil {
		return err
	}
	if err := s.orm.EmployeeExit.UpdateOneID(x.ID).SetStatus(employeeexit.StatusCancelled).SetCancelReason(reason).
		ClearFinalPayslipID().Exec(ctx); err != nil {
		return fmt.Errorf("exits: cancel: %w", err)
	}
	return nil
}

// Withdraw takes back a resignation HR has not accepted yet.
func (s *Service) Withdraw(ctx context.Context, tenantID, employeeID uuid.UUID) error {
	n, err := s.orm.EmployeeExit.Update().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeID(employeeID),
		employeeexit.StatusEQ(employeeexit.StatusRequested)).
		SetStatus(employeeexit.StatusCancelled).SetCancelReason("Withdrawn by the employee").Save(ctx)
	if err != nil {
		return fmt.Errorf("exits: withdraw: %w", err)
	}
	if n == 0 {
		return refuse.Because("there is no resignation waiting for an answer; ask HR to cancel an accepted one")
	}
	return nil
}

// SaveInterview keeps the exit interview.
func (s *Service) SaveInterview(ctx context.Context, tenantID, id uuid.UUID, in schema.ExitInterview) (*Detail, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.Status == employeeexit.StatusCancelled || x.Status == employeeexit.StatusRequested {
		return nil, refuse.Because("the exit is not open")
	}
	if len(in.Answers) > 60 {
		return nil, refuse.Because("an exit interview can have at most 60 answers")
	}
	size := len(in.Note)
	for _, a := range in.Answers {
		size += len(a.Question) + len(a.Answer)
	}
	if size > 40000 {
		return nil, refuse.Because("the interview is too long; keep it under 40,000 characters")
	}
	if in.HeldOn != "" {
		if _, err := time.Parse(isoDay, in.HeldOn); err != nil {
			return nil, refuse.Because("the interview date must be YYYY-MM-DD")
		}
	}
	if in.HeldBy != nil {
		people, err := s.emp.People(ctx, tenantID, *in.HeldBy)
		if err != nil {
			return nil, err
		}
		if _, ok := people[*in.HeldBy]; !ok {
			return nil, refuse.Because("interviewer not found")
		}
	}
	if err := s.orm.EmployeeExit.UpdateOneID(x.ID).SetInterview(&in).Exec(ctx); err != nil {
		return nil, fmt.Errorf("exits: interview: %w", err)
	}
	return s.Get(ctx, tenantID, id)
}

// Own is the exit a member of staff sees of themselves: the newest one that was not called off.
// HR's notes, the interview and an unconfirmed final pay stay out. nil when there is none.
func (s *Service) Own(ctx context.Context, tenantID, employeeID uuid.UUID) (*Detail, error) {
	x, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeID(employeeID),
		employeeexit.StatusNEQ(employeeexit.StatusCancelled)).Order(ent.Desc(employeeexit.FieldCreatedAt)).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("exits: own: %w", err)
	}
	return s.own(ctx, x)
}

func (s *Service) own(ctx context.Context, x *ent.EmployeeExit) (*Detail, error) {
	d, err := s.detail(ctx, x)
	if err != nil {
		return nil, err
	}
	d.Interview, d.Interviewer, d.Questions = nil, "", nil
	if !d.FinalPay.Confirmed() {
		d.FinalPay = nil
	}
	if !x.RequestedByEmployee {
		d.Reason = "" // written by HR, for HR
	}
	for i := range d.Clearance {
		d.Clearance[i].Note = ""
	}
	return d, nil
}

// Certificate holds the facts of a certificate of service.
type Certificate struct {
	Employee    *ent.Employee
	JobTitle    string
	StartDate   *time.Time
	LastDay     time.Time
	PlaceOfWork string
	HandledBy   uuid.UUID // the login that opened the exit; uuid.Nil when unknown
}

// Missing names the facts the law wants on a certificate that are not on record, with where they are
// filled in: the employer's address, the start and the nature of the work (Employment Act s.51(2)).
func (c *Certificate) Missing(companyAddress string) []string {
	var out []string
	if c.StartDate == nil {
		out = append(out, "the start date (employee page, Employment)")
	}
	if strings.TrimSpace(c.JobTitle) == "" {
		out = append(out, "the job title (employee page, Employment)")
	}
	if strings.TrimSpace(companyAddress) == "" {
		out = append(out, "the company's address (company profile)")
	}
	return out
}

// Certificate collects the facts the certificate of service states (Employment Act s.51).
func (s *Service) Certificate(ctx context.Context, tenantID, id uuid.UUID) (*Certificate, error) {
	x, err := s.load(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if x.Status != employeeexit.StatusOpen && x.Status != employeeexit.StatusClosed {
		return nil, refuse.Because("accept the exit before you print the certificate")
	}
	e, err := s.emp.Get(ctx, tenantID, x.EmployeeID)
	if err != nil {
		return nil, err
	}
	people, err := s.emp.People(ctx, tenantID, x.EmployeeID)
	if err != nil {
		return nil, err
	}
	p := people[x.EmployeeID]
	c := &Certificate{Employee: e, JobTitle: p.JobTitle, StartDate: p.DateJoined, LastDay: x.LastWorkingDay, PlaceOfWork: p.Outlet}
	if x.CreatedBy != nil && !x.RequestedByEmployee {
		c.HandledBy = *x.CreatedBy
	}
	return c, nil
}

// tell sends a notice to one login; people without a login are skipped.
func (s *Service) tell(ctx context.Context, tenantID, exitID uuid.UUID, user *uuid.UUID, title, text string) {
	if s.notify == nil || user == nil {
		return
	}
	_ = s.notify.RequestNotification(ctx, tenantID, exitID.String(), events.NotificationRequest{
		UserID: user.String(), Title: title, Message: text, NotificationType: "employee_exit",
		Data: map[string]any{"exit_id": exitID.String()},
	})
}

func (s *Service) tellManager(ctx context.Context, tenantID uuid.UUID, x *ent.EmployeeExit, p employees.Person, text string) {
	if p.ManagerID == nil {
		return
	}
	people, err := s.emp.People(ctx, tenantID, *p.ManagerID)
	if err != nil {
		return
	}
	s.tell(ctx, tenantID, x.ID, people[*p.ManagerID].UserID, "Staff exit", text)
}

// points is the company's clearance list for a kind of exit.
func (s *Service) points(ctx context.Context, tenantID uuid.UUID, kind string) ([]checklists.Item, error) {
	list, err := s.lists.Exit(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("exits: checklist: %w", err)
	}
	return list.Value.For(kind), nil
}

func addPoints(ctx context.Context, tx *ent.Tx, x *ent.EmployeeExit, items []checklists.Item, from int) error {
	if len(items) == 0 {
		return nil
	}
	rows := make([]*ent.ExitClearanceCreate, len(items))
	for i, it := range items {
		rows[i] = tx.ExitClearance.Create().SetTenantID(x.TenantID).SetExitID(x.ID).SetArea(it.Area).SetTitle(it.Title).SetPosition(from + i)
	}
	if err := tx.ExitClearance.CreateBulk(rows...).Exec(ctx); err != nil {
		return fmt.Errorf("exits: clearance list: %w", err)
	}
	return nil
}

// swapPoints follows a change of kind: points only the old kind asks for go when nobody worked on
// them yet, and the new kind's are added.
func (s *Service) swapPoints(ctx context.Context, tx *ent.Tx, x *ent.EmployeeExit, kind string) error {
	before, err := s.points(ctx, x.TenantID, x.Kind)
	if err != nil {
		return err
	}
	after, err := s.points(ctx, x.TenantID, kind)
	if err != nil {
		return err
	}
	has := func(items []checklists.Item, title string) bool {
		return slices.ContainsFunc(items, func(it checklists.Item) bool { return it.Title == title })
	}
	var gone []string
	for _, it := range before {
		if !has(after, it.Title) {
			gone = append(gone, it.Title)
		}
	}
	if len(gone) > 0 {
		if _, err := tx.ExitClearance.Delete().Where(exitclearance.ExitID(x.ID), exitclearance.TitleIn(gone...),
			exitclearance.StatusEQ(exitclearance.StatusPending), exitclearance.LossDamageIDIsNil()).Exec(ctx); err != nil {
			return fmt.Errorf("exits: clearance list: %w", err)
		}
	}
	left, err := tx.ExitClearance.Query().Where(exitclearance.ExitID(x.ID)).All(ctx)
	if err != nil {
		return fmt.Errorf("exits: clearance list: %w", err)
	}
	last := 0
	var add []checklists.Item
	for _, it := range after {
		if !slices.ContainsFunc(left, func(p *ent.ExitClearance) bool { return p.Title == it.Title }) {
			add = append(add, it)
		}
	}
	for _, p := range left {
		last = max(last, p.Position+1)
	}
	return addPoints(ctx, tx, x, add, last)
}
