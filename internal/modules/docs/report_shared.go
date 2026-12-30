package docs

import (
	"strings"
	"time"

	sharedreports "github.com/Bengo-Hub/reports"
	"github.com/shopspring/decimal"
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
	if len(d.Sheets) > 0 {
		for _, sh := range d.Sheets {
			r.Sections = append(r.Sections, tableSection(sh.Name, sh.Columns, sh.Rows, sh.Totals))
			widest = max(widest, len(sh.Columns))
		}
	} else {
		r.Sections = append(r.Sections, tableSection("", d.ReportColumns, d.ReportRows, d.ReportTotals))
	}
	// Wide returns (the P10 sheets, the muster roll) read better across the page.
	r.Landscape = widest > 7
	b, _, err := sharedreports.Generate(r, sharedreports.FormatPDF)
	return b, err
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
	for _, row := range rows {
		cells := make([]sharedreports.Cell, len(cols))
		for i := range cols {
			if i < len(row) {
				cells[i] = sharedreports.Cell{Text: row[i]}
			}
		}
		s.Rows = append(s.Rows, cells)
	}
	if len(totals) > 0 {
		s.Total = make([]sharedreports.Cell, len(cols))
		for i := range cols {
			if i < len(totals) {
				s.Total[i] = sharedreports.Cell{Text: totals[i], Bold: true}
			}
		}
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
