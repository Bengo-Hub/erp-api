package exits

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/exitclearance"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// ClearanceView is one point of the clearance list.
type ClearanceView struct {
	ID            uuid.UUID  `json:"id"`
	ExitID        uuid.UUID  `json:"exit_id"`
	Area          string     `json:"area"`
	Title         string     `json:"title"`
	Status        string     `json:"status"`
	Note          string     `json:"note,omitempty"`
	ResponsibleID *uuid.UUID `json:"responsible_id,omitempty"`
	Responsible   string     `json:"responsible,omitempty"`
	// ChargeID is the loss and damage record raised for something not returned.
	ChargeID *uuid.UUID `json:"charge_id,omitempty"`
	DoneAt   *time.Time `json:"done_at,omitempty"`
}

func (s *Service) clearanceViews(ctx context.Context, tenantID uuid.UUID, rows []*ent.ExitClearance) ([]ClearanceView, error) {
	var ids []uuid.UUID
	for _, r := range rows {
		if r.ResponsibleEmployeeID != nil {
			ids = append(ids, *r.ResponsibleEmployeeID)
		}
	}
	people, err := s.emp.People(ctx, tenantID, ids...)
	if err != nil {
		return nil, err
	}
	out := make([]ClearanceView, len(rows))
	for i, r := range rows {
		out[i] = ClearanceView{ID: r.ID, ExitID: r.ExitID, Area: r.Area, Title: r.Title, Status: string(r.Status),
			Note: r.Note, ResponsibleID: r.ResponsibleEmployeeID, ChargeID: r.LossDamageID, DoneAt: r.DoneAt}
		if r.ResponsibleEmployeeID != nil {
			out[i].Responsible = people[*r.ResponsibleEmployeeID].Name
		}
	}
	return out, nil
}

func (s *Service) loadPoint(ctx context.Context, tenantID, id uuid.UUID) (*ent.ExitClearance, *ent.EmployeeExit, error) {
	p, err := s.orm.ExitClearance.Query().Where(exitclearance.TenantID(tenantID), exitclearance.ID(id)).Only(ctx)
	if err != nil {
		return nil, nil, err
	}
	x, err := s.load(ctx, tenantID, p.ExitID)
	if err != nil {
		return nil, nil, err
	}
	if x.Status == employeeexit.StatusCancelled {
		return nil, nil, refuse.Because("the exit was cancelled")
	}
	return p, x, nil
}

// AddPoint puts one more point on an exit's clearance list.
func (s *Service) AddPoint(ctx context.Context, tenantID, exitID uuid.UUID, area, title string) (*Detail, error) {
	x, err := s.load(ctx, tenantID, exitID)
	if err != nil {
		return nil, err
	}
	if x.Status != employeeexit.StatusOpen && x.Status != employeeexit.StatusClosed {
		return nil, refuse.Because("the exit is not open")
	}
	area, title = strings.TrimSpace(area), strings.TrimSpace(title)
	if title == "" || len(title) > 200 || len(area) > 60 {
		return nil, refuse.Because("give the point a name of at most 200 characters")
	}
	if area == "" {
		area = "HR"
	}
	n, err := s.orm.ExitClearance.Query().Where(exitclearance.ExitID(exitID)).Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: clearance: %w", err)
	}
	if n >= 100 {
		return nil, refuse.Because("a clearance list can have at most 100 points")
	}
	if err := s.orm.ExitClearance.Create().SetTenantID(tenantID).SetExitID(exitID).SetArea(area).SetTitle(title).
		SetPosition(n + 1).Exec(ctx); err != nil {
		return nil, fmt.Errorf("exits: clearance: %w", err)
	}
	return s.Get(ctx, tenantID, exitID)
}

