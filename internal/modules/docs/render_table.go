package docs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Bengo-Hub/erp-api/internal/modules/docs/builders"
)

// drawPayslipBody renders the payslip: earnings beside deductions, the "Net Pay" bar with the amount
// in words, then the lists that explain the pay (tax relief, benefits not paid in cash, what the
// company pays on top, what is left for later). Every block moves whole to a new page when it no longer
// fits. Returns the y below the last one.
func (p *painter) drawPayslipBody(d *Document, top float64) float64 {
	top = p.drawAmountPair(d, top,
		AmountList{Title: "EARNINGS", Rows: d.Earnings}, AmountList{Title: "DEDUCTIONS", Rows: d.Deductions}, true)

	// Net Pay grand-total bar (full width) and the amount-in-words band.
	words := builders.AmountInWords(d.Currency, d.TotalAmount)
	const (
		labelW = 30.0
		availW = contentW - labelW - 8.0
		lineH  = 3.6
		barH   = 10.0
	)
	bandH := maxF(8.0, p.wrappedHeight(words, "B", 8, availW, lineH)+4.0)
	gtY := p.roomFor(top+4.0, barH+3.0+bandH)
	p.gradient(leftX, gtY, contentW, barH, 1.4, p.pal.blue, p.pal.navy)
	p.text(leftX+5, gtY+3.6, grandTotalLabel(d), "B", 13, p.pal.white)
	p.textR(rightX-5, gtY+3.6, money(d.Currency, d.TotalAmount), "B", 14, p.pal.white)
	wY := gtY + barH + 3.0
	p.setFill(p.pal.lightBlue)
	p.pdf.RoundedRect(leftX, wY, contentW, bandH, 1.2, "1234", "F")
	p.text(leftX+4, wY+2.6, "Net Pay in Words:", "B", 8, p.pal.muted)
	p.multiCell(leftX+labelW+2, wY+2.0, availW, lineH, words, "B", 8, p.pal.navy)
	y := wY + bandH

	for i := 0; i < len(d.PayNotes); i += 2 {
		var right AmountList
		if i+1 < len(d.PayNotes) {
			right = d.PayNotes[i+1]
		}
		y = p.drawAmountPair(d, y+4.0, d.PayNotes[i], right, false)
	}
	return y
}

// drawAmountPair renders two amount cards beside each other. What does not fit on the page carries on
// on the next one. A card without a title is left out. Returns the y below the taller one.
func (p *painter) drawAmountPair(d *Document, top float64, left, right AmountList, totals bool) float64 {
	const gap = 6.0
	w := (contentW - gap) / 2
	cards := [2]amountCard{newAmountCard(left, totals), newAmountCard(right, totals)}
	draw := func(top float64) {
		p.drawAmountCard(leftX, top, w, currencyCode(d.Currency), cards[0])
		p.drawAmountCard(leftX+w+gap, top, w, currencyCode(d.Currency), cards[1])
	}
	height := func() float64 { return maxF(p.amountCardHeight(w, cards[0]), p.amountCardHeight(w, cards[1])) }
	// A pair that does not fit is divided when it is longer than a page or a good part of this page is
	// still free; otherwise it moves whole.
	const worthFilling = 60.0
	divide := func(h float64) bool {
		return h > pageBodyBottom-continuedTopY || (top+h > pageBodyBottom && pageBodyBottom-top >= worthFilling)
	}
	h := height()
	for divide(h) && len(cards[0].rows)+len(cards[1].rows) > 1 {
		var rest [2]amountCard
		for i := range cards {
			cards[i], rest[i] = p.splitAmountCard(w, cards[i], pageBodyBottom-top)
		}
		draw(top)
		p.pdf.AddPage()
		cards, top = rest, continuedTopY
		h = height()
	}
	top = p.roomFor(top, h)
	draw(top)
	return top + h
}

