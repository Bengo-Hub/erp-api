package events

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Directory knows how to reach a person and how a company's pages are addressed.
type Directory interface {
	// Contact finds an employee id or a login id.
	Contact(ctx context.Context, tenantID uuid.UUID, person string) Contact
	TenantSlug(ctx context.Context, tenantID uuid.UUID) string
}

// Contact is how a notice reaches a person. What is not known is blank.
type Contact struct {
	Name, Email, Phone string
}

// Notifications wraps the outbox Publisher to emit the two notification subjects the
// notifications-api consumes (erp_handlers.go): erp.email.requested (supports attachments,
// e.g. payslip PDFs) and erp.notification.requested. erp-api never sends email or SMS itself,
// it only publishes these events.
type Notifications struct {
	pub   *Publisher
	dir   Directory
	uiURL string
}

// NewNotifications builds the notifications emitter over the outbox publisher (source "erp").
func NewNotifications(pub *Publisher) *Notifications { return &Notifications{pub: pub} }

// WithDirectory lets notices reach people by their employee or login id and link to an ERP page.
func (n *Notifications) WithDirectory(d Directory, uiURL string) *Notifications {
	n.dir, n.uiURL = d, strings.TrimRight(uiURL, "/")
	return n
}

// EmailRequest is the payload for erp.email.requested. Attachments are base64-encoded.
// DeliverAt, when set (future), asks the email worker to hold delivery until then
// (scheduled/mass email); empty = deliver as soon as the outbox drains.
type EmailRequest struct {
	To          []string          `json:"to"`
	Subject     string            `json:"subject"`
	Body        string            `json:"body"`
	HTML        bool              `json:"html"`
	Attachments []EmailAttachment `json:"attachments,omitempty"`
	DeliverAt   *time.Time        `json:"deliver_at,omitempty"`
	// Letter lays the Body out as a letter of the company.
	Letter *Letter `json:"letter,omitempty"`
	// About names the record the e-mail belongs to. What became of the e-mail then comes back on
	// notifications.delivery.status with the same reference.
	About *Reference `json:"about,omitempty"`
}

// Letter is what stands around the text of an e-mail in the company's name.
type Letter struct {
	Heading  string   `json:"heading,omitempty"`
	Greeting string   `json:"greeting,omitempty"`
	Facts    []Fact   `json:"facts,omitempty"`
	Files    []string `json:"files,omitempty"` // names the attached files for the reader
	Closing  string   `json:"closing,omitempty"`
	SignName string   `json:"sign_name,omitempty"`
	SignRole string   `json:"sign_role,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// Fact is one line of the box with details in a letter.
type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Reference names a record of the ERP.
type Reference struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// EmailAttachment is a base64-encoded file attachment (e.g. a payslip PDF).
type EmailAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	ContentB64  string `json:"content_base64"`
}

// RequestEmail publishes erp.email.requested to the outbox (atomic with the caller's tx when
// a transactional client is used). aggregateID groups related emails (e.g. a payroll batch).
func (n *Notifications) RequestEmail(ctx context.Context, tenantID uuid.UUID, aggregateID string, req EmailRequest) error {
	if n == nil || n.pub == nil {
		return nil
	}
	return n.pub.Publish(ctx, tenantID, AggregateUUID(tenantID, aggregateID), "email.requested", emailPayload(req))
}

// emailPayload uses the key names notifications-api reads (erpEmailPayload, erpAttachment). It drops
// what it does not know without an error, so a renamed key loses the recipients or the file.
func emailPayload(req EmailRequest) map[string]any {
	payload := map[string]any{
		"recipient_list": req.To,
		"subject":        req.Subject,
		"message":        req.Body,
	}
	if req.HTML {
		payload["html_message"] = req.Body
	}
	if len(req.Attachments) > 0 {
		atts := make([]map[string]any, 0, len(req.Attachments))
		for _, a := range req.Attachments {
			atts = append(atts, map[string]any{
				"filename": a.Filename, "mimetype": a.ContentType, "content": a.ContentB64, "encoding": "base64",
			})
		}
		payload["attachments"] = atts
	}
	if req.DeliverAt != nil {
		payload["deliver_at"] = req.DeliverAt.Format(time.RFC3339)
	}
	if req.Letter != nil {
		payload["data"] = req.Letter
	}
	if req.About != nil {
		payload["reference"] = req.About
	}
	return payload
}

// WithWhatsApp are the channels of a notice that is too important for e-mail alone. notifications-api
// sends the WhatsApp copy only to a company with message credits, and only for a kind of notice it has
// an approved template for.
var WithWhatsApp = []string{"in_app", "email", "whatsapp"}

// NotificationRequest is the payload for erp.notification.requested (in-app/multi-channel).
// UserID is an employee id or a login id, and a Contact without an address or number is looked up from
// it. Title is also the e-mail subject. No Channels means in_app and email. Page is the ERP page the
// notice opens, without the company's slug ("/approvals").
type NotificationRequest struct {
	UserID string
	Contact
	Title            string
	Message          string
	NotificationType string
	Channels         []string
	Page             string
	Data             map[string]any
}

// RequestNotification publishes erp.notification.requested to the outbox.
func (n *Notifications) RequestNotification(ctx context.Context, tenantID uuid.UUID, aggregateID string, req NotificationRequest) error {
	if n == nil || n.pub == nil {
		return nil
	}
	if req.Contact == (Contact{}) && n.dir != nil && req.UserID != "" {
		req.Contact = n.dir.Contact(ctx, tenantID, req.UserID)
	}
	return n.pub.Publish(ctx, tenantID, AggregateUUID(tenantID, aggregateID), "notification.requested",
		noticePayload(req, n.pageURL(ctx, tenantID, req.Page)))
}

// TellEach sends one notice to several people, once per e-mail address.
func (n *Notifications) TellEach(ctx context.Context, tenantID uuid.UUID, aggregateID string, people []string, req NotificationRequest) error {
	if n == nil || n.pub == nil {
		return nil
	}
	told := map[string]bool{}
	for _, p := range people {
		one := req
		one.UserID, one.Contact = p, Contact{}
		if n.dir != nil {
			one.Contact = n.dir.Contact(ctx, tenantID, p)
		}
		key := strings.ToLower(one.Email)
		if key == "" {
			key = p
		}
		if p == "" || told[key] {
			continue
		}
		told[key] = true
		if err := n.RequestNotification(ctx, tenantID, aggregateID, one); err != nil {
			return err
		}
	}
	return nil
}

func (n *Notifications) pageURL(ctx context.Context, tenantID uuid.UUID, page string) string {
	if page == "" || n.uiURL == "" || n.dir == nil {
		return ""
	}
	slug := n.dir.TenantSlug(ctx, tenantID)
	if slug == "" {
		return ""
	}
	return n.uiURL + "/" + slug + page
}

func noticePayload(req NotificationRequest, link string) map[string]any {
	channels := req.Channels
	if len(channels) == 0 {
		channels = []string{"in_app", "email"}
	}
	payload := map[string]any{
		"user_id": req.UserID, "title": req.Title, "message": req.Message,
		"notification_type": req.NotificationType, "channels": channels,
	}
	if req.Name != "" {
		payload["name"] = req.Name
	}
	if req.Email != "" {
		payload["email"] = req.Email
	}
	if req.Phone != "" && slices.Contains(channels, "whatsapp") {
		payload["phone"] = req.Phone
	}
	if link != "" {
		payload["action_url"] = link
	}
	if req.Data != nil {
		payload["data"] = req.Data
	}
	return payload
}
