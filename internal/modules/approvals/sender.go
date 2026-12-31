package approvals

import (
	"context"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalstepaction"
)

// opened finishes the opening of a request: the sender's own approval is recorded where they are the
// approver, and whoever is next is told. The error is that of an approved change that did not apply.
func (s *Service) opened(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest, in SubmitInput) (*ent.ApprovalRequest, error) {
	finished := false
	for !finished && s.senderDecides(ctx, tenantID, req, in) {
		step := DecisionInput{RequestID: req.ID, Approve: true, ActedBy: in.SubmittedBy}
		if s.runGuard(ctx, tenantID, step) != nil {
			break // it waits for a person, like any other request
		}
		dec, err := s.decide(ctx, tenantID, step)
		if err != nil {
			break
		}
		req, finished = dec.Request, dec.Finished
	}
	var err error
	if finished {
		err = s.runHook(ctx, tenantID, req)
		s.fireEvent(ctx, tenantID, req, "approval.approved")
	} else {
		s.fireEvent(ctx, tenantID, req, "approval.requested")
	}
	return req, err
}

// senderDecides tells whether the step that waits is one the sender decides: it names them, or it
// names nobody and they may decide requests. Nobody decides a request about themselves.
func (s *Service) senderDecides(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest, in SubmitInput) bool {
	if in.Sender == SenderWaits || in.SubmittedBy == nil || req.Status != approvalrequest.StatusPending {
		return false
	}
	own, err := s.employeeOf(ctx, tenantID, *in.SubmittedBy)
	if err != nil || (own != nil && in.RequesterEmployeeID != nil && *own == *in.RequesterEmployeeID) {
		return false
	}
	step, err := s.orm.ApprovalStepAction.Query().Where(approvalstepaction.TenantID(tenantID), approvalstepaction.RequestID(req.ID),
		approvalstepaction.Sequence(req.CurrentSequence)).First(ctx)
	if err != nil {
		return false
	}
	if step.ApproverEmployeeID != nil {
		return own != nil && *own == *step.ApproverEmployeeID
	}
	return in.Sender == SenderDecides
}
