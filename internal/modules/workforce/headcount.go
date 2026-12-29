// Package workforce plans the staff of a company: how many people each job may have in a year and
// what that costs (headcount), and who could take over the key jobs (succession). Who is in a job
// today is always counted from the staff records, never kept here.
package workforce

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/headcountposition"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/jobposting"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Service plans staff. Every query is tenant-scoped.
type Service struct {
	orm *ent.Client
	emp *employees.Service
}

// NewService builds the service.
func NewService(orm *ent.Client, emp *employees.Service) *Service {
	return &Service{orm: orm, emp: emp}
}

// Ref is a named record.
type Ref struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// Position is one line of the plan with who fills it today.
type Position struct {
	ID             uuid.UUID       `json:"id"`
	Year           int             `json:"year"`
	JobTitle       Ref             `json:"job_title"`
	Department     *Ref            `json:"department,omitempty"`
	Outlet         *Ref            `json:"outlet,omitempty"`
	EmploymentType string          `json:"employment_type,omitempty"`
	Planned        int             `json:"planned"`
	MonthlyCost    decimal.Decimal `json:"monthly_cost"`
	StartMonth     int             `json:"start_month"`
	// YearCost is the monthly cost of the people the line pays for, from the start month to December.
	YearCost   decimal.Decimal `json:"year_cost"`
	Status     string          `json:"status"`
	Note       string          `json:"note,omitempty"`
	ApprovedAt *time.Time      `json:"approved_at,omitempty"`
	// Filled is how many people are in the job now, Open how many are still to be hired (none on a
	// frozen line) and Recruiting how many an open job advert asks for.
	Filled     int `json:"filled"`
	Open       int `json:"open"`
	Recruiting int `json:"recruiting"`
}

// Unplanned is a job with people in it that no line of the plan covers.
type Unplanned struct {
	JobTitle   *Ref `json:"job_title,omitempty"` // absent: people without a job title
	Department *Ref `json:"department,omitempty"`
	Outlet     *Ref `json:"outlet,omitempty"`
	People     int  `json:"people"`
}

// Totals sums a year's plan.
type Totals struct {
	Planned  int             `json:"planned"`
	Filled   int             `json:"filled"`
	Open     int             `json:"open"`    // planned places nobody fills yet
	Surplus  int             `json:"surplus"` // people above the plan, unplanned jobs included
	YearCost decimal.Decimal `json:"year_cost"`
}

// Plan is a year's staffing plan.
type Plan struct {
	Year      int         `json:"year"`
	Positions []Position  `json:"positions"`
	Unplanned []Unplanned `json:"unplanned"`
	Totals    Totals      `json:"totals"`
}

// group is a number of people with the same job title, department and branch.
type group struct {
	title, dept, outlet uuid.UUID // uuid.Nil: not set
	people              int
}

func (g group) fits(p *ent.HeadcountPosition) bool {
	return p.JobTitleID == g.title &&
		(p.DepartmentID == nil || *p.DepartmentID == g.dept) &&
		(p.OutletID == nil || *p.OutletID == g.outlet)
}

// fill spreads the people in each job over the lines of the plan. The line that says most about a
// job (its branch and department) comes first, then the one that starts first. People beyond the
// planned number count on the last line that fits, so it shows more filled than planned; people no
// line fits are returned.
func fill(lines []*ent.HeadcountPosition, groups []group) (map[uuid.UUID]int, []group) {
	detail := func(p *ent.HeadcountPosition) int {
		n := 0
		if p.OutletID != nil {
			n++
		}
		if p.DepartmentID != nil {
			n++
		}
		return n
	}
	order := slices.Clone(lines)
	slices.SortStableFunc(order, func(a, b *ent.HeadcountPosition) int {
		if d := detail(b) - detail(a); d != 0 {
			return d
		}
		return a.StartMonth - b.StartMonth
	})
	filled := make(map[uuid.UUID]int, len(lines))
	var left []group
	for _, g := range groups {
		var last *ent.HeadcountPosition
		for _, p := range order {
			if !g.fits(p) {
				continue
			}
			last = p
			take := min(g.people, max(0, p.Planned-filled[p.ID]))
			filled[p.ID] += take
			g.people -= take
		}
		switch {
		case g.people == 0:
		case last != nil:
			filled[last.ID] += g.people
		default:
			left = append(left, g)
		}
	}
	return filled, left
}

