package docs

import (
	"bytes"
	"fmt"
	"html"
	"strconv"
	"strings"

	"github.com/go-pdf/fpdf"
)

// Letter is a document written as text rather than figures: a contract, a certificate, an agreement.
type Letter struct {
	Company, Address, TaxPIN string
	// Contact is how to reach the company, printed under its address.
	Contact               string
	LogoURL, PrimaryColor string

	Title    string
	Subtitle string // a small line under the title

	Signers []LetterSigner
}

// LetterSigner is one signature block. What is not known stays an empty line to fill in by hand.
type LetterSigner struct {
	For       string // "For and on behalf of the Employer"
	Name      string
	Position  string
	Date      string
	Signature []byte // PNG
}

const (
	letterMargin = 18.0
	letterLine   = 5.2 // height of a line of body text
	letterSize   = 10.5
)

// LetterPDF prints a letter with the company's letterhead. The body is HTML: headings, paragraphs,
// bold and italic, line breaks, lists and tables. Any other tag prints its text only.
func LetterPDF(l Letter, body string) ([]byte, error) {
	logo, logoType := fetchLogoBytes(l.LogoURL)
	return letterPDF(l, body, logo, logoType)
}

func letterPDF(l Letter, body string, logo []byte, logoType string) ([]byte, error) {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(letterMargin, 16, letterMargin)
	pdf.SetAutoPageBreak(true, 18)
	pdf.SetTitle(l.Title, true)
	pdf.SetAuthor(l.Company, true)
	pdf.AddPage()
	w := &letterWriter{pdf: pdf, tr: pdf.UnicodeTranslatorFromDescriptor(""), size: letterSize}
	w.accent.r, w.accent.g, w.accent.b = letterColour(l.PrimaryColor)
	w.letterhead(l, logo, logoType)
	w.write(body)
	w.signatures(l.Signers)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, fmt.Errorf("letter pdf: %w", err)
	}
	return buf.Bytes(), nil
}

type letterWriter struct {
	pdf    *fpdf.Fpdf
	tr     func(string) string
	accent struct{ r, g, b int }

	size         float64
	bold, italic int
	open         bool    // text stands on the current line
	space        bool    // that text ends in a space
	gap          float64 // space owed before the next block
	lists        []letterList
	table        *letterTable
}

type letterList struct {
	ordered bool
	items   int
}

type letterTable struct {
	rows [][]letterCell
	cell *letterCell
}

type letterCell struct {
	text         string
	bold, header bool
}

func (w *letterWriter) letterhead(l Letter, logo []byte, logoType string) {
	pdf := w.pdf
	pageW, _ := pdf.GetPageSize()
	textX := letterMargin
	if len(logo) > 0 {
		info := pdf.RegisterImageOptionsReader("logo", fpdf.ImageOptions{ImageType: logoType}, bytes.NewReader(logo))
		if info != nil && info.Height() > 0 {
			height := 18.0
			width := height * info.Width() / info.Height()
			if width > 60 {
				width, height = 60, 60*info.Height()/info.Width()
			}
			pdf.ImageOptions("logo", letterMargin, 12, width, height, false, fpdf.ImageOptions{ImageType: logoType}, 0, "")
			textX += width + 6
		}
		pdf.ClearError() // a logo that cannot be read leaves the letter without one
	}
	block := func(style string, size, line float64, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		pdf.SetFont("Helvetica", style, size)
		pdf.SetX(textX)
		pdf.MultiCell(pageW-letterMargin-textX, line, w.tr(text), "", "R", false)
	}
	pdf.SetY(12)
	pdf.SetTextColor(w.accent.r, w.accent.g, w.accent.b)
	block("B", 15, 7, l.Company)
	pdf.SetTextColor(90, 90, 90)
	block("", 8.5, 4.4, l.Address)
	block("", 8.5, 4.4, l.Contact)
	if l.TaxPIN != "" {
		block("", 8.5, 4.4, "KRA PIN: "+l.TaxPIN)
	}
	y := max(pdf.GetY()+3, 34)
	pdf.SetDrawColor(w.accent.r, w.accent.g, w.accent.b)
	pdf.SetLineWidth(0.6)
	pdf.Line(letterMargin, y, pageW-letterMargin, y)

	pdf.SetY(y + 8)
	pdf.SetFont("Helvetica", "B", 15)
	pdf.SetTextColor(30, 30, 30)
	pdf.MultiCell(0, 7, w.tr(strings.ToUpper(l.Title)), "", "C", false)
	if l.Subtitle != "" {
		pdf.SetFont("Helvetica", "", 9.5)
		pdf.SetTextColor(90, 90, 90)
		pdf.MultiCell(0, 5, w.tr(l.Subtitle), "", "C", false)
	}
	w.gap = 5
}

func (w *letterWriter) font() {
	style := ""
	if w.bold > 0 {
		style += "B"
	}
	if w.italic > 0 {
		style += "I"
	}
	w.pdf.SetFont("Helvetica", style, w.size)
}

