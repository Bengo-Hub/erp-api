package workforce

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/ent/successionplan"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// How soon a candidate could take over.
const (
	ReadyNow      = "now"
	ReadyOneYear  = "one_year"
	ReadyTwoYears = "two_years"
)

// Candidate is somebody who could take over a key job.
type Candidate struct {
	Person    employees.Person `json:"person"`
	Readiness string           `json:"readiness"`
	Note      string           `json:"note,omitempty"`
	// Left marks somebody who is no longer on staff.
	Left bool `json:"left"`
}

// KeyJob is a job the company cannot leave empty.
type KeyJob struct {
	ID         uuid.UUID         `json:"id"`
	JobTitle   Ref               `json:"job_title"`
	Department *Ref              `json:"department,omitempty"`
	Incumbent  *employees.Person `json:"incumbent,omitempty"`
	// LeavingOn is the incumbent's last working day when an exit runs or has ended.
	LeavingOn  string      `json:"leaving_on,omitempty"`
	Risk       string      `json:"risk"`
	Impact     string      `json:"impact"`
	Priority   int         `json:"priority"` // 1 to 9: risk times impact
	Candidates []Candidate `json:"candidates"`
	// Covered: somebody still on staff could take over now.
	Covered  bool   `json:"covered"`
	Note     string `json:"note,omitempty"`
	ReviewOn string `json:"review_on,omitempty"`
}

func weight(level string) int {
	return map[string]int{"low": 1, "medium": 2, "high": 3}[level]
}

// Succession lists the key jobs, the most pressing first.
func (s *Service) Succession(ctx context.Context, tenantID uuid.UUID) ([]KeyJob, error) {
	rows, err := s.orm.SuccessionPlan.Query().Where(successionplan.TenantID(tenantID)).
		Order(ent.Asc(successionplan.FieldCreatedAt)).Limit(1000).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("workforce: succession: %w", err)
	}
	return s.keyJobs(ctx, tenantID, rows)
}

func (s *Service) keyJobs(ctx context.Context, tenantID uuid.UUID, rows []*ent.SuccessionPlan) ([]KeyJob, error) {
	out := make([]KeyJob, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	titles, depts, staff, inJob := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}, map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, p := range rows {
		titles[p.JobTitleID] = true
		if p.DepartmentID != nil {
			depts[*p.DepartmentID] = true
		}
		if p.IncumbentID != nil {
			staff[*p.IncumbentID], inJob[*p.IncumbentID] = true, true
		}
		for _, c := range p.Candidates {
			staff[c.EmployeeID] = true
		}
	}
	people, err := s.emp.People(ctx, tenantID, ids(staff)...)
	if err != nil {
		return nil, err
	}
	leaving := map[uuid.UUID]time.Time{}
	if len(inJob) > 0 {
		exits, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeIDIn(ids(inJob)...),
			employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed)).
			Order(ent.Asc(employeeexit.FieldLastWorkingDay)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("workforce: exits: %w", err)
		}
		for _, x := range exits {
			leaving[x.EmployeeID] = x.LastWorkingDay
		}
	}
	titleNames, deptNames := s.emp.JobTitles(ctx, tenantID, ids(titles)), s.emp.Departments(ctx, tenantID, ids(depts))
	for _, p := range rows {
		k := KeyJob{ID: p.ID, JobTitle: Ref{p.JobTitleID, titleNames[p.JobTitleID]}, Department: ref(p.DepartmentID, deptNames),
			Risk: string(p.Risk), Impact: string(p.Impact), Priority: weight(string(p.Risk)) * weight(string(p.Impact)),
			Candidates: make([]Candidate, 0, len(p.Candidates)), Note: p.Note}
		if p.ReviewOn != nil {
			k.ReviewOn = p.ReviewOn.Format(isoDay)
		}
		if p.IncumbentID != nil {
			if who, ok := people[*p.IncumbentID]; ok {
				k.Incumbent = &who
				if day, ok := leaving[who.ID]; ok {
					k.LeavingOn = day.Format(isoDay)
				}
			}
		}
		for _, c := range p.Candidates {
			who, ok := people[c.EmployeeID]
			if !ok {
				continue
			}
			k.Candidates = append(k.Candidates, Candidate{Person: who, Readiness: c.Readiness, Note: c.Note, Left: who.Terminated})
			k.Covered = k.Covered || (c.Readiness == ReadyNow && !who.Terminated)
		}
		out = append(out, k)
	}
	slices.SortStableFunc(out, func(a, b KeyJob) int { return b.Priority - a.Priority })
	return out, nil
}

const isoDay = "2006-01-02"

// KeyJobInput is a key job as HR enters it.
type KeyJobInput struct {
	JobTitleID   uuid.UUID                    `json:"job_title_id"`
	DepartmentID *uuid.UUID                   `json:"department_id"`
	IncumbentID  *uuid.UUID                   `json:"incumbent_id"`
	Risk         string                       `json:"risk"`
	Impact       string                       `json:"impact"`
	Candidates   []schema.SuccessionCandidate `json:"candidates"`
	Note         string                       `json:"note"`
	ReviewOn     string                       `json:"review_on"`
}