// needs says how many people a line still has to hire and what it costs in its year. A frozen line
// hires nobody, so it costs only the planned people it already has.
func needs(p *ent.HeadcountPosition, filled int) (open int, yearCost decimal.Decimal) {
	paid := p.Planned
	if p.Status == headcountposition.StatusFrozen {
		paid = min(p.Planned, filled)
	} else {
		open = max(0, p.Planned-filled)
	}
	return open, p.MonthlyCost.Mul(decimal.NewFromInt(int64(paid * (13 - p.StartMonth)))).Round(2)
}

// inJobs counts the people on staff by job title, department and branch.
func (s *Service) inJobs(ctx context.Context, tenantID, outletID uuid.UUID) ([]group, error) {
	var rows []struct {
		Title  *uuid.UUID `json:"job_title_id"`
		Dept   *uuid.UUID `json:"department_id"`
		Outlet *uuid.UUID `json:"outlet_id"`
		People int        `json:"people"`
	}
	q := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false), employee.Terminated(false))
	if outletID != uuid.Nil {
		q = q.Where(employee.OutletID(outletID))
	}
	h := entsql.Table(hrdetails.Table)
	err := q.Where(func(sel *entsql.Selector) {
		sel.LeftJoin(h).On(sel.C(employee.FieldID), h.C(hrdetails.FieldEmployeeID))
		sel.GroupBy(h.C(hrdetails.FieldJobTitleID), h.C(hrdetails.FieldDepartmentID))
	}).GroupBy(employee.FieldOutletID).Aggregate(
		func(*entsql.Selector) string { return h.C(hrdetails.FieldJobTitleID) },
		func(*entsql.Selector) string { return h.C(hrdetails.FieldDepartmentID) },
		func(sel *entsql.Selector) string {
			return entsql.As(entsql.Count(entsql.Distinct(sel.C(employee.FieldID))), "people")
		},
	).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("workforce: people in jobs: %w", err)
	}
	id := func(p *uuid.UUID) uuid.UUID {
		if p == nil {
			return uuid.Nil
		}
		return *p
	}
	out := make([]group, len(rows))
	for i, r := range rows {
		out[i] = group{title: id(r.Title), dept: id(r.Dept), outlet: id(r.Outlet), people: r.People}
	}
	return out, nil
}

// recruiting sums the places of open job adverts by title, lower case. An advert names its title in
// words, so the match is by name.
func (s *Service) recruiting(ctx context.Context, tenantID uuid.UUID) (map[string]int, error) {
	rows, err := s.orm.JobPosting.Query().Where(jobposting.TenantID(tenantID), jobposting.StatusEQ(jobposting.StatusOpen)).
		Select(jobposting.FieldTitle, jobposting.FieldNumPositions).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("workforce: job adverts: %w", err)
	}
	out := map[string]int{}
	for _, r := range rows {
		out[strings.ToLower(strings.TrimSpace(r.Title))] += r.NumPositions
	}
	return out, nil
}