// drawPayDetails writes how the salary is paid and the person's statutory numbers into the box beside
// their name. What is not known is left out, and a value too long for its line carries on below it.
// Returns the y below the last line.
func (p *painter) drawPayDetails(d *Document, x, y, w float64) float64 {
	const rowH, lineH, labelW = 4.9, 3.5, 19.0
	put := func(x, w float64, label, value string) float64 {
		p.text(x, y, label, "B", 7.5, p.pal.muted)
		return p.textWrapped(x+labelW, y, w-labelW, lineH, value, "", 8, p.pal.navy) + rowH - lineH
	}
	line := func(label, value string) {
		if value != "" {
			y = put(x, w, label, value)
		}
	}
	fitsHalf := func(value string) bool {
		p.pdf.SetFont("Helvetica", "", 8)
		return len(p.splitText(p.tr(value), w/2-labelW)) < 2
	}
	paid := []string{d.EmployeePaymentMode}
	if d.BankDetails != nil {
		paid = append(paid, d.BankDetails.BankName, d.BankDetails.BranchCode)
	}
	line("Paid by", strings.Join(slices.DeleteFunc(paid, func(s string) bool { return s == "" }), ", "))
	if d.BankDetails != nil {
		line("Account", d.BankDetails.AccountNumber)
	}
	numbers := slices.DeleteFunc([][2]string{
		{"National ID", d.EmployeeNationalID}, {"SHIF", d.EmployeeShif}, {"NSSF", d.EmployeeNssf}, {"Region", d.EmployeeRegion},
	}, func(n [2]string) bool { return n[1] == "" })
	// Two numbers share a line when both fit their half of it.
	for i := 0; i < len(numbers); i++ {
		n := numbers[i]
		if i+1 < len(numbers) && fitsHalf(n[1]) && fitsHalf(numbers[i+1][1]) {
			put(x+w/2, w/2, numbers[i+1][0], numbers[i+1][1])
			y = put(x, w/2, n[0], n[1])
			i++
			continue
		}
		line(n[0], n[1])
	}
	line("Department", d.EmployeeDepartment)
	return y
}

// Amount card geometry (mm), shared by drawAmountCard and its measurement.
const (
	amountHeadH  = 7.4
	amountTotalH = 7.4
	amountLineH  = 3.9  // one line of a label
	amountPadY   = 2.1  // around the label
	amountFigure = 26.0 // kept free for the figure on the right
)

// amountRowHeight is the height of a row: a long label wraps instead of running into the figure.
func (p *painter) amountRowHeight(w float64, label string) float64 {
	return p.wrappedHeight(label, "", 9, w-4.0-amountFigure, amountLineH) + amountPadY
}

// amountCard is a list as it is printed: its title, its rows and, when the list has one, its total.
type amountCard struct {
	title, total string
	rows         []AmountRow
}

func newAmountCard(list AmountList, total bool) amountCard {
	c := amountCard{title: list.Title, rows: list.Rows}
	if total {
		c.total = builders.FormatFloat(amountSum(list.Rows).InexactFloat64())
	}
	return c
}

// amountCardHeight is the height drawAmountCard prints for a card (0 without a title).
func (p *painter) amountCardHeight(w float64, c amountCard) float64 {
	if c.title == "" {
		return 0
	}
	h := amountHeadH
	for _, r := range c.rows {
		h += p.amountRowHeight(w, r.Label)
	}
	if c.total != "" {
		h += amountTotalH
	}
	return h
}

// splitAmountCard divides a card into what fits the room left on the page and the rest, which keeps
// the total and at least one row above it. Either part is empty when the other holds the whole card.
func (p *painter) splitAmountCard(w float64, c amountCard, room float64) (fits, rest amountCard) {
	if p.amountCardHeight(w, c) <= room {
		return c, amountCard{}
	}
	n := 0
	for used := amountHeadH; n < len(c.rows)-1; n++ {
		if used += p.amountRowHeight(w, c.rows[n].Label); used > room {
			break
		}
	}
	if n == 0 && len(c.rows) > 1 && room >= pageBodyBottom-continuedTopY {
		n = 1 // one text longer than a whole page: print it, or the list would never end
	}
	if n == 0 {
		return amountCard{}, c
	}
	fits, rest = amountCard{title: c.title, rows: c.rows[:n]}, amountCard{title: c.title, total: c.total, rows: c.rows[n:]}
	if !strings.HasSuffix(rest.title, continuedMark) {
		rest.title += continuedMark
	}
	return fits, rest
}

