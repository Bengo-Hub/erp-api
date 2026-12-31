package events

import "testing"

// The key names are the contract with notifications-api, which ignores names it does not know.
func TestPayloadsUseTheNamesTheConsumerReads(t *testing.T) {
	mail := emailPayload(EmailRequest{To: []string{"a@example.com"}, Subject: "S", Body: "B",
		Attachments: []EmailAttachment{{Filename: "p.pdf", ContentType: "application/pdf", ContentB64: "eA=="}}})
	atts, _ := mail["attachments"].([]map[string]any)
	if len(atts) != 1 || atts[0]["filename"] != "p.pdf" || atts[0]["content"] != "eA==" || atts[0]["mimetype"] != "application/pdf" {
		t.Fatalf("attachment = %v", mail["attachments"])
	}

	req := NotificationRequest{UserID: "u", Contact: Contact{Name: "Amina", Email: "a@example.com", Phone: "0712345678"}, Title: "T", Message: "M", NotificationType: "x"}
	notice := noticePayload(req, "https://erp.example.com/acme/approvals")
	if notice["email"] != "a@example.com" || notice["name"] != "Amina" || notice["action_url"] != "https://erp.example.com/acme/approvals" {
		t.Fatalf("notice = %v", notice)
	}
	if _, ok := notice["phone"]; ok {
		t.Fatal("a phone number only leaves the ERP for a WhatsApp notice")
	}
	req.Channels = WithWhatsApp
	if both := noticePayload(req, ""); both["phone"] != "0712345678" {
		t.Fatalf("WhatsApp notice = %v", both)
	}
	if ch, _ := notice["channels"].([]string); len(ch) != 2 || ch[1] != "email" {
		t.Fatalf("a notice goes by e-mail unless told otherwise: %v", notice["channels"])
	}
	if _, ok := noticePayload(NotificationRequest{}, "")["email"]; ok {
		t.Fatal("no address, no email key")
	}
}
