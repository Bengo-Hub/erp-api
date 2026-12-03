package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
)

type fakeFeatures map[string]bool

func (f fakeFeatures) HasFeature(_ context.Context, _ uuid.UUID, code string) bool { return f[code] }

// Share links and Word downloads follow the plan feature document_sharing; PDF never does.
func TestDocumentSharingGate(t *testing.T) {
	tenant := uuid.New()
	defer SetDocumentSharingGate(nil)

	h := (&DocSharesHandler{}).WithSubscriptions(fakeFeatures{})
	if h.sharingAllowed(context.Background(), tenant) {
		t.Fatal("a plan without document_sharing must not create share links")
	}
	h.WithSubscriptions(fakeFeatures{DocumentSharingFeature: true})
	if !h.sharingAllowed(context.Background(), tenant) {
		t.Fatal("a plan with document_sharing must create share links")
	}
	if !(&DocSharesHandler{}).sharingAllowed(context.Background(), tenant) {
		t.Fatal("no gate configured means allowed")
	}

	SetDocumentSharingGate(fakeFeatures{})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	if !wordExportRefused(w, r, tenant, doctemplates.FormatDOCX) || w.Code != http.StatusForbidden {
		t.Fatalf("docx without the feature must be refused with 403, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	if wordExportRefused(w, r, tenant, doctemplates.FormatPDF) {
		t.Fatal("PDF is core and never gated")
	}
	SetDocumentSharingGate(fakeFeatures{DocumentSharingFeature: true})
	w = httptest.NewRecorder()
	if wordExportRefused(w, r, tenant, doctemplates.FormatDOCX) {
		t.Fatal("docx with the feature must pass")
	}
}
