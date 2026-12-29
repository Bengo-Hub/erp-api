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
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs/sequence"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Input is a new grievance.
type Input struct {
	Category string
	Subject  string
	Details  string
	About    *uuid.UUID
	// Anonymous keeps no trace of who raised it. The person gets the reference and nothing else, so
	// they cannot follow it here.
	Anonymous bool
}

func text(what, raw string, required bool, longest int) (string, error) {
	t := strings.TrimSpace(raw)
	if t == "" && required {
		return "", refuse.Because("%s is required", what)
	}
	if len([]rune(t)) > longest {
		return "", refuse.Because("%s is longer than %d characters", what, longest)
	}
	return t, nil
}

// Raise records a grievance of a member of staff.
func (s *Service) Raise(ctx context.Context, tenantID, employeeID uuid.UUID, in Input, by *uuid.UUID) (*Detail, error) {
	subject, err := text("the subject", in.Subject, true, maxSubject)
	if err != nil {
		return nil, err
	}
	details, err := text("the description", in.Details, true, maxText)
	if err != nil {
		return nil, err
	}
	st, err := s.Settings(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("grievances: settings: %w", err)
	}
	category := strings.TrimSpace(in.Category)
	if !slices.Contains(st.Value.Categories, category) {
		return nil, refuse.Because("choose what the grievance is about from the list")
	}
	if in.About != nil {
		if *in.About == employeeID {
			return nil, refuse.Because("you cannot name yourself")
		}
		people, err := s.emp.People(ctx, tenantID, *in.About)
		if err != nil {
			return nil, err
		}
		if _, ok := people[*in.About]; !ok {
			return nil, refuse.Because("the person named is not on your company's staff list")
		}
	}
	ref, err := s.numbers.GenerateNumber(ctx, tenantID, sequence.DocTypeGrievance)
	if err != nil {
		return nil, fmt.Errorf("grievances: reference: %w", err)
	}
	c := s.orm.Grievance.Create().SetTenantID(tenantID).SetReference(ref).SetCategory(category).SetSubject(subject).
		SetDetails(details).SetNillableAboutEmployeeID(in.About).SetAnonymous(in.Anonymous).
		SetDueDate(s.today(ctx, tenantID).AddDate(0, 0, st.Value.AnswerDays))
	first := schema.GrievanceEvent{At: time.Now().UTC(), Kind: stepRaised, Shared: true}
	if !in.Anonymous {
		c = c.SetRaisedBy(employeeID)
		first.UserID = by
	}
	g, err := c.SetLog([]schema.GrievanceEvent{first}).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("grievances: raise: %w", err)
	}
	s.tellHR(ctx, g, "A new grievance waits for HR: "+ref+".")
	return s.detail(ctx, g, raiser)
}

// change applies one step to a grievance: its state may only move from one of the states given, and
// the history grows by the steps. The update date in the condition makes two people working at the
// same time not lose each other's step.
func (s *Service) change(ctx context.Context, g *ent.Grievance, set func(*ent.GrievanceUpdate), steps ...schema.GrievanceEvent) error {
	if len(g.Log)+len(steps) > maxLogSteps {
		return refuse.Because("this grievance has too many steps; close it and open a new one")
	}
	u := s.orm.Grievance.Update().Where(grievance.ID(g.ID), grievance.StatusEQ(g.Status), grievance.UpdatedAtEQ(g.UpdatedAt)).
		SetLog(append(slices.Clone(g.Log), steps...))
	if set != nil {
		set(u)
	}
	n, err := u.Save(ctx)
	if err != nil {
		return fmt.Errorf("grievances: update: %w", err)
	}
	if n == 0 {
		return refuse.Because("somebody else just changed this grievance; reload it and try again")
	}
	return nil
}

// after shows a grievance once a step is done, to the person who did it in the place they had. A
// handler who gave it to somebody else still sees that it worked.
func (s *Service) after(ctx context.Context, id uuid.UUID, p place) (*Detail, error) {
	g, err := s.orm.Grievance.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("grievances: reload: %w", err)
	}
	return s.detail(ctx, g, p)
}

func step(kind, words string, by *uuid.UUID, shared bool) schema.GrievanceEvent {
	return schema.GrievanceEvent{At: time.Now().UTC(), UserID: by, Kind: kind, Text: words, Shared: shared}
}

func finished(g *ent.Grievance) bool {
	return g.Status == grievance.StatusClosed || g.Status == grievance.StatusWithdrawn
}

// Assignment names who looks into a grievance and by when.
type Assignment struct {
	Handler uuid.UUID
	Due     *time.Time
}