func (s *Service) checkKeyJob(ctx context.Context, tenantID uuid.UUID, in *KeyJobInput) (*time.Time, error) {
	if weight(in.Risk) == 0 || weight(in.Impact) == 0 {
		return nil, refuse.Because("choose low, medium or high for the risk and the impact")
	}
	if in.Note = strings.TrimSpace(in.Note); len(in.Note) > 4000 {
		return nil, refuse.Because("the note is longer than 4000 characters")
	}
	if len(in.Candidates) > 20 {
		return nil, refuse.Because("name at most 20 candidates")
	}
	var review *time.Time
	if in.ReviewOn != "" {
		d, err := time.Parse(isoDay, in.ReviewOn)
		if err != nil {
			return nil, refuse.Because("the review date must be YYYY-MM-DD")
		}
		review = &d
	}
	named := map[uuid.UUID]bool{}
	if in.IncumbentID != nil {
		named[*in.IncumbentID] = true
	}
	for i, c := range in.Candidates {
		if !slices.Contains([]string{ReadyNow, ReadyOneYear, ReadyTwoYears}, c.Readiness) {
			return nil, refuse.Because("choose when each candidate would be ready")
		}
		if named[c.EmployeeID] {
			return nil, refuse.Because("each person can be named once")
		}
		if in.Candidates[i].Note = strings.TrimSpace(c.Note); len(c.Note) > 1000 {
			return nil, refuse.Because("a candidate's note is longer than 1000 characters")
		}
		named[c.EmployeeID] = true
	}
	people, err := s.emp.People(ctx, tenantID, ids(named)...)
	if err != nil {
		return nil, err
	}
	if len(people) != len(named) {
		return nil, refuse.Because("choose people from your staff list")
	}
	return review, s.checkJob(ctx, tenantID, in.JobTitleID, in.DepartmentID, nil)
}

// AddKeyJob names a key job.
func (s *Service) AddKeyJob(ctx context.Context, tenantID uuid.UUID, in KeyJobInput) (*KeyJob, error) {
	review, err := s.checkKeyJob(ctx, tenantID, &in)
	if err != nil {
		return nil, err
	}
	p, err := s.orm.SuccessionPlan.Create().SetTenantID(tenantID).SetJobTitleID(in.JobTitleID).SetNillableDepartmentID(in.DepartmentID).
		SetNillableIncumbentID(in.IncumbentID).SetRisk(successionplan.Risk(in.Risk)).SetImpact(successionplan.Impact(in.Impact)).
		SetCandidates(in.Candidates).SetNote(in.Note).SetNillableReviewOn(review).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("workforce: key job: %w", err)
	}
	return s.keyJob(ctx, p)
}

func (s *Service) keyJob(ctx context.Context, p *ent.SuccessionPlan) (*KeyJob, error) {
	views, err := s.keyJobs(ctx, p.TenantID, []*ent.SuccessionPlan{p})
	if err != nil {
		return nil, err
	}
	return &views[0], nil
}

// UpdateKeyJob replaces what is written about a key job.
func (s *Service) UpdateKeyJob(ctx context.Context, tenantID, id uuid.UUID, in KeyJobInput) (*KeyJob, error) {
	p, err := s.orm.SuccessionPlan.Query().Where(successionplan.TenantID(tenantID), successionplan.ID(id)).Only(ctx)
	if err != nil {
		return nil, err
	}
	review, err := s.checkKeyJob(ctx, tenantID, &in)
	if err != nil {
		return nil, err
	}
	u := p.Update().SetJobTitleID(in.JobTitleID).SetRisk(successionplan.Risk(in.Risk)).SetImpact(successionplan.Impact(in.Impact)).
		SetCandidates(in.Candidates).SetNote(in.Note)
	if in.DepartmentID == nil {
		u = u.ClearDepartmentID()
	} else {
		u = u.SetDepartmentID(*in.DepartmentID)
	}
	if in.IncumbentID == nil {
		u = u.ClearIncumbentID()
	} else {
		u = u.SetIncumbentID(*in.IncumbentID)
	}
	if review == nil {
		u = u.ClearReviewOn()
	} else {
		u = u.SetReviewOn(*review)
	}
	if p, err = u.Save(ctx); err != nil {
		return nil, fmt.Errorf("workforce: key job: %w", err)
	}
	return s.keyJob(ctx, p)
}

// RemoveKeyJob takes a key job off the list.
func (s *Service) RemoveKeyJob(ctx context.Context, tenantID, id uuid.UUID) error {
	n, err := s.orm.SuccessionPlan.Delete().Where(successionplan.TenantID(tenantID), successionplan.ID(id)).Exec(ctx)
	if err != nil {
		return fmt.Errorf("workforce: key job: %w", err)
	}
	if n == 0 {
		return &ent.NotFoundError{}
	}
	return nil
}
