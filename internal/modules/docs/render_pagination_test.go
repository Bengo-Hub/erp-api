package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/go-pdf/fpdf"
	"github.com/shopspring/decimal"
)

// testPainter is a painter on a fresh A4 page set up like renderPDF, counting every automatic page
// break fpdf takes. drawItems must page by hand, so a correct render never takes one.
func testPainter(t *testing.T) (*painter, *int) {
	t.Helper()
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(margin, 12, margin)
	pdf.SetAutoPageBreak(true, autoBreakMargin)
	autoBreaks := 0
	pdf.SetAcceptPageBreakFunc(func() bool { autoBreaks++; return true })
	p := newPainter(pdf, newPalette(""))
	pdf.AddPage()
	return p, &autoBreaks
}

func longLines(n int) []DocumentLine {
	out := make([]DocumentLine, n)
	for i := range out {
		desc := fmt.Sprintf("Item %d", i+1)
		if i%4 == 0 {
			desc = fmt.Sprintf("Item %d, a long description that wraps onto a second line in the description column of the table", i+1)
		}
		out[i] = DocumentLine{
			Description: desc,
			Quantity:    decimal.NewFromInt(3),
			UnitPrice:   decimal.NewFromInt(380),
			TaxRate:     decimal.NewFromInt(16),
			LineTotal:   decimal.NewFromInt(1140),
		}
	}
	return out
}

// A long row near the page foot broke over the page: its description moved to the next page while
// the number, quantity, rate and amount printed at the old row top, over the new page's footer
// (the same bug as treasury-api 163caf8b). Starting the table at every height down the first page,
// no row may take an automatic break.
func TestDrawItems_RowsNeverStraddleAPage(t *testing.T) {
	for start := 120.0; start < pageBodyBottom; start += 3.7 {
		p, autoBreaks := testPainter(t)
		d := &Document{Currency: "KES", Lines: longLines(21)}
		end := p.drawItems(d, start)
		if *autoBreaks != 0 {
			t.Fatalf("table starting at y=%.1f: %d automatic page break(s) split a row", start, *autoBreaks)
		}
		if end > pageBodyBottom+2.0 { // the last row's hairline sits 2 mm under its text
			t.Fatalf("table starting at y=%.1f ends at %.1f, past the page body %.1f", start, end, pageBodyBottom)
		}
		if p.pdf.PageNo() < 2 {
			t.Fatalf("table starting at y=%.1f should continue on page 2", start)
		}
	}
}

// A row taller than a whole page still flows over the break without an error, its figures drawn
// back on the page where the row starts.
func TestDrawItems_OversizedRowKeepsFiguresOnFirstPage(t *testing.T) {
	p, _ := testPainter(t)
	d := &Document{Currency: "KES", Lines: []DocumentLine{{
		Description: strings.Repeat("A very long description that keeps wrapping. ", 400),
		Quantity:    decimal.NewFromInt(1), UnitPrice: decimal.NewFromInt(5), LineTotal: decimal.NewFromInt(5),
	}}}
	p.drawItems(d, 60)
	if p.pdf.PageNo() < 2 {
		t.Fatal("the oversized row should flow onto a second page")
	}
	if p.pdf.Err() {
		t.Fatalf("pdf error: %v", p.pdf.Error())
	}
}

// Totals and the lower boxes move whole to a new page when they would cross the page foot.
func TestRoomForMovesABlockWhole(t *testing.T) {
	p, _ := testPainter(t)
	d := &Document{Currency: "KES", TaxAmount: decimal.NewFromInt(16), Notes: "Thank you"}
	if h := totalsHeight(d); h != totalsFirstRow+totalsRow+totalsBar {
		t.Fatalf("totals height %.1f", h)
	}
	if h := lowerBlocksHeight(d); h != lowerBlockH {
		t.Fatalf("lower blocks height %.1f", h)
	}
	if h := lowerBlocksHeight(&Document{}); h != 0 {
		t.Fatalf("no lower blocks, height %.1f", h)
	}
	if y := p.roomFor(100, 20); y != 100 || p.pdf.PageNo() != 1 {
		t.Fatalf("a block that fits stays: y=%.1f page=%d", y, p.pdf.PageNo())
	}
	if y := p.roomFor(pageBodyBottom-5, totalsHeight(d)); y != continuedTopY || p.pdf.PageNo() != 2 {
		t.Fatalf("a block that does not fit moves: y=%.1f page=%d", y, p.pdf.PageNo())
	}
}