// Assign gives a grievance to somebody who is neither named in it nor raised it.
func (s *Service) Assign(ctx context.Context, tenantID, id uuid.UUID, r Reader, in Assignment) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if p != hr && p != handler {
		return nil, refuse.Because("only HR can assign a grievance")
	}
	if finished(g) || g.Status == grievance.StatusResolved {
		return nil, refuse.Because("this grievance is already answered")
	}
	people, err := s.emp.People(ctx, tenantID, in.Handler)
	if err != nil {
		return nil, err
	}
	who, ok := people[in.Handler]
	switch {
	case !ok || who.Terminated:
		return nil, refuse.Because("choose somebody who is on staff")
	case g.AboutEmployeeID != nil && *g.AboutEmployeeID == who.ID:
		return nil, refuse.Because("%s is named in this grievance and cannot look into it", who.Name)
	case g.RaisedBy != nil && *g.RaisedBy == who.ID:
		return nil, refuse.Because("%s raised this grievance and cannot look into it", who.Name)
	}
	words := who.Name
	if in.Due != nil {
		words += ", answer by " + in.Due.Format("2 January 2006")
	}
	err = s.change(ctx, g, func(u *ent.GrievanceUpdate) {
		u.SetHandlerEmployeeID(who.ID)
		if in.Due != nil {
			u.SetDueDate(*in.Due)
		}
		if g.Status == grievance.StatusNew {
			u.SetStatus(grievance.StatusInReview)
		}
	}, step(stepAssigned, words, r.User, true))
	if err != nil {
		return nil, err
	}
	if g.HandlerEmployeeID == nil || *g.HandlerEmployeeID != who.ID {
		s.tell(ctx, g, who.UserID, "You were asked to look into grievance "+g.Reference+".")
	}
	s.tellRaiser(ctx, g, "Your grievance "+g.Reference+" is being looked into.")
	return s.after(ctx, g.ID, p)
}

// Note adds a note to the history. HR and the handler choose whether the person who raised it can
// read it; what that person writes is always a reply to HR.
func (s *Service) Note(ctx context.Context, tenantID, id uuid.UUID, r Reader, words string, shared bool) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if finished(g) {
		return nil, refuse.Because("this grievance is closed")
	}
	if words, err = text("the note", words, true, maxText); err != nil {
		return nil, err
	}
	kind := stepNote
	if p == raiser {
		kind, shared = stepReply, true
	}
	if err := s.change(ctx, g, nil, step(kind, words, r.User, shared)); err != nil {
		return nil, err
	}
	switch {
	case p == raiser:
		s.tellWorker(ctx, g, "There is a reply on grievance "+g.Reference+".")
	case shared:
		s.tellRaiser(ctx, g, "HR wrote to you about your grievance "+g.Reference+".")
	}
	return s.after(ctx, g.ID, p)
}

// Resolve gives the answer. The person who raised it can appeal until HR closes it.
func (s *Service) Resolve(ctx context.Context, tenantID, id uuid.UUID, r Reader, outcome string) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if p == raiser {
		return nil, refuse.Because("somebody else has to answer your grievance")
	}
	if !slices.Contains(waits, g.Status) {
		return nil, refuse.Because("this grievance is already answered")
	}
	if outcome, err = text("the answer", outcome, true, maxText); err != nil {
		return nil, err
	}
	if err := s.change(ctx, g, func(u *ent.GrievanceUpdate) {
		u.SetStatus(grievance.StatusResolved).SetOutcome(outcome).SetResolvedAt(time.Now().UTC())
	}, step(stepOutcome, outcome, r.User, true)); err != nil {
		return nil, err
	}
	s.tellRaiser(ctx, g, "Your grievance "+g.Reference+" has an answer.")
	return s.after(ctx, g.ID, p)
}

// Close ends an answered grievance.
func (s *Service) Close(ctx context.Context, tenantID, id uuid.UUID, r Reader) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if p != hr && p != handler {
		return nil, refuse.Because("only HR can close a grievance")
	}
	if g.Status != grievance.StatusResolved {
		return nil, refuse.Because("write the answer before you close the grievance")
	}
	if err := s.change(ctx, g, func(u *ent.GrievanceUpdate) { u.SetStatus(grievance.StatusClosed) },
		step(stepStatus, "Closed", r.User, true)); err != nil {
		return nil, err
	}
	return s.after(ctx, g.ID, p)
}

// Appeal is the raiser's answer to an outcome they do not accept. Somebody else should hear it, so
// the handler is taken off and HR assigns it again.
func (s *Service) Appeal(ctx context.Context, tenantID, id uuid.UUID, r Reader, reason string) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if p != raiser {
		return nil, refuse.Because("only the person who raised it can appeal")
	}
	if g.Status != grievance.StatusResolved {
		return nil, refuse.Because("you can appeal once there is an answer and before HR closes the grievance")
	}
	if reason, err = text("the reason of your appeal", reason, true, maxText); err != nil {
		return nil, err
	}
	st, err := s.Settings(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("grievances: settings: %w", err)
	}
	if err := s.change(ctx, g, func(u *ent.GrievanceUpdate) {
		u.SetStatus(grievance.StatusAppealed).ClearHandlerEmployeeID().ClearResolvedAt().
			SetDueDate(s.today(ctx, tenantID).AddDate(0, 0, st.Value.AnswerDays))
	}, step(stepAppeal, reason, r.User, true)); err != nil {
		return nil, err
	}
	s.tellHR(ctx, g, "Grievance "+g.Reference+" was appealed. Give it to somebody who did not answer it before.")
	return s.after(ctx, g.ID, p)
}

