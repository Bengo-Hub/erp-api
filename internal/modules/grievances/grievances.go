// Package grievances runs the complaints staff raise about pay, work, a colleague or a manager
// (Employment Act s.12). Who may read one is decided here and nowhere else: the person who raised it
// sees their own words and the steps shared with them, the handler and HR see everything, and the
// person it is about never sees it, whatever permissions they hold.
package grievances

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/grievance"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Steps of a grievance's history.
const (
	stepRaised   = "raised"
	stepAssigned = "assigned"
	stepNote     = "note"
	stepReply    = "reply"
	stepOutcome  = "outcome"
	stepAppeal   = "appeal"
	stepStatus   = "status"
)

const (
	isoDay      = "2006-01-02"
	maxSubject  = 200
	maxText     = 8000
	maxLogSteps = 300
)

// Numbers gives a grievance its reference.
type Numbers interface {
	GenerateNumber(ctx context.Context, tenantID uuid.UUID, docType string) (string, error)
}

// Holders lists the auth users who hold a permission.
type Holders interface {
	Holders(ctx context.Context, tenantID uuid.UUID, code string) ([]string, error)
}

// Zoner tells a company's time zone.
type Zoner interface {
	TenantZone(ctx context.Context, tenantID uuid.UUID) *time.Location
}

// Service runs grievances. Every query is tenant-scoped.
type Service struct {
	orm     *ent.Client
	system  uuid.UUID
	emp     *employees.Service
	numbers Numbers
	holders Holders // optional
	zones   Zoner
	notify  *events.Notifications // optional
	manage  string                // permission of the people told about a new grievance
}

// Deps are the parts a grievance works with.
type Deps struct {
	Employees *employees.Service
	Numbers   Numbers
	Holders   Holders
	Zones     Zoner
	Notify    *events.Notifications
	// ManagePermission is held by the people who are told that a grievance came in.
	ManagePermission string
}

// NewService builds the service. system is the tenant that holds the platform's settings.
func NewService(orm *ent.Client, system uuid.UUID, d Deps) *Service {
	return &Service{orm: orm, system: system, emp: d.Employees, numbers: d.Numbers, holders: d.Holders,
		zones: d.Zones, notify: d.Notify, manage: d.ManagePermission}
}

// Reader is the person asking: their own staff record, if they have one, and what HR allows them.
type Reader struct {
	Employee uuid.UUID // uuid.Nil: no staff record
	User     *uuid.UUID
	HR       bool // may read every grievance that is not about them
}

// place is what a reader is to one grievance.
type place int

const (
	outsider place = iota
	raiser
	handler
	hr
)

// placeOf decides a reader's place. The person named comes first: no permission opens a complaint
// about oneself. The person who raised it comes before HR, so nobody works on their own complaint.
func placeOf(g *ent.Grievance, r Reader) place {
	is := func(id *uuid.UUID) bool { return id != nil && r.Employee != uuid.Nil && *id == r.Employee }
	switch {
	case is(g.AboutEmployeeID):
		return outsider
	case is(g.RaisedBy):
		return raiser
	case is(g.HandlerEmployeeID):
		return handler
	case r.HR:
		return hr
	}
	return outsider
}

// notConcerning leaves out grievances the reader raised or is named in, as placeOf does for one row.
func notConcerning(r Reader) []predicate.Grievance {
	if r.Employee == uuid.Nil {
		return nil
	}
	return []predicate.Grievance{
		grievance.Or(grievance.AboutEmployeeIDIsNil(), grievance.AboutEmployeeIDNEQ(r.Employee)),
		grievance.Or(grievance.RaisedByIsNil(), grievance.RaisedByNEQ(r.Employee)),
	}
}

