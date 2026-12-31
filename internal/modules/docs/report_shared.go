package docs

import (
	"fmt"
	"slices"
	"strings"
	"time"

	sharedreports "github.com/Bengo-Hub/reports"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/modules/docs/builders"
)

// reportPDF renders a payroll report (statutory returns, schedules) through the platform's shared
// report engine, github.com/Bengo-Hub/reports, whose tables wrap a long cell inside its column
// instead of letting it run into the next one. Invoices, payslips and the other documents keep
// the local renderer.
func reportPDF(d *Document, logo []byte, logoType string) ([]byte, error) {
	r := &sharedreports.Report{
		Title:        d.ReportTitle,
		TenantName:   d.TenantName,
		Address:      d.TenantAddress,
		PrimaryColor: d.TenantPrimaryColor,
		LogoPNG:      logo,
		LogoType:     logoType,
		GeneratedAt:  orNow(d.GeneratedAt),
	}
	if d.DocNumber != "" {
		r.Meta = append(r.Meta, [2]string{"Document No", d.DocNumber})
	}
	if d.PeriodLabel != "" {
		r.Meta = append(r.Meta, [2]string{"Period", d.PeriodLabel})
	}
	widest := len(d.ReportColumns)
	switch {
	case len(d.Sheets) > 0:
		for _, sh := range d.Sheets {
			r.Sections = append(r.Sections, tableSection(sh.Name, sh.Columns, sh.Rows, sh.Totals))
			widest = max(widest, len(sh.Columns))
		}
	case d.ReportKeyColumns > 0 && widest > pageColumns:
		r.Sections = tableParts(d)
	default:
		r.Sections = append(r.Sections, tableSection("", d.ReportColumns, d.ReportRows, d.ReportTotals))
	}
	// Wide returns (the P10 sheets, the muster roll) read better across the page.
	r.Landscape = widest > 7
	b, _, err := sharedreports.Generate(r, sharedreports.FormatPDF)
	return b, err
}

// pageColumns is how many columns still read well across an A4 page on its side.
const pageColumns = 12

// tableParts prints a table that is too wide for the page as several tables one after the other, each
// beginning with the key columns (staff number and name), so every figure stays beside its person.
func tableParts(d *Document) []sharedreports.Section {
	key, rest := d.ReportKeyColumns, len(d.ReportColumns)-d.ReportKeyColumns
	room := pageColumns - key
	parts := (rest + room - 1) / room
	size := (rest + parts - 1) / parts
	var out []sharedreports.Section
	for from := key; from < len(d.ReportColumns); from += size {
		to := min(from+size, len(d.ReportColumns))
		pick := func(row []string) []string {
			if len(row) < to {
				return row
			}
			return slices.Concat(row[:key], row[from:to])
		}
		rows := make([][]string, len(d.ReportRows))
		for i, row := range d.ReportRows {
			rows[i] = pick(row)
		}
		part := tableSection(fmt.Sprintf("Part %d of %d", len(out)+1, parts), pick(d.ReportColumns), rows, pick(d.ReportTotals))
		for i, c := range part.Columns {
			part.Columns[i].Weight = max(1, float64(longestWord(c.Header))/10) // a header breaks between words only
			if i < key {
				part.Columns[i].Weight = 1.6 // names and numbers of people are longer than amounts
			}
		}
		out = append(out, part)
	}
	return out
}

// longestWord is the number of letters in the longest word of a text.
func longestWord(s string) int {
	n := 0
	for w := range strings.FieldsSeq(s) {
		n = max(n, len([]rune(w)))
	}
	return n
}

// orNow is the time a document was made: the caller's, or the server's clock when it gave none.
func orNow(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now()
	}
	return at
}

// tableSection maps one table to a shared section. A column whose filled cells are all numbers is
// a money column (right aligned, negatives in the warning tone); the rest read left to right.
func tableSection(title string, cols []string, rows [][]string, totals []string) sharedreports.Section {
	s := sharedreports.Section{Kind: sharedreports.SectionTable, Title: title}
	for i, c := range cols {
		s.Columns = append(s.Columns, sharedreports.Column{Header: c, Money: i > 0 && numericColumn(rows, i)})
	}
	cellsOf := func(row []string, bold bool) []sharedreports.Cell {
		cells := make([]sharedreports.Cell, len(cols))
		for i := range min(len(cols), len(row)) {
			cells[i] = sharedreports.Cell{Text: row[i], Bold: bold}
			if s.Columns[i].Money && strings.Contains(row[i], ".") && !strings.Contains(row[i], ",") {
				cells[i].Text = builders.Grouped(strings.TrimSpace(row[i]))
			}
		}
		return cells
	}
	for _, row := range rows {
		s.Rows = append(s.Rows, cellsOf(row, false))
	}
	if len(totals) > 0 {
		s.Total = cellsOf(totals, true)
	}
	return s
}

// numericColumn reports whether every filled cell of column i is a number ("1,234.50", "-20").
func numericColumn(rows [][]string, i int) bool {
	seen := false
	for _, row := range rows {
		if i >= len(row) || strings.TrimSpace(row[i]) == "" {
			continue
		}
		if _, err := decimal.NewFromString(strings.ReplaceAll(strings.TrimSpace(row[i]), ",", "")); err != nil {
			return false
		}
		seen = true
	}
	return seen
}
