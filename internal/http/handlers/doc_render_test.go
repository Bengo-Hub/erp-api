package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

func TestSafeFilename(t *testing.T) {
	cases := map[string]string{
		"Shareholders' agreement":     "shareholders-agreement.pdf",
		`../../etc/passwd"; x=y`:      "etc-passwd-x-y.pdf",
		"":                            "document.pdf",
		"EMPLOYMENT TERMS & CONTRACT": "employment-terms-contract.pdf",
	}
	for in, want := range cases {
		if got := safeFilename(in, "pdf"); got != want {
			t.Errorf("safeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublicHeaders(t *testing.T) {
	w := httptest.NewRecorder()
	publicHeaders(w)
	publicNotFound(w)
	h := w.Header()
	if h.Get("X-Robots-Tag") != "noindex, nofollow" || h.Get("Cache-Control") != "private, no-store" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers: %v", h)
	}
	if !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("scripts must be blocked")
	}
	if w.Code != 404 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestDocumentPage_EscapesBranding(t *testing.T) {
	in := employees.ContractTermsInput{CompanyName: `<script>x</script>`, PrimaryColor: `red;}</style><script>`, LogoURL: "javascript:alert(1)", Title: "Terms"}
	page := documentPage(in, "<p>body</p>", [][2]string{{"Download PDF", "/x?format=pdf&download=true"}})
	if strings.Contains(page, "<script>") || strings.Contains(page, "javascript:") {
		t.Fatal("branding must be escaped and only https logos used")
	}
	if !strings.Contains(page, "#6366f1") || !strings.Contains(page, "<p>body</p>") || !strings.Contains(page, "format=pdf&amp;download=true") {
		t.Fatal("page must carry the default colour, the body and the download link")
	}
}