const continuedMark = " (CONTINUED)"

// drawAmountCard renders a titled card with a row per amount and, when it has one, the total.
func (p *painter) drawAmountCard(x, top, w float64, cur string, c amountCard) {
	if c.title == "" {
		return
	}
	p.setFill(p.pal.navy)
	p.pdf.RoundedRect(x, top, w, amountHeadH, 1.6, "12", "F")
	p.text(x+3, top+2.7, c.title, "B", 8.5, p.pal.white)
	p.textR(x+w-3, top+2.7, "AMOUNT ("+cur+")", "B", 7.5, p.pal.white)

	ry := top + amountHeadH
	for i, r := range c.rows {
		h := p.amountRowHeight(w, r.Label)
		if i%2 == 1 {
			p.setFill(p.pal.lightBlue)
			p.pdf.Rect(x, ry, w, h, "F")
		}
		p.multiCell(x+2, ry+1.2, w-4.0-amountFigure, amountLineH, r.Label, "", 9, p.pal.ink)
		p.textR(x+w-3, ry+1.6, builders.FormatFloat(r.Amount.InexactFloat64()), "", 9, p.pal.ink)
		ry += h
	}
	if c.total != "" {
		p.setFill(p.pal.lightBlue)
		p.pdf.RoundedRect(x, ry, w, amountTotalH, 1.6, "34", "F")
		p.text(x+3, ry+2.4, "Total", "B", 9, p.pal.grey)
		p.textR(x+w-3, ry+2.4, c.total, "B", 9.5, p.pal.navy)
		ry += amountTotalH
	}
	p.box(x, top, w, ry-top)
}

// drawItems renders the generic line-item table (kept for the shared base pipeline).
func (p *painter) drawItems(d *Document, ty float64) float64 {
	colNum := 9.0
	colAmt := 30.0
	colTax := 15.0
	colRate := 26.0
	colQty := 16.0
	colDesc := contentW - colNum - colAmt - colTax - colRate - colQty

	xNum := leftX
	xDesc := xNum + colNum
	xQtyR := xDesc + colDesc + colQty
	xRateR := xQtyR + colRate
	xTaxR := xRateR + colTax
	xAmtR := rightX

	// Header bar, repeated at the top of every page the table continues onto.
	drawHeaderBar := func(ty float64) {
		p.setFill(p.pal.navy)
		p.pdf.Rect(leftX, ty, contentW, 8.0, "F")
		p.text(xNum+2, ty+2.7, "#", "B", 8, p.pal.white)
		p.text(xDesc+1, ty+2.7, "DESCRIPTION", "B", 8, p.pal.white)
		p.textR(xQtyR-1, ty+2.7, "QTY", "B", 8, p.pal.white)
		p.textR(xRateR-1, ty+2.7, "RATE", "B", 8, p.pal.white)
		p.textR(xTaxR-1, ty+2.7, "TAX%", "B", 8, p.pal.white)
		p.textR(xAmtR-2, ty+2.7, "AMOUNT ("+currencyCode(d.Currency)+")", "B", 8, p.pal.white)
	}

	// A row never straddles a page. fpdf's auto break carried a long description onto the next
	// page while the number, quantity, rate and amount, drawn at the row's first y, printed over
	// the new page's footer (ported from treasury-api 163caf8b). A row that does not fit starts a
	// new page under a repeated header bar; the header moves with the first row.
	rowH := func(i int) float64 {
		return p.wrappedHeight(d.Lines[i].Description, "B", 9.3, colDesc-2, itemTitleLineH)
	}
	if len(d.Lines) > 0 {
		ty = p.roomFor(ty, 8.0+itemRowPadTop+rowH(0))
	}
	drawHeaderBar(ty)
	ry := ty + 8.0
	for i, it := range d.Lines {
		if i > 0 {
			if h := itemRowPadTop + rowH(i); ry+h > pageBodyBottom && h < pageBodyBottom-continuedTopY-8.0 {
				p.pdf.AddPage()
				drawHeaderBar(continuedTopY)
				ry = continuedTopY + 8.0
			}
		}
		rowTop := ry + itemRowPadTop
		rowPage := p.pdf.PageNo()
		endY := p.multiCell(xDesc+1, rowTop, colDesc-2, itemTitleLineH, it.Description, "B", 9.3, p.pal.navy)
		// Only a description taller than a whole page still flows over a break; its figures stay
		// beside its first line instead of following the text onto the next page.
		endPage := p.pdf.PageNo()
		if endPage != rowPage {
			p.pdf.SetPage(rowPage)
		}
		p.text(xNum+2, rowTop, fmt.Sprintf("%d", i+1), "", 9.3, p.pal.ink)
		p.textR(xQtyR-1, rowTop, trimDecimal(it.Quantity), "", 9.3, p.pal.ink)
		p.textR(xRateR-1, rowTop, builders.FormatFloat(it.UnitPrice.InexactFloat64()), "", 9.3, p.pal.ink)
		p.textR(xTaxR-1, rowTop, it.TaxRate.StringFixed(0)+"%", "", 9.3, p.pal.muted)
		p.textR(xAmtR-2, rowTop, builders.FormatFloat(it.LineTotal.InexactFloat64()), "B", 9.3, p.pal.ink)
		if endPage != rowPage {
			p.pdf.SetPage(endPage)
		}
		ry = endY + 2.0
		p.hline(leftX, ry, rightX)
	}
	return ry
}

