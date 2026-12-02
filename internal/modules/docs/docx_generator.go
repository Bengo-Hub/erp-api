package docs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"
)

// HTMLToDOCX converts a simple HTML body into a Word document (.docx) using only the standard
// library. It understands what the document editors and generators produce: h1 to h6 (h4 and
// below render as h3), p and div, b/strong, i/em, u, br, ul/ol/li (nested), and simple tables.
// Anything else keeps its text without special styling. title becomes the first paragraph and the
// document title; header is the page header on every page (for example the company name).
//
// The output is minimal valid OOXML ([Content_Types].xml, _rels, word/document.xml,
// word/styles.xml, word/numbering.xml, word/header1.xml, docProps/core.xml) that opens in Word
// and LibreOffice.
func HTMLToDOCX(title, header, body string) ([]byte, error) {
	w := newDocxWriter()
	if strings.TrimSpace(title) != "" {
		w.body.WriteString(paragraphXML("Title", 0, 0, []docxRun{{text: strings.TrimSpace(title)}}))
	}
	w.convert(body)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := []struct{ name, data string }{
		{"[Content_Types].xml", docxContentTypes},
		{"_rels/.rels", docxRootRels},
		{"docProps/core.xml", coreXML(title)},
		{"word/_rels/document.xml.rels", docxDocRels},
		{"word/styles.xml", docxStyles},
		{"word/numbering.xml", w.numberingXML()},
		{"word/header1.xml", headerXML(header)},
		{"word/document.xml", w.documentXML()},
	}
	for _, f := range files {
		fw, err := zw.Create(f.name)
		if err != nil {
			return nil, fmt.Errorf("docx: %s: %w", f.name, err)
		}
		if _, err := io.WriteString(fw, f.data); err != nil {
			return nil, fmt.Errorf("docx: %s: %w", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("docx: close: %w", err)
	}
	return buf.Bytes(), nil
}

type docxRun struct {
	text    string
	b, i, u bool
	br      bool
}

type docxPara struct {
	style string
	numID int
	ilvl  int
	runs  []docxRun
}

type docxList struct {
	ordered bool
	numID   int
}

type docxTable struct {
	rows    [][]string
	row     []string
	cell    *strings.Builder
	inCell  bool
	outer   *strings.Builder
	header  bool
	maxCols int
}

type docxWriter struct {
	body    strings.Builder
	out     *strings.Builder
	cur     *docxPara
	b, i, u int
	lists   []docxList
	ordered int // ordered lists so far; each gets its own numbering instance
	table   *docxTable
	skip    int // inside <script>/<style>/<head>
	heading string
}

func newDocxWriter() *docxWriter {
	w := &docxWriter{}
	w.out = &w.body
	return w
}

// convert walks the HTML with the standard library's lenient XML decoder (HTML mode).
func (w *docxWriter) convert(body string) {
	dec := xml.NewDecoder(strings.NewReader("<root>" + body + "</root>"))
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	for {
		tok, err := dec.Token()
		if err != nil {
			// io.EOF ends the body; on malformed markup the part converted so far is kept.
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			w.open(strings.ToLower(t.Name.Local))
		case xml.EndElement:
			w.close(strings.ToLower(t.Name.Local))
		case xml.CharData:
			if w.skip == 0 {
				w.text(string(t))
			}
		}
	}
	w.flush()
	if w.table != nil {
		w.endTable()
	}
}

func headingStyle(tag string) string {
	switch tag {
	case "h1":
		return "Heading1"
	case "h2":
		return "Heading2"
	default:
		return "Heading3"
	}
}

func (w *docxWriter) open(tag string) {
	switch tag {
	case "script", "style", "head", "title":
		w.skip++
	case "p", "div", "blockquote":
		w.flush()
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.flush()
		w.heading = headingStyle(tag)
	case "ul", "ol":
		w.flush()
		l := docxList{ordered: tag == "ol", numID: 1}
		if l.ordered {
			w.ordered++
			l.numID = 1 + w.ordered
		}
		w.lists = append(w.lists, l)
	case "li":
		w.flush()
		p := &docxPara{style: "ListParagraph"}
		if n := len(w.lists); n > 0 {
			p.numID, p.ilvl = w.lists[n-1].numID, min(n-1, 2)
		} else {
			p.numID = 1
		}
		w.cur = p
	case "b", "strong":
		w.b++
	case "i", "em":
		w.i++
	case "u", "ins":
		w.u++
	case "br":
		w.ensure()
		w.cur.runs = append(w.cur.runs, docxRun{br: true})
	case "table":
		w.flush()
		if w.table == nil {
			w.table = &docxTable{outer: w.out}
		}
	case "tr":
		if w.table != nil {
			w.table.row = nil
		}
	case "td", "th":
		if w.table != nil {
			w.flush()
			w.table.cell = &strings.Builder{}
			w.table.inCell = true
			w.out = w.table.cell
			if tag == "th" {
				w.table.header = true
				w.b++
			}
		}
	}
}

func (w *docxWriter) close(tag string) {
	switch tag {
	case "script", "style", "head", "title":
		if w.skip > 0 {
			w.skip--
		}
	case "p", "div", "blockquote", "li":
		w.flush()
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.flush()
		w.heading = ""
	case "ul", "ol":
		w.flush()
		if n := len(w.lists); n > 0 {
			w.lists = w.lists[:n-1]
		}
	case "b", "strong":
		if w.b > 0 {
			w.b--
		}
	case "i", "em":
		if w.i > 0 {
			w.i--
		}
	case "u", "ins":
		if w.u > 0 {
			w.u--
		}
	case "td", "th":
		if w.table != nil && w.table.inCell {
			w.flush()
			cell := w.table.cell.String()
			if cell == "" {
				cell = "<w:p/>"
			}
			w.table.row = append(w.table.row, cell)
			w.table.inCell = false
			w.out = w.table.outer
			if tag == "th" && w.b > 0 {
				w.b--
			}
		}
	case "tr":
		if w.table != nil && len(w.table.row) > 0 {
			w.table.rows = append(w.table.rows, w.table.row)
			w.table.maxCols = max(w.table.maxCols, len(w.table.row))
			w.table.row = nil
		}
	case "table":
		if w.table != nil {
			w.flush()
			w.endTable()
		}
	}
}

func (w *docxWriter) endTable() {
	t := w.table
	w.table = nil
	w.out = t.outer
	if len(t.row) > 0 {
		t.rows = append(t.rows, t.row)
		t.maxCols = max(t.maxCols, len(t.row))
	}
	if len(t.rows) == 0 {
		return
	}
	b := w.out
	b.WriteString(`<w:tbl><w:tblPr><w:tblStyle w:val="TableGrid"/><w:tblW w:w="5000" w:type="pct"/></w:tblPr><w:tblGrid>`)
	for i := 0; i < t.maxCols; i++ {
		b.WriteString(`<w:gridCol/>`)
	}
	b.WriteString(`</w:tblGrid>`)
	for _, row := range t.rows {
		b.WriteString(`<w:tr>`)
		for i := 0; i < t.maxCols; i++ {
			cell := "<w:p/>"
			if i < len(row) {
				cell = row[i]
			}
			b.WriteString(`<w:tc><w:tcPr><w:tcW w:w="0" w:type="auto"/></w:tcPr>` + cell + `</w:tc>`)
		}
		b.WriteString(`</w:tr>`)
	}
	b.WriteString(`</w:tbl><w:p/>`)
}

// ensure starts a paragraph for loose text.
func (w *docxWriter) ensure() {
	if w.cur == nil {
		style := "Normal"
		if w.heading != "" {
			style = w.heading
		}
		w.cur = &docxPara{style: style}
	}
}

// text adds character data with HTML whitespace rules: runs of whitespace become one space, and
// no space starts a paragraph.
func (w *docxWriter) text(s string) {
	if s == "" {
		return
	}
	isSpace := func(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }
	started := w.cur != nil && len(w.cur.runs) > 0
	core := strings.Join(strings.Fields(s), " ")
	if core == "" {
		if started {
			w.cur.runs = append(w.cur.runs, docxRun{text: " "})
		}
		return
	}
	if isSpace(s[0]) && started {
		core = " " + core
	}
	if isSpace(s[len(s)-1]) {
		core += " "
	}
	w.ensure()
	w.cur.runs = append(w.cur.runs, docxRun{text: core, b: w.b > 0, i: w.i > 0, u: w.u > 0})
}

// flush writes the open paragraph.
func (w *docxWriter) flush() {
	if w.cur == nil {
		return
	}
	p := w.cur
	w.cur = nil
	// Trim trailing spaces of the last text run.
	for len(p.runs) > 0 && !p.runs[len(p.runs)-1].br && strings.TrimSpace(p.runs[len(p.runs)-1].text) == "" {
		p.runs = p.runs[:len(p.runs)-1]
	}
	if len(p.runs) == 0 && p.numID == 0 {
		return
	}
	w.out.WriteString(paragraphXML(p.style, p.numID, p.ilvl, p.runs))
}

func paragraphXML(style string, numID, ilvl int, runs []docxRun) string {
	var b strings.Builder
	b.WriteString(`<w:p><w:pPr><w:pStyle w:val="` + style + `"/>`)
	if numID > 0 {
		b.WriteString(fmt.Sprintf(`<w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr>`, ilvl, numID))
	}
	b.WriteString(`</w:pPr>`)
	for _, r := range runs {
		b.WriteString(`<w:r>`)
		if r.b || r.i || r.u {
			b.WriteString(`<w:rPr>`)
			if r.b {
				b.WriteString(`<w:b/>`)
			}
			if r.i {
				b.WriteString(`<w:i/>`)
			}
			if r.u {
				b.WriteString(`<w:u w:val="single"/>`)
			}
			b.WriteString(`</w:rPr>`)
		}
		if r.br {
			b.WriteString(`<w:br/>`)
		} else {
			b.WriteString(`<w:t xml:space="preserve">` + xmlEscape(r.text) + `</w:t>`)
		}
		b.WriteString(`</w:r>`)
	}
	b.WriteString(`</w:p>`)
	return b.String()
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

const wordNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`

func (w *docxWriter) documentXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document ` + wordNS + `><w:body>` + w.body.String() +
		`<w:sectPr><w:headerReference w:type="default" r:id="rId3"/><w:pgSz w:w="11906" w:h="16838"/>` +
		`<w:pgMar w:top="1440" w:right="1200" w:bottom="1440" w:left="1200" w:header="708" w:footer="708" w:gutter="0"/></w:sectPr>` +
		`</w:body></w:document>`
}

// numberingXML defines a bullet list (numId 1) and one decimal instance per ordered list, so
// each ordered list restarts at 1.
func (w *docxWriter) numberingXML() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:numbering ` + wordNS + `>`)
	bullets := []string{"•", "o", "▪"}
	b.WriteString(`<w:abstractNum w:abstractNumId="0"><w:multiLevelType w:val="hybridMultilevel"/>`)
	for i, sym := range bullets {
		b.WriteString(fmt.Sprintf(`<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="%s"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`,
			i, sym, 720*(i+1)))
	}
	b.WriteString(`</w:abstractNum>`)
	b.WriteString(`<w:abstractNum w:abstractNumId="1"><w:multiLevelType w:val="hybridMultilevel"/>`)
	for i, f := range []string{"decimal", "lowerLetter", "lowerRoman"} {
		b.WriteString(fmt.Sprintf(`<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="%s"/><w:lvlText w:val="%%%d."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`,
			i, f, i+1, 720*(i+1)))
	}
	b.WriteString(`</w:abstractNum>`)
	b.WriteString(`<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num>`)
	for n := 1; n <= w.ordered; n++ {
		b.WriteString(fmt.Sprintf(`<w:num w:numId="%d"><w:abstractNumId w:val="1"/><w:lvlOverride w:ilvl="0"><w:startOverride w:val="1"/></w:lvlOverride></w:num>`, n+1))
	}
	b.WriteString(`</w:numbering>`)
	return b.String()
}

func headerXML(text string) string {
	p := `<w:p><w:pPr><w:pStyle w:val="Header"/><w:jc w:val="right"/></w:pPr>`
	if t := strings.TrimSpace(text); t != "" {
		p += `<w:r><w:rPr><w:b/></w:rPr><w:t xml:space="preserve">` + xmlEscape(t) + `</w:t></w:r>`
	}
	p += `</w:p>`
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:hdr ` + wordNS + `>` + p + `</w:hdr>`
}

func coreXML(title string) string {
	now := time.Now().UTC().Format(time.RFC3339)
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<dc:title>` + xmlEscape(title) + `</dc:title><dc:creator>Codevertex ERP</dc:creator>` +
		`<dcterms:created xsi:type="dcterms:W3CDTF">` + now + `</dcterms:created>` +
		`</cp:coreProperties>`
}

const docxContentTypes = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
	`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
	`<Default Extension="xml" ContentType="application/xml"/>` +
	`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
	`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
	`<Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/>` +
	`<Override PartName="/word/header1.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.header+xml"/>` +
	`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
	`</Types>`

const docxRootRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
	`</Relationships>`

const docxDocRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>` +
	`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/header" Target="header1.xml"/>` +
	`</Relationships>`

const docxStyles = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
	`<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:cs="Calibri"/><w:sz w:val="22"/><w:szCs w:val="22"/></w:rPr></w:rPrDefault>` +
	`<w:pPrDefault><w:pPr><w:spacing w:after="120" w:line="276" w:lineRule="auto"/></w:pPr></w:pPrDefault></w:docDefaults>` +
	`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:pPr><w:jc w:val="both"/></w:pPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Title"><w:name w:val="Title"/><w:basedOn w:val="Normal"/><w:pPr><w:jc w:val="center"/><w:spacing w:after="240"/></w:pPr><w:rPr><w:b/><w:caps/><w:sz w:val="32"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:pPr><w:keepNext/><w:spacing w:before="240" w:after="120"/><w:jc w:val="left"/><w:outlineLvl w:val="0"/></w:pPr><w:rPr><w:b/><w:color w:val="1F3864"/><w:sz w:val="30"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:pPr><w:keepNext/><w:spacing w:before="200" w:after="100"/><w:jc w:val="left"/><w:outlineLvl w:val="1"/></w:pPr><w:rPr><w:b/><w:color w:val="1F3864"/><w:sz w:val="26"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading3"><w:name w:val="heading 3"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:pPr><w:keepNext/><w:spacing w:before="200" w:after="80"/><w:jc w:val="left"/><w:outlineLvl w:val="2"/></w:pPr><w:rPr><w:b/><w:color w:val="2F5496"/><w:sz w:val="24"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="ListParagraph"><w:name w:val="List Paragraph"/><w:basedOn w:val="Normal"/><w:pPr><w:spacing w:after="60"/><w:ind w:left="720"/></w:pPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Header"><w:name w:val="header"/><w:basedOn w:val="Normal"/><w:rPr><w:sz w:val="18"/><w:color w:val="595959"/></w:rPr></w:style>` +
	`<w:style w:type="table" w:styleId="TableGrid"><w:name w:val="Table Grid"/><w:tblPr><w:tblBorders>` +
	`<w:top w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/><w:left w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
	`<w:bottom w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/><w:right w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
	`<w:insideH w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/><w:insideV w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
	`</w:tblBorders><w:tblCellMar><w:left w:w="100" w:type="dxa"/><w:right w:w="100" w:type="dxa"/></w:tblCellMar></w:tblPr></w:style>` +
	`</w:styles>`