// View is a grievance as a list shows it.
type View struct {
	ID        uuid.UUID         `json:"id"`
	Reference string            `json:"reference"`
	Category  string            `json:"category"`
	Subject   string            `json:"subject"`
	Status    string            `json:"status"`
	Anonymous bool              `json:"anonymous"`
	RaisedBy  *employees.Person `json:"raised_by,omitempty"`
	About     *employees.Person `json:"about,omitempty"`
	Handler   *employees.Person `json:"handler,omitempty"`
	// DueDate is YYYY-MM-DD.
	DueDate    string     `json:"due_date,omitempty"`
	Overdue    bool       `json:"overdue"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Step is one entry of the history.
type Step struct {
	At     time.Time `json:"at"`
	By     string    `json:"by,omitempty"`
	Kind   string    `json:"kind"`
	Text   string    `json:"text,omitempty"`
	Shared bool      `json:"shared"`
}

// Detail is one grievance with its history.
type Detail struct {
	View
	Details        string     `json:"details,omitempty"`
	Outcome        string     `json:"outcome,omitempty"`
	DisciplinaryID *uuid.UUID `json:"disciplinary_id,omitempty"`
	Log            []Step     `json:"log"`
	// Mine is set when the reader raised it.
	Mine bool `json:"mine"`
}

func (s *Service) today(ctx context.Context, tenantID uuid.UUID) time.Time {
	now := time.Now().In(s.zones.TenantZone(ctx, tenantID))
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

// waits lists the states in which somebody owes an answer.
var waits = []grievance.Status{grievance.StatusNew, grievance.StatusInReview, grievance.StatusAppealed}

func (s *Service) views(ctx context.Context, tenantID uuid.UUID, rows []*ent.Grievance) ([]View, error) {
	out := make([]View, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	var ids []uuid.UUID
	for _, g := range rows {
		for _, id := range []*uuid.UUID{g.RaisedBy, g.AboutEmployeeID, g.HandlerEmployeeID} {
			if id != nil {
				ids = append(ids, *id)
			}
		}
	}
	people, err := s.emp.People(ctx, tenantID, ids...)
	if err != nil {
		return nil, err
	}
	person := func(id *uuid.UUID) *employees.Person {
		if id == nil {
			return nil
		}
		if p, ok := people[*id]; ok {
			return &p
		}
		return nil
	}
	today := s.today(ctx, tenantID)
	for _, g := range rows {
		v := View{ID: g.ID, Reference: g.Reference, Category: g.Category, Subject: g.Subject, Status: string(g.Status),
			Anonymous: g.Anonymous, RaisedBy: person(g.RaisedBy), About: person(g.AboutEmployeeID),
			Handler: person(g.HandlerEmployeeID), ResolvedAt: g.ResolvedAt, CreatedAt: g.CreatedAt}
		if g.DueDate != nil {
			v.DueDate = g.DueDate.Format(isoDay)
			v.Overdue = slices.Contains(waits, g.Status) && g.DueDate.Before(today)
		}
		out = append(out, v)
	}
	return out, nil
}

// Filter narrows a list of grievances.
type Filter struct {
	Status string // a state, or "waiting" for those that need an answer
	Search string
}

func (f Filter) apply(q *ent.GrievanceQuery) (*ent.GrievanceQuery, error) {
	switch st := grievance.Status(f.Status); {
	case f.Status == "":
	case f.Status == "waiting":
		q = q.Where(grievance.StatusIn(waits...))
	case grievance.StatusValidator(st) != nil:
		return nil, refuse.Because("unknown status %q", f.Status)
	default:
		q = q.Where(grievance.StatusEQ(st))
	}
	if words := strings.TrimSpace(f.Search); words != "" {
		q = q.Where(grievance.Or(grievance.ReferenceContainsFold(words), grievance.SubjectContainsFold(words), grievance.CategoryContainsFold(words)))
	}
	return q, nil
}

func (s *Service) page(ctx context.Context, tenantID uuid.UUID, q *ent.GrievanceQuery, f Filter, limit, offset int) ([]View, int, error) {
	q, err := f.apply(q.Where(grievance.TenantID(tenantID)))
	if err != nil {
		return nil, 0, err
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("grievances: count: %w", err)
	}
	rows, err := q.Order(ent.Desc(grievance.FieldCreatedAt)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("grievances: list: %w", err)
	}
	views, err := s.views(ctx, tenantID, rows)
	return views, total, err
}

// List returns the grievances HR works on, without those the reader raised or is named in.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, r Reader, f Filter, limit, offset int) ([]View, int, error) {
	return s.page(ctx, tenantID, s.orm.Grievance.Query().Where(notConcerning(r)...), f, limit, offset)
}

// Raised returns the grievances a member of staff raised under their own name.
func (s *Service) Raised(ctx context.Context, tenantID, employeeID uuid.UUID, limit, offset int) ([]View, int, error) {
	return s.page(ctx, tenantID, s.orm.Grievance.Query().Where(grievance.RaisedBy(employeeID)), Filter{}, limit, offset)
}

// Assigned returns the grievances a member of staff was asked to look into.
func (s *Service) Assigned(ctx context.Context, tenantID uuid.UUID, r Reader, limit, offset int) ([]View, int, error) {
	q := s.orm.Grievance.Query().Where(grievance.HandlerEmployeeID(r.Employee)).Where(notConcerning(r)...)
	return s.page(ctx, tenantID, q, Filter{}, limit, offset)
}

// Counts is how many grievances wait for HR.
type Counts struct {
	New     int `json:"new"`
	Waiting int `json:"waiting"`
	Overdue int `json:"overdue"`
}

// Summary counts the grievances that wait for an answer.
func (s *Service) Summary(ctx context.Context, tenantID uuid.UUID, r Reader) (Counts, error) {
	var out Counts
	base := func() *ent.GrievanceQuery {
		return s.orm.Grievance.Query().Where(grievance.TenantID(tenantID)).Where(notConcerning(r)...)
	}
	for _, c := range []struct {
		into  *int
		query *ent.GrievanceQuery
	}{
		{&out.New, base().Where(grievance.StatusEQ(grievance.StatusNew))},
		{&out.Waiting, base().Where(grievance.StatusIn(waits...))},
		{&out.Overdue, base().Where(grievance.StatusIn(waits...), grievance.DueDateLT(s.today(ctx, tenantID)))},
	} {
		n, err := c.query.Count(ctx)
		if err != nil {
			return out, fmt.Errorf("grievances: summary: %w", err)
		}
		*c.into = n
	}
	return out, nil
}

// open loads a grievance for a reader. Somebody with no place in it gets the same answer as for one
// that does not exist.
func (s *Service) open(ctx context.Context, tenantID, id uuid.UUID, r Reader) (*ent.Grievance, place, error) {
	g, err := s.orm.Grievance.Query().Where(grievance.TenantID(tenantID), grievance.ID(id)).Only(ctx)
	if err != nil {
		return nil, outsider, err
	}
	p := placeOf(g, r)
	if p == outsider {
		return nil, outsider, &ent.NotFoundError{}
	}
	return g, p, nil
}

// Get returns one grievance as the reader may see it.
func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID, r Reader) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	return s.detail(ctx, g, p)
}

func (s *Service) detail(ctx context.Context, g *ent.Grievance, p place) (*Detail, error) {
	views, err := s.views(ctx, g.TenantID, []*ent.Grievance{g})
	if err != nil {
		return nil, err
	}
	names, err := s.emp.NamesByUser(ctx, g.TenantID, loggedUsers(g.Log)...)
	if err != nil {
		return nil, err
	}
	d := &Detail{View: views[0], Details: g.Details, Outcome: g.Outcome, DisciplinaryID: g.DisciplinaryID, Log: []Step{}, Mine: p == raiser}
	for _, e := range g.Log {
		if p == raiser && !e.Shared {
			continue
		}
		st := Step{At: e.At, Kind: e.Kind, Text: e.Text, Shared: e.Shared}
		if e.UserID != nil {
			st.By = names[*e.UserID]
		}
		d.Log = append(d.Log, st)
	}
	if p == raiser {
		d.DisciplinaryID = nil // what happens to a colleague stays between them and HR
	}
	return d, nil
}

func loggedUsers(log []schema.GrievanceEvent) []uuid.UUID {
	var out []uuid.UUID
	for _, e := range log {
		if e.UserID != nil && !slices.Contains(out, *e.UserID) {
			out = append(out, *e.UserID)
		}
	}
	return out
}