// Headcount returns a year's plan against the people on staff today. outletID narrows it to a branch.
func (s *Service) Headcount(ctx context.Context, tenantID, outletID uuid.UUID, year int) (*Plan, error) {
	q := s.orm.HeadcountPosition.Query().Where(headcountposition.TenantID(tenantID), headcountposition.Year(year))
	if outletID != uuid.Nil {
		q = q.Where(headcountposition.OutletID(outletID))
	}
	lines, err := q.Order(ent.Asc(headcountposition.FieldCreatedAt)).Limit(2000).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("workforce: plan: %w", err)
	}
	groups, err := s.inJobs(ctx, tenantID, outletID)
	if err != nil {
		return nil, err
	}
	adverts, err := s.recruiting(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	filled, left := fill(lines, groups)

	names := s.names(ctx, tenantID, lines, left)
	out := &Plan{Year: year, Positions: make([]Position, 0, len(lines)), Unplanned: make([]Unplanned, 0, len(left))}
	counted := map[string]bool{}
	for _, p := range lines {
		open, cost := needs(p, filled[p.ID])
		v := Position{ID: p.ID, Year: p.Year, JobTitle: Ref{p.JobTitleID, names.titles[p.JobTitleID]}, Department: ref(p.DepartmentID, names.depts),
			Outlet: ref(p.OutletID, names.outlets), EmploymentType: p.EmploymentType, Planned: p.Planned, MonthlyCost: p.MonthlyCost,
			StartMonth: p.StartMonth, YearCost: cost, Status: string(p.Status), Note: p.Note, ApprovedAt: p.ApprovedAt, Filled: filled[p.ID], Open: open}
		// An advert names no branch, so it counts once, on the first line of its title.
		if key := strings.ToLower(strings.TrimSpace(v.JobTitle.Name)); key != "" && !counted[key] {
			v.Recruiting, counted[key] = adverts[key], true
		}
		out.Positions = append(out.Positions, v)
		out.Totals.Planned += p.Planned
		out.Totals.Filled += v.Filled
		out.Totals.Open += v.Open
		out.Totals.Surplus += max(0, v.Filled-p.Planned)
		out.Totals.YearCost = out.Totals.YearCost.Add(v.YearCost)
	}
	for _, g := range left {
		out.Unplanned = append(out.Unplanned, Unplanned{JobTitle: ref(&g.title, names.titles), Department: ref(&g.dept, names.depts),
			Outlet: ref(&g.outlet, names.outlets), People: g.people})
		out.Totals.Filled += g.people
		out.Totals.Surplus += g.people
	}
	slices.SortStableFunc(out.Unplanned, func(a, b Unplanned) int { return b.People - a.People })
	return out, nil
}

type nameSet struct{ titles, depts, outlets map[uuid.UUID]string }

func ref(id *uuid.UUID, names map[uuid.UUID]string) *Ref {
	if id == nil || *id == uuid.Nil {
		return nil
	}
	return &Ref{ID: *id, Name: names[*id]}
}

func (s *Service) names(ctx context.Context, tenantID uuid.UUID, lines []*ent.HeadcountPosition, left []group) nameSet {
	titles, depts, outlets := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, p := range lines {
		titles[p.JobTitleID] = true
		if p.DepartmentID != nil {
			depts[*p.DepartmentID] = true
		}
		if p.OutletID != nil {
			outlets[*p.OutletID] = true
		}
	}
	for _, g := range left {
		titles[g.title], depts[g.dept], outlets[g.outlet] = true, true, true
	}
	return nameSet{titles: s.emp.JobTitles(ctx, tenantID, ids(titles)), depts: s.emp.Departments(ctx, tenantID, ids(depts)),
		outlets: s.emp.Outlets(ctx, tenantID, ids(outlets))}
}

func ids(set map[uuid.UUID]bool) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(set))
	for id := range set {
		if id != uuid.Nil {
			out = append(out, id)
		}
	}
	return out
}

// PositionInput is one line of the plan as HR enters it.
type PositionInput struct {
	Year           int             `json:"year"`
	JobTitleID     uuid.UUID       `json:"job_title_id"`
	DepartmentID   *uuid.UUID      `json:"department_id"`
	OutletID       *uuid.UUID      `json:"outlet_id"`
	EmploymentType string          `json:"employment_type"`
	Planned        int             `json:"planned"`
	MonthlyCost    decimal.Decimal `json:"monthly_cost"`
	StartMonth     int             `json:"start_month"`
	Note           string          `json:"note"`
}

