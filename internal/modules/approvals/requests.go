package approvals

import (
	"context"
	"fmt"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalstepaction"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/predicate"
)

// Viewer is the person who reads the list. Decides means the permission to decide any request.
type Viewer struct {
	User    uuid.UUID
	Decides bool
}

// RequestFilter narrows the list. Mine keeps what waits for the viewer.
type RequestFilter struct {
	Module string
	Status string
	Mine   bool
	ID     *uuid.UUID
}

// StepView is one step of a request with the names a screen shows.
type StepView struct {
	Sequence  int        `json:"sequence"`
	Name      string     `json:"name"`
	Approver  string     `json:"approver"` // the person named, "" when anybody with the role may decide
	Role      string     `json:"approver_role,omitempty"`
	Status    string     `json:"status"`
	DecidedBy string     `json:"decided_by"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	Comment   string     `json:"comment"`
}

// RequestView is a request with names instead of ids. Page is where the thing to approve is looked at.
type RequestView struct {
	ID          uuid.UUID  `json:"id"`
	Module      string     `json:"module"`
	ObjectID    uuid.UUID  `json:"object_id"`
	Reference   string     `json:"object_reference"`
	Status      string     `json:"status"`
	SubmittedBy string     `json:"submitted_by"`
	Employee    string     `json:"employee"`
	WaitingFor  string     `json:"waiting_for"`
	CanDecide   bool       `json:"can_decide"`
	Page        string     `json:"page,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	Steps       []StepView `json:"steps"`
}

// PageOf finds the ERP page that shows what a request is about.
type PageOf func(req *ent.ApprovalRequest) string

// RegisterPage sets the page of a module's requests.
func (s *Service) RegisterPage(module string, p PageOf) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	if s.hooks.p == nil {
		s.hooks.p = map[string]PageOf{}
	}
	s.hooks.p[module] = p
}

func (s *Service) pageOf(req *ent.ApprovalRequest) string {
	s.hooks.mu.RLock()
	p := s.hooks.p[string(req.Module)]
	s.hooks.mu.RUnlock()
	if p == nil {
		return ""
	}
	return p(req)
}

// waitsFor keeps the pending requests whose current step names the employee or, for somebody who may
// decide any request, names nobody.
func waitsFor(own *uuid.UUID, decides bool) predicate.ApprovalRequest {
	return func(sel *entsql.Selector) {
		t := entsql.Table(approvalstepaction.Table)
		who := []*entsql.Predicate{}
		if own != nil {
			who = append(who, entsql.EQ(t.C(approvalstepaction.FieldApproverEmployeeID), *own))
		}
		if decides {
			who = append(who, entsql.IsNull(t.C(approvalstepaction.FieldApproverEmployeeID)))
		}
		if len(who) == 0 {
			sel.Where(entsql.False())
			return
		}
		sel.Where(entsql.And(
			entsql.EQ(sel.C(approvalrequest.FieldStatus), string(approvalrequest.StatusPending)),
			entsql.Exists(entsql.Select(t.C(approvalstepaction.FieldID)).From(t).Where(entsql.And(
				entsql.ColumnsEQ(t.C(approvalstepaction.FieldRequestID), sel.C(approvalrequest.FieldID)),
				entsql.ColumnsEQ(t.C(approvalstepaction.FieldSequence), sel.C(approvalrequest.FieldCurrentSequence)),
				entsql.Or(who...),
			))),
		))
	}
}

