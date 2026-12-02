package docs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func readZip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("docx is not a zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = string(data)
	}
	return out
}

func wellFormed(t *testing.T, name, s string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(s))
	for {
		if _, err := dec.Token(); err != nil {
			if err == io.EOF {
				return
			}
			t.Fatalf("%s is not well formed: %v", name, err)
		}
	}
}

func TestHTMLToDOCX_PackageAndContent(t *testing.T) {
	body := `<h1>Main</h1><h3>1. Position &amp; Duties</h3><p>The <b>Director</b> shall <i>act</i> in <u>good faith</u>.<br>New line &nbsp;here</p>` +
		`<ul><li>First duty;</li><li>Second <strong>duty</strong><ul><li>Nested item</li></ul></li></ul>` +
		`<ol><li>Step one</li><li>Step two</li></ol><ol><li>Again one</li></ol>` +
		`<table><tr><th>Name</th><th>Share</th></tr><tr><td>A &lt;B&gt;</td><td>35%</td></tr></table>` +
		`<script>alert(1)</script><p>Unclosed <b>bold`
	out, err := HTMLToDOCX("Employment Terms", "Acme & Sons Ltd", body)
	if err != nil {
		t.Fatal(err)
	}
	files := readZip(t, out)
	for _, name := range []string{"[Content_Types].xml", "_rels/.rels", "docProps/core.xml", "word/_rels/document.xml.rels", "word/styles.xml", "word/numbering.xml", "word/header1.xml", "word/document.xml"} {
		data, ok := files[name]
		if !ok {
			t.Fatalf("missing part %s", name)
		}
		wellFormed(t, name, data)
	}
	doc := files["word/document.xml"]
	for _, want := range []string{
		"Employment Terms", "Main", "1. Position &amp; Duties", `<w:pStyle w:val="Heading1"/>`, `<w:pStyle w:val="Heading3"/>`,
		"<w:b/>", "<w:i/>", `<w:u w:val="single"/>`, "<w:br/>", "First duty;", "Nested item", `<w:ilvl w:val="1"/>`,
		"Step one", `<w:numId w:val="2"/>`, `<w:numId w:val="3"/>`, "<w:tbl>", "A &lt;B&gt;", "35%", "Unclosed",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document.xml lacks %q", want)
		}
	}
	if strings.Contains(doc, "alert(1)") {
		t.Error("script content must be dropped")
	}
	if !strings.Contains(doc, "The </w:t>") || !strings.Contains(doc, "Director") {
		t.Error("inline spacing between runs must survive")
	}
	if !strings.Contains(files["word/header1.xml"], "Acme &amp; Sons Ltd") {
		t.Error("page header must carry the company name")
	}
	if !strings.Contains(files["word/numbering.xml"], `w:numId="3"`) {
		t.Error("each ordered list needs its own numbering instance")
	}
}

func TestHTMLToDOCX_Empty(t *testing.T) {
	out, err := HTMLToDOCX("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	files := readZip(t, out)
	wellFormed(t, "document", files["word/document.xml"])
}