func (s *Service) checkPosition(ctx context.Context, tenantID uuid.UUID, in *PositionInput) error {
	if in.StartMonth == 0 {
		in.StartMonth = 1
	}
	in.Note, in.EmploymentType = strings.TrimSpace(in.Note), strings.TrimSpace(in.EmploymentType)
	switch now := time.Now().Year(); {
	case in.Year < now-10 || in.Year > now+10:
		return refuse.Because("choose a year close to this one")
	case in.Planned < 0 || in.Planned > 100000:
		return refuse.Because("the number of people must be between 0 and 100,000")
	case in.StartMonth < 1 || in.StartMonth > 12:
		return refuse.Because("the start month must be between 1 and 12")
	case in.MonthlyCost.IsNegative() || in.MonthlyCost.GreaterThan(decimal.New(1, 12)):
		return refuse.Because("the monthly cost is not valid")
	case len(in.Note) > 500 || len(in.EmploymentType) > 60:
		return refuse.Because("the note is longer than 500 characters")
	}
	in.MonthlyCost = in.MonthlyCost.Round(2)
	return s.checkJob(ctx, tenantID, in.JobTitleID, in.DepartmentID, in.OutletID)
}

// checkJob makes sure a job title, department and branch belong to the company.
func (s *Service) checkJob(ctx context.Context, tenantID, title uuid.UUID, dept, outlet *uuid.UUID) error {
	known := func(names map[uuid.UUID]string, id uuid.UUID) bool { _, ok := names[id]; return ok }
	if !known(s.emp.JobTitles(ctx, tenantID, []uuid.UUID{title}), title) {
		return refuse.Because("choose a job title from your list")
	}
	if dept != nil && !known(s.emp.Departments(ctx, tenantID, []uuid.UUID{*dept}), *dept) {
		return refuse.Because("choose a department from your list")
	}
	if outlet != nil && !known(s.emp.Outlets(ctx, tenantID, []uuid.UUID{*outlet}), *outlet) {
		return refuse.Because("choose one of your branches")
	}
	return nil
}

// AddPosition puts a line on the plan, as a draft.
func (s *Service) AddPosition(ctx context.Context, tenantID uuid.UUID, in PositionInput) (uuid.UUID, error) {
	if err := s.checkPosition(ctx, tenantID, &in); err != nil {
		return uuid.Nil, err
	}
	p, err := s.orm.HeadcountPosition.Create().SetTenantID(tenantID).SetYear(in.Year).SetJobTitleID(in.JobTitleID).
		SetNillableDepartmentID(in.DepartmentID).SetNillableOutletID(in.OutletID).SetEmploymentType(in.EmploymentType).
		SetPlanned(in.Planned).SetMonthlyCost(in.MonthlyCost).SetStartMonth(in.StartMonth).SetNote(in.Note).Save(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("workforce: add: %w", err)
	}
	return p.ID, nil
}

func (s *Service) position(ctx context.Context, tenantID, id uuid.UUID) (*ent.HeadcountPosition, error) {
	return s.orm.HeadcountPosition.Query().Where(headcountposition.TenantID(tenantID), headcountposition.ID(id)).Only(ctx)
}

