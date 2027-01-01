package docs

import (
	"testing"

	"github.com/go-pdf/fpdf"
)

func TestFontText(t *testing.T) {
	tr := fontText(fpdf.New("P", "mm", "A4", ""))
	for in, want := range map[string]string{
		"Ngũgĩ wa Mũthoni":   "Ngugi wa Muthoni",
		"u\u0303 in 2 parts": "u in 2 parts",
		"Café – 5 €":         "Caf\xe9 \x96 5 \x80",
		"bad \xff byte":      "bad  byte",
		"":                   "",
	} {
		if got := tr(in); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}