// Line-item row geometry, shared by drawItems and its measurement so the measured height is the
// drawn height.
const (
	itemRowPadTop  = 2.5 // from the row's top hairline to its first text line
	itemTitleLineH = 4.0 // description line height
)

// wrappedHeight is how tall MultiCell prints s at width w: its wrapped line count times lineH.
func (p *painter) wrappedHeight(s, font string, sz, w, lineH float64) float64 {
	p.pdf.SetFont("Helvetica", font, sz)
	n := len(p.splitText(p.tr(s), w))
	if n < 1 {
		n = 1
	}
	return float64(n) * lineH
}

// Totals stack geometry, shared by drawTotals and totalsHeight.
const (
	totalsFirstRow = 8.3  // subtotal box and its gap
	totalsRow      = 6.5  // the tax row
	totalsBar      = 10.0 // the 9 mm grand-total bar and the 1 mm gap above it
)

// totalsHeight is the height drawTotals prints for d, so the block can move whole to a new page.
func totalsHeight(d *Document) float64 {
	h := totalsFirstRow + totalsBar
	if !d.TaxAmount.IsZero() {
		h += totalsRow
	}
	return h
}

// drawTotals renders the subtotal/tax stack and the gradient grand total.
func (p *painter) drawTotals(d *Document, top float64) float64 {
	tlW := 92.0
	tlX := rightX - tlW

	y := top
	p.setFill(p.pal.lightBlue)
	p.pdf.RoundedRect(tlX, y, tlW, 7.5, 1.2, "1234", "F")
	p.text(tlX+4, y+2.6, "Subtotal", "", 10, p.pal.grey)
	p.textR(rightX-4, y+2.6, money(d.Currency, d.Subtotal), "B", 10, p.pal.navy)
	y += totalsFirstRow

	if !d.TaxAmount.IsZero() {
		p.text(tlX+4, y+1.0, "Tax", "", 10, p.pal.grey)
		p.textR(rightX-4, y+1.0, money(d.Currency, d.TaxAmount), "B", 10, p.pal.navy)
		y += totalsRow
	}

	gtY := y + 1.0
	p.gradient(tlX, gtY, tlW, 9.0, 1.4, p.pal.blue, p.pal.navy)
	p.text(tlX+4, gtY+3.2, grandTotalLabel(d), "B", 12, p.pal.white)
	p.textR(rightX-4, gtY+3.2, money(d.Currency, d.TotalAmount), "B", 12.5, p.pal.white)
	return gtY + 9.0
}
