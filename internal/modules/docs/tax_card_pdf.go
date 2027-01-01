package docs

import (
	"bytes"
	"fmt"
	"strconv"
	"time"

	"github.com/go-pdf/fpdf"
)

// TaxCardForm is one person's tax deduction card on KRA's form P9A. The amounts are text, ready to print.
type TaxCardForm struct {
	Year                  int
	Employer, EmployerPIN string
	// MainName is the surname, as KRA's form asks for it apart from the other names.
	MainName, OtherNames, EmployeePIN string

	Months [12]TaxCardLine
	Total  TaxCardLine
	// PensionLimit is the fixed monthly amount above column E3, like "30,000".
	PensionLimit string
	// Note is printed under the table, for what the form has no column for.
	Note string
	// Draft says what is missing. A card that has it is marked as not to be filed.
	Draft string
}

// TaxCardLine holds columns A to O; E is E1, E2 and E3.
type TaxCardLine [17]string

// taxCardColumns are the headings of KRA's form, line by line.
var taxCardColumns = [17]struct {
	title  []string
	letter string
}{
	{[]string{"Basic", "Salary"}, "A"},
	{[]string{"Benefits-", "NonCash"}, "B"},
	{[]string{"Value of", "Quarters"}, "C"},
	{[]string{"Total", "Gross Pay"}, "D"},
	{nil, "E1"}, {nil, "E2"}, {nil, "E3"},
	{[]string{"Affordable", "Housing", "Levy (AHL)"}, "F"},
	{[]string{"Social Health", "Insurance", "Fund (SHIF)"}, "G"},
	{[]string{"Post", "Retirement", "Medical Fund", "(PRMF)"}, "H"},
	{[]string{"Owner-", "Occupied", "Interest"}, "I"},
	{[]string{"Total", "Deductions", "(Lower of E", "+F+G+H+I)"}, "J"},
	{[]string{"Chargeable", "Pay", "(D-J)"}, "K"},
	{[]string{"Tax", "Charged"}, "L"},
	{[]string{"Personal", "Relief"}, "M"},
	{[]string{"Insurance", "Relief"}, "N"},
	{[]string{"PAYE Tax", "(L-M-N)"}, "O"},
}

// The notes of the form, left and right half.
var taxCardNotes = [2][]string{{
	"IMPORTANT",
	"1. Use P9A",
	"   (a) For all liable employees and where director/employee received Benefits in addition to cash emoluments",
	"   (b) Where an employee is eligible to deduction on owner occupier interest",
	"   (c) Where an employee contributes to a post retirement medical fund",
	"2. (a) Deductible interest in respect of any month prior to December 2024 must not exceed Kshs. 25,000/= and",
	"       commencing December 2024 must not exceed 30,000/=",
	"   (b) Deductible pension contribution in respect of any month prior to December 2024 must not exceed",
	"       Kshs. 20,000/= and commencing December 2024 must not exceed 30,000/=",
}, {
	"   (c) Deductible contribution to a post retirement medical fund in respect of any month is effective from",
	"       December 2024, must not exceed Kshs. 15,000/=",
	"   (d) Deductible contribution to the Social Health Insurance Fund (SHIF) and deductions made towards",
	"       Affordable Housing Levy (AHL) are effective December 2024",
	"   (e) Personal Relief is Kshs. 2,400 per month or 28,800 per year",
	"   (f) Insurance Relief is 15% of the Premium up to a maximum of Kshs. 5,000 per month or Kshs. 60,000 per year",
	"Attach (i) Photostat copy of interest certificate and statement of account from the Financial Institution",
	"       (ii) The DECLARATION duly signed by the employee",
}}