// block ends the line that is being written and owes at least this much space to the next block.
func (w *letterWriter) block(gap float64) {
	if w.open {
		w.pdf.Ln(letterLine)
		w.open = false
	}
	w.gap = max(w.gap, gap)
}

// start pays the space owed before a block.
func (w *letterWriter) start() {
	if w.gap > 0 {
		w.pdf.Ln(w.gap)
		w.gap = 0
	}
	w.font()
}

// text writes flowing text. A space at either end is kept, because it parts this piece from the
// bold or italic one next to it.
func (w *letterWriter) text(s string) {
	s = oneSpace(s)
	if w.table != nil {
		if c := w.table.cell; c != nil {
			c.text += s
			c.bold = c.bold || (w.bold > 0 && strings.TrimSpace(s) != "")
		}
		return
	}
	if !w.open || w.space {
		s = strings.TrimLeft(s, " ")
	}
	if s == "" {
		return
	}
	if !w.open {
		w.start()
	}
	w.pdf.Write(letterLine, w.tr(s))
	w.open, w.space = true, strings.HasSuffix(s, " ")
}

func (w *letterWriter) write(body string) {
	w.pdf.SetTextColor(25, 25, 25)
	for _, el := range fpdf.HTMLBasicTokenize(body) {
		switch tag := strings.TrimSuffix(el.Str, "/"); el.Cat {
		case 'T':
			w.text(html.UnescapeString(el.Str))
		case 'O':
			w.openTag(tag)
		case 'C':
			w.closeTag(tag)
		}
	}
	if w.table != nil {
		w.printTable()
	}
	w.block(0)
}

func (w *letterWriter) openTag(tag string) {
	switch tag {
	case "h1", "h2", "h3", "h4":
		w.block(4)
		w.size = map[string]float64{"h1": 14, "h2": 12.5, "h3": 11.5, "h4": 10.5}[tag]
		w.bold++
		w.pdf.SetTextColor(w.accent.r, w.accent.g, w.accent.b)
	case "p", "div":
		w.block(0)
	case "ul", "ol":
		w.block(1)
		w.lists = append(w.lists, letterList{ordered: tag == "ol"})
		w.pdf.SetLeftMargin(letterMargin + 7*float64(len(w.lists)))
	case "li":
		w.item()
	case "b", "strong", "th":
		w.bold++
		if tag == "th" {
			w.addCell(true)
		}
		w.font()
	case "i", "em":
		w.italic++
		w.font()
	case "br":
		if w.table != nil {
			w.text(" ")
			return
		}
		w.start()
		w.pdf.Ln(letterLine)
		w.open, w.space = false, false
	case "table":
		w.block(2)
		w.table = &letterTable{}
	case "tr":
		if w.table != nil {
			w.table.rows = append(w.table.rows, nil)
		}
	case "td":
		w.addCell(false)
	}
}

func (w *letterWriter) closeTag(tag string) {
	switch tag {
	case "h1", "h2", "h3", "h4":
		w.block(1.5)
		w.size = letterSize
		w.bold--
		w.pdf.SetTextColor(25, 25, 25)
		w.font()
	case "p", "div":
		if w.table == nil {
			w.block(3)
		}
	case "ul", "ol":
		if n := len(w.lists); n > 0 {
			w.block(0)
			w.lists = w.lists[:n-1]
			w.pdf.SetLeftMargin(letterMargin + 7*float64(n-1))
			w.pdf.SetX(letterMargin + 7*float64(n-1))
			if n == 1 {
				w.gap = max(w.gap, 3)
			}
		}
	case "li":
		w.block(0.8)
	case "b", "strong", "th":
		w.bold--
		w.font()
		if tag == "th" && w.table != nil {
			w.table.cell = nil
		}
	case "i", "em":
		w.italic--
		w.font()
	case "td":
		if w.table != nil {
			w.table.cell = nil
		}
	case "table":
		if w.table != nil {
			w.printTable()
		}
	}
}

// item starts a list item: the mark hangs left of the text, so a long item lines up under itself.
func (w *letterWriter) item() {
	w.block(0)
	w.start()
	n := len(w.lists)
	if n == 0 {
		return
	}
	list := &w.lists[n-1]
	list.items++
	mark := "\u2022"
	if list.ordered {
		mark = strconv.Itoa(list.items) + "."
	}
	x := letterMargin + 7*float64(n)
	w.pdf.SetX(x - 5)
	w.pdf.CellFormat(5, letterLine, w.tr(mark), "", 0, "L", false, 0, "")
	w.pdf.SetX(x)
}

func (w *letterWriter) addCell(header bool) {
	if w.table == nil || len(w.table.rows) == 0 {
		return
	}
	last := len(w.table.rows) - 1
	w.table.rows[last] = append(w.table.rows[last], letterCell{header: header})
	row := w.table.rows[last]
	w.table.cell = &row[len(row)-1]
}