// Withdraw takes a grievance back.
func (s *Service) Withdraw(ctx context.Context, tenantID, id uuid.UUID, r Reader) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if p != raiser {
		return nil, refuse.Because("only the person who raised it can withdraw it")
	}
	if !slices.Contains(waits, g.Status) {
		return nil, refuse.Because("this grievance is already answered")
	}
	if err := s.change(ctx, g, func(u *ent.GrievanceUpdate) { u.SetStatus(grievance.StatusWithdrawn) },
		step(stepStatus, "Withdrawn", r.User, true)); err != nil {
		return nil, err
	}
	s.tellWorker(ctx, g, "Grievance "+g.Reference+" was withdrawn.")
	return s.after(ctx, g.ID, p)
}

// Discipline is the disciplinary record HR opens about the person named.
type Discipline struct {
	Category     string
	Description  string
	IncidentDate *time.Time
}

// OpenDisciplinary starts a disciplinary record from a grievance. HR writes the description: the
// words of the grievance are not copied, because that record is about somebody else.
func (s *Service) OpenDisciplinary(ctx context.Context, tenantID, id uuid.UUID, r Reader, in Discipline) (*Detail, error) {
	g, p, err := s.open(ctx, tenantID, id, r)
	if err != nil {
		return nil, err
	}
	if p != hr && p != handler {
		return nil, refuse.Because("only HR can open a disciplinary record")
	}
	switch {
	case g.AboutEmployeeID == nil:
		return nil, refuse.Because("this grievance names nobody")
	case g.DisciplinaryID != nil:
		return nil, refuse.Because("a disciplinary record is already open for this grievance")
	}
	if in.Description, err = text("the description", in.Description, true, maxText); err != nil {
		return nil, err
	}
	rec, err := s.emp.CreateDisciplinary(ctx, tenantID, employees.DisciplinaryInput{EmployeeID: *g.AboutEmployeeID,
		Category: strings.TrimSpace(in.Category), Description: in.Description, IncidentDate: in.IncidentDate})
	if err != nil {
		return nil, fmt.Errorf("grievances: disciplinary: %w", err)
	}
	if err := s.change(ctx, g, func(u *ent.GrievanceUpdate) { u.SetDisciplinaryID(rec.ID) },
		step(stepStatus, "Disciplinary record opened", r.User, false)); err != nil {
		if derr := s.emp.DeleteDisciplinary(ctx, tenantID, rec.ID); derr != nil {
			return nil, fmt.Errorf("grievances: disciplinary: undo: %w", derr)
		}
		return nil, err
	}
	return s.after(ctx, g.ID, p)
}

// tell sends an in-app message without any content of the grievance.
func (s *Service) tell(ctx context.Context, g *ent.Grievance, user *uuid.UUID, words string) {
	if user != nil {
		s.send(ctx, g, user.String(), words)
	}
}

func (s *Service) send(ctx context.Context, g *ent.Grievance, user, words string) {
	if s.notify == nil {
		return
	}
	_ = s.notify.RequestNotification(ctx, g.TenantID, g.ID.String(), events.NotificationRequest{
		UserID: user, Title: "Grievance", Message: words, NotificationType: "grievance",
		Channels: []string{"in_app"}, Data: map[string]any{"grievance_id": g.ID.String()},
	})
}

func (s *Service) userOf(ctx context.Context, tenantID uuid.UUID, employeeID *uuid.UUID) *uuid.UUID {
	if employeeID == nil {
		return nil
	}
	people, err := s.emp.People(ctx, tenantID, *employeeID)
	if err != nil {
		return nil
	}
	return people[*employeeID].UserID
}

func (s *Service) tellRaiser(ctx context.Context, g *ent.Grievance, words string) {
	s.tell(ctx, g, s.userOf(ctx, g.TenantID, g.RaisedBy), words)
}

// tellWorker tells the handler, or HR while nobody handles it.
func (s *Service) tellWorker(ctx context.Context, g *ent.Grievance, words string) {
	if u := s.userOf(ctx, g.TenantID, g.HandlerEmployeeID); u != nil {
		s.tell(ctx, g, u, words)
		return
	}
	s.tellHR(ctx, g, words)
}

// tellHR tells everybody who manages grievances, except the person named and the person who raised it.
func (s *Service) tellHR(ctx context.Context, g *ent.Grievance, words string) {
	if s.holders == nil || s.notify == nil {
		return
	}
	users, err := s.holders.Holders(ctx, g.TenantID, s.manage)
	if err != nil {
		return
	}
	skip := map[string]bool{}
	for _, id := range []*uuid.UUID{g.AboutEmployeeID, g.RaisedBy} {
		if u := s.userOf(ctx, g.TenantID, id); u != nil {
			skip[u.String()] = true
		}
	}
	for _, u := range users {
		if !skip[u] {
			s.send(ctx, g, u, words)
		}
	}
}