// TaxCardPDF prints a card on one landscape page.
func TaxCardPDF(f TaxCardForm) ([]byte, error) {
	const (
		margin = 8.0
		month  = 17.0
		line   = 6.1
	)
	pdf := fpdf.New("L", "mm", "A4", "")
	pdf.SetMargins(margin, 8, margin)
	pdf.SetAutoPageBreak(false, 0)
	title := "Tax deduction card " + strconv.Itoa(f.Year)
	pdf.SetTitle(title, true)
	pdf.SetAuthor(f.Employer, true)
	pdf.AddPage()
	tr := fontText(pdf)
	pageW, _ := pdf.GetPageSize()
	width := pageW - 2*margin
	col := (width - month) / float64(len(taxCardColumns))

	// cell prints text in a box, in smaller type when it does not fit.
	cell := func(x, y, w, h float64, text, style string, size float64, border, align string) {
		text = tr(text)
		pdf.SetFont("Helvetica", style, size)
		for size > 4 && pdf.GetStringWidth(text) > w-1.2 {
			size -= 0.25
			pdf.SetFontSize(size)
		}
		pdf.SetXY(x, y)
		pdf.CellFormat(w, h, text, border, 0, align, false, 0, "")
	}

	pdf.SetDrawColor(70, 70, 70)
	pdf.SetLineWidth(0.15)
	cell(margin, 7, 40, 4, "APPENDIX 2A", "", 7.5, "", "L")
	cell(margin, 7, width, 5, "KENYA REVENUE AUTHORITY", "B", 11, "", "C")
	cell(margin, 12, width, 4, "DOMESTIC TAXES DEPARTMENT", "", 8.5, "", "C")
	cell(margin, 16.5, width, 5, "TAX DEDUCTION CARD YEAR "+strconv.Itoa(f.Year), "B", 10.5, "", "C")

	field := func(x, y, labelW, w float64, label, value string) {
		cell(x, y, labelW, 5, label, "", 8, "", "L")
		cell(x+labelW, y, w, 5, value, "B", 9, "B", "L")
	}
	right := margin + width - 92
	field(margin, 24, 42, 130, "Employer's Name", f.Employer)
	field(right, 24, 32, 60, "Employer's PIN", f.EmployerPIN)
	field(margin, 30, 42, 130, "Employee's Main Name", f.MainName)
	field(right, 30, 32, 60, "Employee's PIN", f.EmployeePIN)
	field(margin, 36, 42, 130, "Employee's Other Names", f.OtherNames)
	if f.Draft != "" {
		pdf.SetTextColor(180, 30, 30)
		cell(right-60, 36.5, 152, 5, "DRAFT, NOT FOR FILING. "+f.Draft, "B", 8, "", "R")
		pdf.SetTextColor(0, 0, 0)
	}

	// The heading: titles, then the letters. Column E has a title over its three parts.
	const top, titles, letters = 43.5, 15.0, 4.0
	box := func(x, w float64, lines []string, h float64) {
		pdf.Rect(x, top, w, h, "D")
		y := top + (h-3*float64(len(lines)))/2
		for _, l := range lines {
			cell(x, y, w, 3, l, "B", 6.2, "", "C")
			y += 3
		}
	}
	box(margin, month, []string{"MONTH"}, titles+letters)
	for i, c := range taxCardColumns {
		x := margin + month + float64(i)*col
		if c.title != nil {
			box(x, col, c.title, titles)
		}
		cell(x, top+titles, col, letters, c.letter, "B", 7, "1", "C")
	}
	e := margin + month + 4*col
	box(e, 3*col, []string{"Defined Contribution", "Retirement Scheme"}, titles/2)
	for i, lines := range [][]string{{"30% of A"}, {"Actual"}, {"Fixed", f.PensionLimit + " p.m."}} {
		x := e + float64(i)*col
		pdf.Rect(x, top+titles/2, col, titles/2, "D")
		for j, l := range lines {
			cell(x, top+titles/2+0.9+3*float64(j), col, 3, l, "", 6.2, "", "C")
		}
	}

	y := top + titles + letters
	row := func(name string, amounts TaxCardLine, style string, h float64) {
		cell(margin, y, month, h, name, style, 7.5, "1", "L")
		for i, a := range amounts {
			cell(margin+month+float64(i)*col, y, col, h, a, style, 7.2, "1", "R")
		}
		y += h
	}
	for i, m := range f.Months {
		row(time.Month(i+1).String(), m, "", line)
	}
	row("TOTAL", f.Total, "B", line+0.6)

	y += 2
	if f.Note != "" {
		cell(margin, y, width, 4, f.Note, "I", 7.5, "", "L")
	}
	y += 4.5
	cell(margin, y, 90, 4, "To be completed by Employer at end of year", "B", 8, "", "L")
	y += 5
	field(margin, y, 62, 45, "TOTAL CHARGEABLE PAY (COL. K) Kshs.", f.Total[12])
	field(right-15, y, 47, 60, "TOTAL TAX (COL. O) Kshs.", f.Total[16])
	y += 8
	for i, half := range taxCardNotes {
		for j, l := range half {
			style := ""
			if l == "IMPORTANT" {
				style = "B"
			}
			cell(margin+float64(i)*width/2, y+3.1*float64(j), width/2-2, 3.1, l, style, 6.3, "", "L")
		}
	}
	cell(margin, 202, width, 4, "P9A", "B", 7.5, "", "L")

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, fmt.Errorf("tax card pdf: %w", err)
	}
	return buf.Bytes(), nil
}