// ListRequests returns a page of the company's approval requests, newest first.
func (s *Service) ListRequests(ctx context.Context, tenantID uuid.UUID, v Viewer, f RequestFilter, limit, offset int) ([]RequestView, int, error) {
	own, err := s.employeeOf(ctx, tenantID, v.User)
	if err != nil {
		return nil, 0, err
	}
	q := s.orm.ApprovalRequest.Query().Where(approvalrequest.TenantID(tenantID))
	if f.Module != "" {
		q = q.Where(approvalrequest.ModuleEQ(approvalrequest.Module(f.Module)))
	}
	if f.Status != "" {
		q = q.Where(approvalrequest.StatusEQ(approvalrequest.Status(f.Status)))
	}
	if f.ID != nil {
		q = q.Where(approvalrequest.ID(*f.ID))
	}
	if f.Mine {
		q = q.Where(waitsFor(own, v.Decides))
		if own != nil {
			q = q.Where(approvalrequest.Or(approvalrequest.RequesterEmployeeIDIsNil(), approvalrequest.RequesterEmployeeIDNEQ(*own)))
		}
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("approvals: count requests: %w", err)
	}
	rows, err := q.WithActions(func(aq *ent.ApprovalStepActionQuery) {
		aq.Order(ent.Asc(approvalstepaction.FieldSequence))
	}).Order(ent.Desc(approvalrequest.FieldCreatedAt), ent.Asc(approvalrequest.FieldID)).Limit(limit).Offset(offset).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("approvals: list requests: %w", err)
	}
	people, logins, err := s.namesIn(ctx, tenantID, rows)
	if err != nil {
		return nil, 0, err
	}
	out := make([]RequestView, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.requestView(r, own, v.Decides, people, logins))
	}
	return out, total, nil
}

func (s *Service) requestView(r *ent.ApprovalRequest, own *uuid.UUID, decides bool, people, logins map[uuid.UUID]string) RequestView {
	out := RequestView{ID: r.ID, Module: string(r.Module), ObjectID: r.ObjectID, Reference: r.ObjectReference, Status: string(r.Status),
		SubmittedBy: nameOf(logins, r.SubmittedBy), Employee: nameOf(people, r.RequesterEmployeeID), Page: s.pageOf(r),
		CreatedAt: r.CreatedAt, DecidedAt: r.DecidedAt, Steps: []StepView{}}
	for _, a := range r.Edges.Actions {
		out.Steps = append(out.Steps, StepView{Sequence: a.Sequence, Name: a.Name, Approver: nameOf(people, a.ApproverEmployeeID),
			Role: a.ApproverRole, Status: string(a.Status), DecidedBy: nameOf(logins, a.ActedBy), DecidedAt: a.ActedAt, Comment: a.Comment})
		if r.Status != approvalrequest.StatusPending || a.Sequence != r.CurrentSequence {
			continue
		}
		out.WaitingFor = nameOf(people, a.ApproverEmployeeID)
		if own != nil && r.RequesterEmployeeID != nil && *own == *r.RequesterEmployeeID {
			continue // nobody decides a request about themselves
		}
		isNamed := a.ApproverEmployeeID != nil && own != nil && *own == *a.ApproverEmployeeID
		// Payroll is the module only the person named may approve (OnlyNamedApprover).
		out.CanDecide = isNamed || decides && (a.ApproverEmployeeID == nil || r.Module != approvalrequest.ModulePayroll)
	}
	return out
}

// namesIn looks up the employees and the logins of a page of requests, one query each.
func (s *Service) namesIn(ctx context.Context, tenantID uuid.UUID, rows []*ent.ApprovalRequest) (people, logins map[uuid.UUID]string, err error) {
	var emps, users []uuid.UUID
	add := func(to *[]uuid.UUID, id *uuid.UUID) {
		if id != nil {
			*to = append(*to, *id)
		}
	}
	for _, r := range rows {
		add(&emps, r.RequesterEmployeeID)
		add(&users, r.SubmittedBy)
		for _, a := range r.Edges.Actions {
			add(&emps, a.ApproverEmployeeID)
			add(&users, a.ActedBy)
		}
	}
	people, logins = map[uuid.UUID]string{}, map[uuid.UUID]string{}
	if len(emps) > 0 {
		found, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(emps...)).
			Select(employee.FieldID, employee.FieldFirstName, employee.FieldLastName).All(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("approvals: names: %w", err)
		}
		for _, e := range found {
			people[e.ID] = fullName(e.FirstName, e.LastName)
		}
	}
	if len(users) > 0 {
		found, err := s.orm.CustomUser.Query().Where(customuser.IDIn(users...)).
			Select(customuser.FieldID, customuser.FieldFirstName, customuser.FieldLastName).All(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("approvals: names: %w", err)
		}
		for _, u := range found {
			logins[u.ID] = fullName(u.FirstName, u.LastName)
		}
	}
	return people, logins, nil
}

func nameOf(names map[uuid.UUID]string, id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return names[*id]
}

func fullName(first, last string) string { return strings.TrimSpace(first + " " + last) }