// RemovePoint takes a point off the list; one that raised a charge stays as its record.
func (s *Service) RemovePoint(ctx context.Context, tenantID, id uuid.UUID) (*Detail, error) {
	p, x, err := s.loadPoint(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if p.LossDamageID != nil {
		return nil, refuse.Because("a charge was raised for this point, so it stays on the list")
	}
	if err := s.orm.ExitClearance.DeleteOneID(id).Exec(ctx); err != nil {
		return nil, fmt.Errorf("exits: clearance: %w", err)
	}
	return s.Get(ctx, tenantID, x.ID)
}

// PointChange is what may change on a point; nil fields stay.
type PointChange struct {
	Status        *string
	Note          *string
	ResponsibleID *uuid.UUID // uuid.Nil takes the name off
}

// UpdatePoint clears a point, reopens it or names who is responsible.
func (s *Service) UpdatePoint(ctx context.Context, tenantID, id uuid.UUID, in PointChange, by *uuid.UUID) (*Detail, error) {
	p, x, err := s.loadPoint(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if err := s.changePoint(ctx, p, x, in, by); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, x.ID)
}

func (s *Service) changePoint(ctx context.Context, p *ent.ExitClearance, x *ent.EmployeeExit, in PointChange, by *uuid.UUID) error {
	u := s.orm.ExitClearance.UpdateOneID(p.ID)
	if in.Status != nil {
		st := exitclearance.Status(*in.Status)
		if err := exitclearance.StatusValidator(st); err != nil {
			return refuse.Because("unknown status %q", *in.Status)
		}
		u = u.SetStatus(st)
		if st == exitclearance.StatusPending {
			u = u.ClearDoneAt().ClearDoneBy()
		} else {
			u = u.SetDoneAt(time.Now().UTC()).SetNillableDoneBy(by)
		}
	}
	if in.Note != nil {
		if len(*in.Note) > 1000 {
			return refuse.Because("the note is longer than 1000 characters")
		}
		u = u.SetNote(strings.TrimSpace(*in.Note))
	}
	if in.ResponsibleID != nil {
		if *in.ResponsibleID == uuid.Nil {
			u = u.ClearResponsibleEmployeeID()
		} else {
			people, err := s.emp.People(ctx, p.TenantID, *in.ResponsibleID, x.EmployeeID)
			if err != nil {
				return err
			}
			r, ok := people[*in.ResponsibleID]
			switch {
			case !ok || r.Terminated:
				return refuse.Because("choose somebody who is on staff")
			case r.ID == x.EmployeeID:
				return refuse.Because("the person leaving cannot clear their own list")
			}
			u = u.SetResponsibleEmployeeID(r.ID)
			if p.ResponsibleEmployeeID == nil || *p.ResponsibleEmployeeID != r.ID {
				s.tell(ctx, p.TenantID, x.ID, r.UserID, "Staff exit",
					fmt.Sprintf("%s is leaving on %s. Please check: %s.", people[x.EmployeeID].Name, x.LastWorkingDay.Format("2 January 2006"), p.Title))
			}
		}
	}
	if err := u.Exec(ctx); err != nil {
		return fmt.Errorf("exits: clearance: %w", err)
	}
	return nil
}

// MyPoint is a clearance point that waits for one member of staff.
type MyPoint struct {
	ClearanceView
	EmployeeID     uuid.UUID `json:"employee_id"`
	Employee       string    `json:"employee"`
	LastWorkingDay string    `json:"last_working_day"`
}

// Clears reports whether a member of staff has an open clearance point on a leaver's exit.
func (s *Service) Clears(ctx context.Context, tenantID, employeeID, leaverID uuid.UUID) (bool, error) {
	exitIDs, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.EmployeeID(leaverID),
		employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed)).IDs(ctx)
	if err != nil {
		return false, fmt.Errorf("exits: clears: %w", err)
	}
	if len(exitIDs) == 0 {
		return false, nil
	}
	found, err := s.orm.ExitClearance.Query().Where(exitclearance.TenantID(tenantID), exitclearance.ExitIDIn(exitIDs...),
		exitclearance.ResponsibleEmployeeID(employeeID), exitclearance.StatusEQ(exitclearance.StatusPending)).Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("exits: clears: %w", err)
	}
	return found, nil
}