// printTable prints the rows collected. A table of two columns is a list of facts, so its first
// column is the narrower one.
func (w *letterWriter) printTable() {
	rows := w.table.rows
	w.table = nil
	cols := 0
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	if cols == 0 {
		return
	}
	w.start()
	pageW, pageH := w.pdf.GetPageSize()
	full := pageW - 2*letterMargin
	widths := make([]float64, cols)
	for i := range widths {
		widths[i] = full / float64(cols)
	}
	if cols == 2 {
		widths[0], widths[1] = full*0.36, full*0.64
	}
	const pad = 1.7
	w.pdf.SetDrawColor(215, 215, 215)
	w.pdf.SetLineWidth(0.2)
	for _, r := range rows {
		height := 0.0
		lines := make([][][]byte, len(r))
		for i, c := range r {
			w.cellFont(c)
			lines[i] = w.pdf.SplitLines([]byte(w.tr(strings.TrimSpace(oneSpace(c.text)))), widths[i]-2)
			height = max(height, float64(max(len(lines[i]), 1))*letterLine+2*pad)
		}
		if w.pdf.GetY()+height > pageH-18 {
			w.pdf.AddPage()
		}
		y, x := w.pdf.GetY(), letterMargin
		for i, c := range r {
			w.cellFont(c)
			for j, line := range lines[i] {
				w.pdf.SetXY(x, y+pad+float64(j)*letterLine)
				w.pdf.CellFormat(widths[i], letterLine, string(line), "", 0, "L", false, 0, "")
			}
			x += widths[i]
		}
		w.pdf.Line(letterMargin, y+height, letterMargin+full, y+height)
		w.pdf.SetXY(letterMargin, y+height)
	}
	w.pdf.SetTextColor(25, 25, 25)
	w.gap, w.open = 5, false
}

func (w *letterWriter) cellFont(c letterCell) {
	style := ""
	w.pdf.SetTextColor(80, 80, 80)
	if c.bold || c.header {
		style = "B"
		w.pdf.SetTextColor(25, 25, 25)
	}
	w.pdf.SetFont("Helvetica", style, letterSize-0.5)
}

// signatures draws the signature blocks side by side, together on one page.
func (w *letterWriter) signatures(signers []LetterSigner) {
	if len(signers) == 0 {
		return
	}
	pdf := w.pdf
	pageW, pageH := pdf.GetPageSize()
	if pdf.GetY() > pageH-68 {
		pdf.AddPage()
	}
	pdf.SetLeftMargin(letterMargin)
	pdf.Ln(8)
	top := pdf.GetY()
	width := (pageW - 2*letterMargin - 12) / 2
	for i, s := range signers {
		x := letterMargin + float64(i%2)*(width+12)
		if i > 0 && i%2 == 0 {
			top = pdf.GetY() + 10
		}
		pdf.SetXY(x, top)
		pdf.SetFont("Helvetica", "B", 9.5)
		pdf.SetTextColor(40, 40, 40)
		pdf.CellFormat(width, 5, w.tr(s.For), "", 0, "L", false, 0, "")
		w.signatureImage(s.Signature, fmt.Sprintf("signature-%d", i), x, top+6, width)
		pdf.SetDrawColor(120, 120, 120)
		pdf.SetLineWidth(0.3)
		pdf.Line(x, top+21, x+width, top+21)
		y := top + 22
		for _, f := range [][2]string{{"Name", s.Name}, {"Position", s.Position}, {"Date", s.Date}} {
			pdf.SetXY(x, y)
			pdf.SetFont("Helvetica", "", 9)
			pdf.SetTextColor(90, 90, 90)
			pdf.CellFormat(17, 5, w.tr(f[0]+":"), "", 0, "L", false, 0, "")
			if strings.TrimSpace(f[1]) == "" {
				pdf.SetDrawColor(190, 190, 190)
				pdf.SetLineWidth(0.2)
				pdf.Line(x+17, y+4.3, x+width, y+4.3)
			} else {
				pdf.SetFont("Helvetica", "B", 9)
				pdf.SetTextColor(40, 40, 40)
				pdf.CellFormat(width-17, 5, w.tr(f[1]), "", 0, "L", false, 0, "")
			}
			y += 5.5
		}
		pdf.SetXY(letterMargin, y)
	}
}

func (w *letterWriter) signatureImage(png []byte, name string, x, y, width float64) {
	if len(png) == 0 {
		return
	}
	opt := fpdf.ImageOptions{ImageType: "PNG"}
	info := w.pdf.RegisterImageOptionsReader(name, opt, bytes.NewReader(png))
	if info != nil && info.Height() > 0 && w.pdf.Ok() {
		h := 14.0
		iw := h * info.Width() / info.Height()
		if iw > width {
			iw, h = width, width*info.Height()/info.Width()
		}
		w.pdf.ImageOptions(name, x, y+14-h, iw, h, false, opt, 0, "")
	}
	w.pdf.ClearError()
}

// oneSpace turns every run of white space into one space, at the ends too.
func oneSpace(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' || r == '\u00a0' {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

// letterColour reads "#rrggbb" or "#rgb"; anything else gives a dark slate.
func letterColour(hex string) (r, g, b int) {
	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	n, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || len(hex) != 6 {
		return 51, 65, 85
	}
	return int(n >> 16), int(n >> 8 & 255), int(n & 255)
}
