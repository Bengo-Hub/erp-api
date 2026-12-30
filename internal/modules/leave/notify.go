package leave

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
)

// outboxNotifier tells the employee about a leave decision. Callers ignore the error.
type outboxNotifier struct {
	notices *events.Notifications
}

// NewOutboxNotifier builds a Notifier over the shared notice sender.
func NewOutboxNotifier(n *events.Notifications) Notifier {
	return &outboxNotifier{notices: n}
}

func (n *outboxNotifier) NotifyLeaveDecision(ctx context.Context, tenantID uuid.UUID, req *ent.LeaveRequest) error {
	if n == nil {
		return nil
	}
	from, to := req.StartDate.Format("2 Jan 2006"), req.EndDate.Format("2 Jan 2006")
	return n.notices.RequestNotification(ctx, tenantID, req.ID.String(), events.NotificationRequest{
		UserID:           req.EmployeeID.String(),
		Title:            "Leave request " + string(req.Status),
		Message:          fmt.Sprintf("Your leave request (%s to %s) was %s.", from, to, req.Status),
		NotificationType: "leave_decision",
		Data: map[string]any{
			"leave_request_id": req.ID.String(),
			"status":           string(req.Status),
			"start_date":       req.StartDate.Format("2006-01-02"),
			"end_date":         req.EndDate.Format("2006-01-02"),
		},
	})
}
