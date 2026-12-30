package approvals

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalstepaction"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalworkflow"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalworkflowstep"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/tenantref"
)

// SoleApprover is the one person who approves everything of a module. It is kept as a workflow with a
// single step, so a company that later builds a longer chain still has one place that decides.
type SoleApprover struct {
	EmployeeID *uuid.UUID
	Chain      string // name of the longer chain that decides instead, "" when there is none
}

// SoleStep describes the step a sole approver decides. Without an approver, holders of FallbackRole do.
type SoleStep struct {
	Module       string
	Name         string
	FallbackRole string
}

// activeWorkflow is the company's workflow for a module with its steps in order, nil without one.
func (s *Service) activeWorkflow(ctx context.Context, tenantID uuid.UUID, module string) (*ent.ApprovalWorkflow, error) {
	wf, err := s.orm.ApprovalWorkflow.Query().
		Where(
			approvalworkflow.TenantID(tenantID),
			approvalworkflow.ModuleEQ(approvalworkflow.Module(module)),
			approvalworkflow.IsActive(true),
			approvalworkflow.HasSteps(),
		).
		WithSteps(func(q *ent.ApprovalWorkflowStepQuery) {
			q.Order(ent.Asc(approvalworkflowstep.FieldSequence))
		}).
		Order(ent.Desc(approvalworkflow.FieldCreatedAt)).
		First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approvals: load workflow: %w", err)
	}
	return wf, nil
}

// SoleApprover reads who approves everything of a module.
func (s *Service) SoleApprover(ctx context.Context, tenantID uuid.UUID, module string) (SoleApprover, error) {
	wf, err := s.activeWorkflow(ctx, tenantID, module)
	if err != nil || wf == nil {
		return SoleApprover{}, err
	}
	if only := wf.Edges.Steps[0]; len(wf.Edges.Steps) == 1 && only.ApproverType == approvalworkflowstep.ApproverTypeUser {
		return SoleApprover{EmployeeID: only.ApproverEmployeeID}, nil
	}
	return SoleApprover{Chain: wf.Name}, nil
}

// SetSoleApprover names the person who approves everything of a module, or nobody. Requests that wait
// already go to the new approver.
func (s *Service) SetSoleApprover(ctx context.Context, tenantID uuid.UUID, step SoleStep, employeeID *uuid.UUID) error {
	wf, err := s.activeWorkflow(ctx, tenantID, step.Module)
	if err != nil {
		return err
	}
	now, err := s.SoleApprover(ctx, tenantID, step.Module)
	if err != nil {
		return err
	}
	if now.Chain != "" {
		return refuse.Because("%s follows the approval chain \"%s\". Change or switch off that chain first.", moduleNames[step.Module], now.Chain)
	}
	if err := tenantref.Employee(ctx, s.orm, tenantID, "approver", employeeID); err != nil {
		return err
	}
	switch {
	case employeeID == nil && wf == nil:
		return nil
	case employeeID == nil:
		err = s.DeleteWorkflow(ctx, tenantID, wf.ID)
	case wf == nil:
		_, err = s.CreateWorkflow(ctx, tenantID, WorkflowInput{Module: step.Module, Name: step.Name, IsActive: true,
			Steps: []StepInput{{Sequence: 1, Name: step.Name, ApproverType: string(approvalworkflowstep.ApproverTypeUser), ApproverEmployeeID: employeeID}}})
	default:
		err = wf.Edges.Steps[0].Update().SetApproverEmployeeID(*employeeID).Exec(ctx)
	}
	if err != nil {
		return fmt.Errorf("approvals: set approver: %w", err)
	}
	return s.reroute(ctx, tenantID, step, employeeID)
}

// reroute hands the waiting one-step requests of a module to its new approver.
func (s *Service) reroute(ctx context.Context, tenantID uuid.UUID, step SoleStep, employeeID *uuid.UUID) error {
	waiting, err := s.orm.ApprovalRequest.Query().Where(approvalrequest.TenantID(tenantID),
		approvalrequest.ModuleEQ(approvalrequest.Module(step.Module)), approvalrequest.StatusEQ(approvalrequest.StatusPending)).
		WithActions().All(ctx)
	if err != nil {
		return fmt.Errorf("approvals: waiting requests: %w", err)
	}
	for _, r := range waiting {
		if len(r.Edges.Actions) != 1 {
			continue
		}
		a := r.Edges.Actions[0]
		if employeeID != nil && a.ApproverEmployeeID != nil && *a.ApproverEmployeeID == *employeeID {
			continue
		}
		u := a.Update().SetName(step.Name)
		if employeeID != nil {
			u.SetApproverType(approvalstepaction.ApproverTypeUser).SetApproverEmployeeID(*employeeID).ClearApproverRole()
		} else {
			u.SetApproverType(approvalstepaction.ApproverTypeRole).ClearApproverEmployeeID().SetApproverRole(step.FallbackRole)
		}
		if err := u.Exec(ctx); err != nil {
			return fmt.Errorf("approvals: hand over request: %w", err)
		}
		s.fireEvent(ctx, tenantID, r, "approval.requested")
	}
	return nil
}

// OnlyNamedApprover refuses a decision by anybody but the person the waiting step names.
func (s *Service) OnlyNamedApprover(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest, actor *uuid.UUID) error {
	named, err := s.namedApprover(ctx, tenantID, req)
	if err != nil || named == nil {
		return err
	}
	if actor != nil {
		if own, err := s.employeeOf(ctx, tenantID, *actor); err != nil {
			return err
		} else if own != nil && *own == named.ID {
			return nil
		}
	}
	return refuse.Because("Only %s can approve this.", fullName(named.FirstName, named.LastName))
}

// WaitsFor tells whether a request waits for exactly this person's decision.
func (s *Service) WaitsFor(ctx context.Context, tenantID, requestID, user uuid.UUID) (bool, error) {
	req, err := s.orm.ApprovalRequest.Query().Where(approvalrequest.TenantID(tenantID), approvalrequest.ID(requestID),
		approvalrequest.StatusEQ(approvalrequest.StatusPending)).Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("approvals: load request: %w", err)
	}
	named, err := s.namedApprover(ctx, tenantID, req)
	if err != nil || named == nil {
		return false, err
	}
	own, err := s.employeeOf(ctx, tenantID, user)
	return own != nil && *own == named.ID, err
}

func (s *Service) namedApprover(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest) (*ent.Employee, error) {
	step, err := s.orm.ApprovalStepAction.Query().Where(approvalstepaction.TenantID(tenantID), approvalstepaction.RequestID(req.ID),
		approvalstepaction.Sequence(req.CurrentSequence)).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approvals: load current step: %w", err)
	}
	if step.ApproverEmployeeID == nil {
		return nil, nil
	}
	e, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.ID(*step.ApproverEmployeeID)).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("approvals: load approver: %w", err)
	}
	return e, nil
}

// employeeOf is the employee record of a login, nil without one.
func (s *Service) employeeOf(ctx context.Context, tenantID, user uuid.UUID) (*uuid.UUID, error) {
	logins, err := s.orm.CustomUser.Query().
		Where(customuser.Or(customuser.ID(user), customuser.ExternalID(user.String()))).IDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("approvals: load login: %w", err)
	}
	id, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false),
		employee.UserIDIn(append(logins, user)...)).FirstID(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approvals: load employee of login: %w", err)
	}
	return &id, nil
}
