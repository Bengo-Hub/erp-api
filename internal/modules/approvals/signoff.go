package approvals

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalstepaction"
	"github.com/Bengo-Hub/erp-api/internal/platform/signatures"
)

// Signoff is who finally approved an object, for the "Approved By" line of its documents.
type Signoff struct {
	UserID    uuid.UUID
	ActedAt   *time.Time
	Signature signatures.Copy // fixed copy kept at sign-off; empty for older approvals
}

// FinalSignoff answers the last approver of the newest approved request for any of objectIDs in
// module (a payroll run can be approved under its outlet scope or company-wide), or nil when none
// is approved or the approver is unknown.
func (s *Service) FinalSignoff(ctx context.Context, tenantID uuid.UUID, module string, objectIDs ...uuid.UUID) (*Signoff, error) {
	if len(objectIDs) == 0 {
		return nil, nil
	}
	req, err := s.orm.ApprovalRequest.Query().
		Where(
			approvalrequest.TenantID(tenantID),
			approvalrequest.ModuleEQ(approvalrequest.Module(module)),
			approvalrequest.ObjectIDIn(objectIDs...),
			approvalrequest.StatusEQ(approvalrequest.StatusApproved),
		).
		Order(ent.Desc(approvalrequest.FieldDecidedAt), ent.Desc(approvalrequest.FieldCreatedAt)).
		First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approvals: load approved request: %w", err)
	}
	act, err := s.orm.ApprovalStepAction.Query().
		Where(
			approvalstepaction.TenantID(tenantID),
			approvalstepaction.RequestID(req.ID),
			approvalstepaction.StatusEQ(approvalstepaction.StatusApproved),
			approvalstepaction.ActedByNotNil(),
		).
		Order(ent.Desc(approvalstepaction.FieldSequence)).
		First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approvals: load final step: %w", err)
	}
	return &Signoff{UserID: *act.ActedBy, ActedAt: act.ActedAt, Signature: signatures.FromMetadata(act.Metadata)}, nil
}
