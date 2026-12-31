package approvals

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalstepaction"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// Holders lists the login ids of the people a role or permission was given to.
type Holders interface {
	Holders(ctx context.Context, tenantID uuid.UUID, code string) ([]string, error)
}

// noticeEmitter tells the approver of the step that is waiting, and the person who asked once it is
// decided. Callers ignore the error.
type noticeEmitter struct {
	orm     *ent.Client
	notices *events.Notifications
	holders Holders
}

// NewNoticeEmitter builds an Emitter over the shared notice sender.
func NewNoticeEmitter(orm *ent.Client, n *events.Notifications, h Holders) Emitter {
	return &noticeEmitter{orm: orm, notices: n, holders: h}
}

var moduleNames = map[string]string{
	"payroll":                   "Payroll",
	"leave_request":             "Leave request",
	"contract":                  "Contract",
	"appraisal":                 "Appraisal",
	"performance_review":        "Performance review",
	"recruitment_offer":         "Job offer",
	"attendance_regularisation": "Attendance correction",
	"overtime_request":          "Overtime request",
	"general":                   "Request",
}

func (e *noticeEmitter) EmitApprovalEvent(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest, eventType string) error {
	if e == nil || req == nil {
		return nil
	}
	name := moduleNames[string(req.Module)]
	what := req.ObjectReference
	if what == "" {
		what = name
	}
	n := events.NotificationRequest{NotificationType: eventType, Channels: events.WithWhatsApp, Page: "/approvals?request=" + req.ID.String(), Data: map[string]any{
		"approval_request_id": req.ID.String(),
		"reference":           what,
		"module":              string(req.Module),
		"object_id":           req.ObjectID.String(),
		"status":              string(req.Status),
		"current_sequence":    req.CurrentSequence,
	}}
	var people []string
	switch req.Status {
	case approvalrequest.StatusPending:
		var err error
		if people, err = e.approvers(ctx, tenantID, req); err != nil {
			return err
		}
		n.Title, n.Message = name+" waiting for your approval", what+" is waiting for you to review and approve."
	case approvalrequest.StatusCancelled:
		var err error
		if people, err = e.approvers(ctx, tenantID, req); err != nil {
			return err
		}
		n.Title, n.Message = name+" withdrawn", what+" was withdrawn, so it no longer needs your approval."
	default:
		if req.Module == approvalrequest.ModuleLeaveRequest {
			return nil // the leave module tells the employee itself
		}
		last := e.lastDecision(ctx, tenantID, req)
		if by := req.SubmittedBy; by != nil && (last.ActedBy == nil || *last.ActedBy != *by) { // who decided knows
			people = append(people, by.String())
		}
		if req.RequesterEmployeeID != nil {
			people = append(people, req.RequesterEmployeeID.String())
		}
		n.Title = name + " " + string(req.Status)
		n.Message = what + " was " + string(req.Status) + comment(last) + "."
	}
	return e.notices.TellEach(ctx, tenantID, req.ID.String(), people, n)
}

// approvers are the people who can decide the waiting step: the person it names, else everybody who
// holds its role, without the one who asked.
func (e *noticeEmitter) approvers(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest) ([]string, error) {
	step, err := e.orm.ApprovalStepAction.Query().Where(approvalstepaction.TenantID(tenantID), approvalstepaction.RequestID(req.ID),
		approvalstepaction.Sequence(req.CurrentSequence)).First(ctx)
	if err != nil {
		return nil, fmt.Errorf("approvals: notice: %w", err)
	}
	if step.ApproverEmployeeID != nil {
		return []string{step.ApproverEmployeeID.String()}, nil
	}
	if e.holders == nil {
		return nil, nil
	}
	code := step.ApproverRole
	if code == "" {
		code = "approvals.decide"
	}
	all, err := e.holders.Holders(ctx, tenantID, code)
	if err != nil {
		return nil, fmt.Errorf("approvals: notice: %w", err)
	}
	out := make([]string, 0, len(all))
	for _, id := range all {
		if req.SubmittedBy == nil || id != req.SubmittedBy.String() {
			out = append(out, id)
		}
	}
	return out, nil
}

// lastDecision is the latest decided step, an empty one when there is none.
func (e *noticeEmitter) lastDecision(ctx context.Context, tenantID uuid.UUID, req *ent.ApprovalRequest) *ent.ApprovalStepAction {
	last, err := e.orm.ApprovalStepAction.Query().Where(approvalstepaction.TenantID(tenantID), approvalstepaction.RequestID(req.ID),
		approvalstepaction.ActedAtNotNil()).Order(ent.Desc(approvalstepaction.FieldSequence)).First(ctx)
	if err != nil {
		return &ent.ApprovalStepAction{}
	}
	return last
}

// comment is what the approver wrote with a decision, ready to follow the outcome.
func comment(last *ent.ApprovalStepAction) string {
	if c := strings.TrimRight(strings.TrimSpace(last.Comment), "."); c != "" {
		return ": " + c
	}
	return ""
}
