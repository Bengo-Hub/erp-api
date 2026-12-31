package docs

import (
	"bytes"
	"strings"

	"github.com/go-pdf/fpdf"
)

// lowerBlockH is the height of each lower box (bank details, notes and terms).
const lowerBlockH = 30.0

// lowerBlocksShown reports which lower boxes drawLowerBlocks draws for d. A payslip names the bank
// account among the employee's details already.
func lowerBlocksShown(d *Document) (bank, notes bool) {
	return d.BankDetails != nil && !d.BankDetails.IsEmpty() && d.Type != DocTypePayslip, d.Notes != "" || d.Terms != ""
}

// lowerBlocksHeight is the height drawLowerBlocks prints for d (0 when it draws nothing), so the
// boxes can move whole to a new page.
func lowerBlocksHeight(d *Document) float64 {
	if bank, notes := lowerBlocksShown(d); bank || notes {
		return lowerBlockH
	}
	return 0
}

// drawLowerBlocks renders the side-by-side detail boxes beneath the body. For
// payslips it shows the employee Bank Details (when present) + Notes & Terms; the
// report body uses neither. Boxes are only drawn when they have content. Returns the
// y below the taller box (or unchanged when nothing is rendered).
func (p *painter) drawLowerBlocks(d *Document, lY float64) float64 {
	bw := (contentW - 6.0) / 2
	bx2 := leftX + bw + 6.0
	lowH := lowerBlockH

	hasBank, hasNotes := lowerBlocksShown(d)
	if !hasBank && !hasNotes {
		return lY
	}

	if hasBank {
		x := leftX
		if !hasNotes {
			x = leftX
		}
		p.box(x, lY, bw, lowH)
		p.text(x+3, lY+3.0, "PAID TO ACCOUNT", "B", 8, p.pal.blue)
		p.bankRows(x+3, lY+7.5, d.BankDetails)
	}
	if hasNotes {
		x := bx2
		if !hasBank {
			x = leftX
		}
		p.box(x, lY, bw, lowH)
		p.text(x+3, lY+3.0, "NOTES & TERMS", "B", 8, p.pal.blue)
		y := lY + 7.5
		for _, n := range notesLines(d) {
			y = p.multiCell(x+3, y, bw-6, 3.8, "•  "+n, "", 8.6, p.pal.grey) + 1.0
		}
	}
	return lY + lowH
}

// drawSignatures renders the Prepared By / Approved By signature lines.
func (p *painter) drawSignatures(d *Document, sY float64) float64 {
	sigW := 80.0
	leftRole, rightRole := "Prepared By", "Approved By"
	p.drawSignatureImage("sig-prepared", leftX, sY, sigW, d.PreparedBySignature)
	p.drawSignatureImage("sig-approved", rightX-sigW, sY, sigW, d.ApprovedBySignature)
	p.drawSig(leftX, sY, sigW, leftRole, d.PreparedBy)
	p.drawSig(rightX-sigW, sY, sigW, rightRole, d.ApprovedBy)
	return sY
}

// Signature image box above a signature line (mm).
const (
	sigImageMaxH = 11.0
	sigImageMaxW = 45.0
)

// drawSignatureImage draws a saved signature PNG sitting on the line at sY, scaled to fit the box
// and keeping its aspect ratio. Anything it cannot read is skipped without failing the document:
// the line simply stays blank.
func (p *painter) drawSignatureImage(name string, x, sY, sigW float64, png []byte) {
	if len(png) == 0 || p.pdf.Err() {
		return
	}
	info := p.pdf.RegisterImageOptionsReader(name, fpdf.ImageOptions{ImageType: "PNG"}, bytes.NewReader(png))
	if p.pdf.Err() || info == nil {
		p.pdf.ClearError()
		return
	}
	iw, ih := info.Width(), info.Height()
	if iw <= 0 || ih <= 0 {
		return
	}
	h := sigImageMaxH
	w := iw * h / ih
	maxW := sigImageMaxW
	if sigW < maxW {
		maxW = sigW
	}
	if w > maxW {
		w = maxW
		h = ih * w / iw
	}
	p.pdf.ImageOptions(name, x+2, sY-h-0.5, w, h, false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "")
}

func (p *painter) drawSig(x, sY, sigW float64, role, name string) {
	p.setDraw(p.pal.navy)
	p.pdf.SetLineWidth(0.5)
	p.pdf.Line(x, sY, x+sigW, sY)
	label := role + " — "
	p.pdf.SetFont("Helvetica", "", 9)
	p.setText(p.pal.grey)
	p.pdf.SetXY(x, sY+1.5)
	p.pdf.CellFormat(0, 4, p.tr(label), "", 0, "L", false, 0, "")
	if name != "" {
		w := p.pdf.GetStringWidth(p.tr(label))
		p.pdf.SetFont("Helvetica", "B", 9.6)
		p.setText(p.pal.navy)
		p.pdf.SetXY(x+w, sY+1.5)
		p.pdf.CellFormat(0, 4, p.tr(name), "", 0, "L", false, 0, "")
	}
}

// drawFooter renders the closing disclaimer line(s).
func (p *painter) drawFooter(d *Document, fY float64) {
	p.setDraw(p.pal.line)
	p.pdf.SetLineWidth(0.2)
	p.pdf.Line(leftX, fY, rightX, fY)

	p.pdf.SetFont("Helvetica", "", 8.3)
	p.setText(p.pal.muted)
	p.pdf.SetXY(leftX, fY+2.0)
	name := ifEmpty(d.TenantName, "the issuer")
	p.pdf.CellFormat(contentW, 4, p.tr(footerLead(d.Type, name)), "", 1, "C", false, 0, "")
	if meta := footerMeta(d); meta != "" {
		p.pdf.SetX(leftX)
		p.pdf.CellFormat(contentW, 4, p.tr(meta), "", 1, "C", false, 0, "")
	}
}

// ── small block helpers ───────────────────────────────────────────────────────

// kvIf prints a key/value pair only when v is non-empty, advancing y by 4mm.
func (p *painter) kvIf(x, y float64, k, v string) float64 {
	if v == "" {
		return y
	}
	p.kv(x, y, k, v)
	return y + 4.0
}

func (p *painter) bankRows(x, y float64, bd *BankDetails) {
	y = p.kvIf(x, y, "Bank", bd.BankName)
	y = p.kvIf(x, y, "Branch / IBAN", bd.BranchCode)
	y = p.kvIf(x, y, "Account Name", bd.AccountName)
	_ = p.kvIf(x, y, "Account No", bd.AccountNumber)
}

func footerLead(t DocType, name string) string {
	switch t {
	case DocTypePaymentVoucher:
		return "This voucher is issued by " + name + " and is strictly confidential."
	default:
		return "This payslip is issued by " + name + " and is strictly confidential."
	}
}

func footerMeta(d *Document) string {
	parts := []string{}
	if addr := strings.Join(companyAddressLines(d), ", "); addr != "" {
		parts = append(parts, addr)
	}
	if d.TaxPIN != "" {
		parts = append(parts, "Tax PIN: "+d.TaxPIN)
	}
	if d.Tagline != "" {
		parts = append(parts, d.Tagline)
	}
	return strings.Join(parts, "  |  ")
}