// UpdatePosition changes a line. An approved line goes back to draft, because what was approved is
// no longer what it says.
func (s *Service) UpdatePosition(ctx context.Context, tenantID, id uuid.UUID, in PositionInput) error {
	p, err := s.position(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if p.Status == headcountposition.StatusFrozen {
		return refuse.Because("this line is frozen; release it before you change it")
	}
	if err := s.checkPosition(ctx, tenantID, &in); err != nil {
		return err
	}
	u := p.Update().SetYear(in.Year).SetJobTitleID(in.JobTitleID).SetEmploymentType(in.EmploymentType).SetPlanned(in.Planned).
		SetMonthlyCost(in.MonthlyCost).SetStartMonth(in.StartMonth).SetNote(in.Note).
		SetStatus(headcountposition.StatusDraft).ClearApprovedBy().ClearApprovedAt()
	if in.DepartmentID == nil {
		u = u.ClearDepartmentID()
	} else {
		u = u.SetDepartmentID(*in.DepartmentID)
	}
	if in.OutletID == nil {
		u = u.ClearOutletID()
	} else {
		u = u.SetOutletID(*in.OutletID)
	}
	if err := u.Exec(ctx); err != nil {
		return fmt.Errorf("workforce: update: %w", err)
	}
	return nil
}

// SetStatus approves, freezes or returns lines to draft. A frozen line keeps its people but nobody
// new is hired for it.
func (s *Service) SetStatus(ctx context.Context, tenantID uuid.UUID, lines []uuid.UUID, status string, by *uuid.UUID) error {
	st := headcountposition.Status(status)
	if headcountposition.StatusValidator(st) != nil {
		return refuse.Because("choose draft, approved or frozen")
	}
	if len(lines) == 0 || len(lines) > 2000 {
		return refuse.Because("choose the lines to change")
	}
	u := s.orm.HeadcountPosition.Update().Where(headcountposition.TenantID(tenantID), headcountposition.IDIn(lines...)).SetStatus(st)
	switch st {
	case headcountposition.StatusApproved:
		u = u.SetApprovedAt(time.Now().UTC()).SetNillableApprovedBy(by)
	case headcountposition.StatusDraft:
		u = u.ClearApprovedAt().ClearApprovedBy()
	}
	n, err := u.Save(ctx)
	if err != nil {
		return fmt.Errorf("workforce: status: %w", err)
	}
	if n == 0 {
		return &ent.NotFoundError{}
	}
	return nil
}

// RemovePosition takes a line off the plan.
func (s *Service) RemovePosition(ctx context.Context, tenantID, id uuid.UUID) error {
	p, err := s.position(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if err := s.orm.HeadcountPosition.DeleteOne(p).Exec(ctx); err != nil {
		return fmt.Errorf("workforce: remove: %w", err)
	}
	return nil
}

// CopyYear starts a year's plan from another year's, as drafts from January.
func (s *Service) CopyYear(ctx context.Context, tenantID uuid.UUID, from, to int) (int, error) {
	now := time.Now().Year()
	if from == to || to < now-10 || to > now+10 {
		return 0, refuse.Because("choose another year close to this one")
	}
	if exists, err := s.orm.HeadcountPosition.Query().Where(headcountposition.TenantID(tenantID), headcountposition.Year(to)).Exist(ctx); err != nil {
		return 0, fmt.Errorf("workforce: copy: %w", err)
	} else if exists {
		return 0, refuse.Because("%d already has a plan", to)
	}
	lines, err := s.orm.HeadcountPosition.Query().Where(headcountposition.TenantID(tenantID), headcountposition.Year(from)).
		Order(ent.Asc(headcountposition.FieldCreatedAt)).Limit(2000).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("workforce: copy: %w", err)
	}
	if len(lines) == 0 {
		return 0, refuse.Because("%d has no plan to copy", from)
	}
	rows := make([]*ent.HeadcountPositionCreate, len(lines))
	for i, p := range lines {
		rows[i] = s.orm.HeadcountPosition.Create().SetTenantID(tenantID).SetYear(to).SetJobTitleID(p.JobTitleID).
			SetNillableDepartmentID(p.DepartmentID).SetNillableOutletID(p.OutletID).SetEmploymentType(p.EmploymentType).
			SetPlanned(p.Planned).SetMonthlyCost(p.MonthlyCost).SetNote(p.Note)
	}
	if err := s.orm.HeadcountPosition.CreateBulk(rows...).Exec(ctx); err != nil {
		return 0, fmt.Errorf("workforce: copy: %w", err)
	}
	return len(rows), nil
}
