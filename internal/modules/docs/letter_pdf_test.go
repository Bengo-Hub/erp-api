package docs

import (
	"bytes"
	"compress/zlib"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
)

var pdfText = regexp.MustCompile(`BT ([\d.]+) ([\d.]+) Td \(((?:\\.|[^\\)])*)\) ?Tj ET`)

type printed struct{ x, y, text string }

// printedText reads the pieces of text of a PDF with their place on the page.
func printedText(t *testing.T, pdf []byte) []printed {
	t.Helper()
	var out []printed
	for _, part := range bytes.Split(pdf, []byte("stream\n")) {
		zr, err := zlib.NewReader(bytes.NewReader(part))
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(zr)
		for _, m := range pdfText.FindAllSubmatch(raw, -1) {
			out = append(out, printed{string(m[1]), string(m[2]), string(m[3])})
		}
	}
	if len(out) == 0 {
		t.Fatal("no text in the PDF")
	}
	return out
}

// lines joins what stands on the same height, from the top.
func lines(p []printed) []string {
	var out []string
	last := ""
	for _, s := range p {
		if s.y != last {
			out, last = append(out, ""), s.y
		}
		out[len(out)-1] += s.text
	}
	return out
}

// The certificate of 31 December 2026 printed "certify thatSam Doewas employed", and its last
// line on top of the last point of the list.
func TestLetterKeepsSpacesAndLines(t *testing.T) {
	body := `<p>This is to certify that <b>Sam Doe</b> was employed by <b>ACME LTD</b>, of Busia.</p>` +
		`<ul><li>Ended on: <b>24 December 2026</b></li><li>Usual place of work: <b>Acme Busia</b></li></ul>` +
		`<p>This certificate is issued.</p>`
	pdf, err := letterPDF(Letter{Company: "ACME LTD", Title: "Certificate of service"}, body, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	got := lines(printedText(t, pdf))
	text := strings.Join(got, "\n")
	for _, want := range []string{"certify that Sam Doe was employed by ACME LTD, of Busia.", "Ended on: 24 December 2026"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing in:\n%s", want, text)
		}
	}
	for _, line := range got {
		if strings.Contains(line, "Usual place") && strings.Contains(line, "issued") {
			t.Errorf("two lines are printed over each other: %q", line)
		}
	}
}

func TestLetterTableAndSignature(t *testing.T) {
	body := `<table><tr><td>Employer</td><td><b>ACME LTD</b></td></tr><tr><td>Usual place of work</td><td><b>` +
		strings.Repeat("A long name of a place ", 8) + `</b></td></tr></table><p>After the table.</p>`
	l := Letter{Company: "ACME LTD", Address: "Busia Town, Busia, Kenya", Title: "Certificate of service", PrimaryColor: "#6b2a1b",
		Signers: []LetterSigner{{For: "For and on behalf of the Employer", Name: "Jane Doe", Position: "HR Manager", Signature: []byte("not a picture")}}}
	pdf, err := letterPDF(l, body, []byte("not a logo"), "PNG")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(lines(printedText(t, pdf)), "\n")
	for _, want := range []string{"EmployerACME LTD", "After the table.", "Name:Jane Doe", "Position:HR Manager", "Date:"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "...") {
		t.Errorf("a long value is cut short:\n%s", text)
	}
	if path := os.Getenv("LETTER_PDF"); path != "" {
		_ = os.WriteFile(path, pdf, 0o600)
	}
}

func TestOneSpace(t *testing.T) {
	for in, want := range map[string]string{" a  b\n": " a b ", "a": "a", "": "", " \t ": " ", "\u00a0x": " x"} {
		if got := oneSpace(in); got != want {
			t.Errorf("oneSpace(%q) = %q, want %q", in, got, want)
		}
	}
}