// MyPoints lists the open points a member of staff is responsible for.
func (s *Service) MyPoints(ctx context.Context, tenantID, employeeID uuid.UUID) ([]MyPoint, error) {
	rows, err := s.orm.ExitClearance.Query().Where(exitclearance.TenantID(tenantID),
		exitclearance.ResponsibleEmployeeID(employeeID), exitclearance.StatusEQ(exitclearance.StatusPending)).
		Order(ent.Asc(exitclearance.FieldCreatedAt)).Limit(200).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: my points: %w", err)
	}
	out := []MyPoint{}
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ExitID
	}
	open, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.IDIn(ids...),
		employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("exits: my points: %w", err)
	}
	byID, leavers := map[uuid.UUID]*ent.EmployeeExit{}, []uuid.UUID{}
	for _, x := range open {
		byID[x.ID] = x
		leavers = append(leavers, x.EmployeeID)
	}
	people, err := s.emp.People(ctx, tenantID, leavers...)
	if err != nil {
		return nil, err
	}
	views, err := s.clearanceViews(ctx, tenantID, rows)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		if x := byID[v.ExitID]; x != nil {
			out = append(out, MyPoint{ClearanceView: v, EmployeeID: x.EmployeeID, Employee: people[x.EmployeeID].Name,
				LastWorkingDay: x.LastWorkingDay.Format(isoDay)})
		}
	}
	return out, nil
}

// AnswerPoint lets the responsible person clear their own point, without any HR permission.
func (s *Service) AnswerPoint(ctx context.Context, tenantID, id, employeeID uuid.UUID, status, note string, by *uuid.UUID) error {
	p, x, err := s.loadPoint(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if p.ResponsibleEmployeeID == nil || *p.ResponsibleEmployeeID != employeeID {
		return &ent.NotFoundError{} // the same answer as for a point that does not exist
	}
	return s.changePoint(ctx, p, x, PointChange{Status: &status, Note: &note}, by)
}

// Charge raises a loss and damage record for something that was not returned. Payroll recovers it
// from the next pay, at the latest the last one, within the legal limit on deductions. Whoever raises
// it may approve such records too, so it is approved at once, except a charge on their own exit.
func (s *Service) Charge(ctx context.Context, tenantID, id uuid.UUID, amount decimal.Decimal, note string, by *uuid.UUID) (*Detail, error) {
	p, x, err := s.loadPoint(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if p.LossDamageID != nil {
		return nil, refuse.Because("a charge is already raised for this point; change it under Loss and damage")
	}
	if !amount.IsPositive() {
		return nil, refuse.Because("the amount must be above zero")
	}
	paid, err := s.paid(ctx, x)
	if err != nil {
		return nil, err
	}
	if paid {
		return nil, refuse.Because("the last pay is already posted, so payroll cannot recover this any more")
	}
	// Dated inside the employment, so the last payslip includes it.
	issued := s.today(ctx, tenantID)
	if last := utcDay(x.LastWorkingDay); issued.After(last) {
		issued = last
	}
	desc := "Not returned on exit: " + p.Title
	if note = strings.TrimSpace(note); note != "" {
		desc += ". " + note
	}
	people, err := s.emp.People(ctx, tenantID, x.EmployeeID)
	if err != nil {
		return nil, err
	}
	approver := by
	if own := people[x.EmployeeID].UserID; by != nil && own != nil && *own == *by {
		approver = nil
	}
	charge, err := s.pay.CreateLossDamage(ctx, tenantID, payroll.RecoverableInput{EmployeeID: x.EmployeeID, Amount: amount, Description: &desc, IssueDate: &issued, ApprovedBy: approver})
	if err != nil {
		return nil, fmt.Errorf("exits: charge: %w", err)
	}
	// The condition keeps a second click from linking two charges; the late one is removed again.
	n, err := s.orm.ExitClearance.Update().Where(exitclearance.ID(p.ID), exitclearance.LossDamageIDIsNil()).
		SetLossDamageID(charge.ID).SetStatus(exitclearance.StatusCleared).SetDoneAt(time.Now().UTC()).SetNillableDoneBy(by).
		SetNote(desc).Save(ctx)
	if err != nil || n == 0 {
		if derr := s.pay.DeleteLossDamage(ctx, tenantID, charge.ID); derr != nil {
			return nil, fmt.Errorf("exits: charge: undo: %w", derr)
		}
		if err != nil {
			return nil, fmt.Errorf("exits: charge: %w", err)
		}
		return nil, refuse.Because("a charge is already raised for this point")
	}
	return s.Get(ctx, tenantID, x.ID)
}
