package docs

import (
	"fmt"
	"os"
	"slices"
	"testing"
)

// A muster roll with more columns than a page holds prints in parts: every part begins with the staff
// number and the name, and no column or total is lost or printed twice.
func TestReportPDFWideTableInParts(t *testing.T) {
	d := &Document{Type: DocTypePayrollReport, ReportTitle: "Muster Roll", TenantName: "Demo", PeriodLabel: "December 2026",
		ReportKeyColumns: 2, ReportColumns: []string{"Staff No.", "Employee Name"}, ReportTotals: []string{"Total", ""}}
	items := []string{"Basic Pay", "House Allowance", "Unpaid Time", "Gross Pay", "Expense Claims", "N.S.S.F. Tier I", "N.S.S.F. Tier II",
		"S.H.I.F.", "Housing Levy", "P.A.Y.E.", "Total Statutory", "Welfare Contribution", "WELFARE LOAN", "HELB", "Salary Advance",
		"Losses & Damages", "Staff Purchases", "Total Other Ded.", "Net Pay", "Company House (not in cash)", "Personal Relief",
		"N.S.S.F. Employer", "Housing Levy Employer", "NITA Levy", "Welfare Contribution (not deducted)"}
	d.ReportColumns = append(d.ReportColumns, items...)
	for n := range 14 {
		row := []string{fmt.Sprintf("URBAN/2026/%03d", n+1), fmt.Sprintf("Person Number %d", n+1)}
		for range items {
			row = append(row, "12345.67")
		}
		d.ReportRows = append(d.ReportRows, row)
	}
	for range items {
		d.ReportTotals = append(d.ReportTotals, "172839.38")
	}
	parts := tableParts(d)
	if len(parts) != 3 {
		t.Fatalf("%d parts, want 3 for %d columns", len(parts), len(d.ReportColumns))
	}
	var seen []string
	for _, s := range parts {
		if len(s.Columns) > pageColumns || s.Columns[0].Header != "Staff No." || s.Columns[1].Header != "Employee Name" ||
			len(s.Rows) != 14 || s.Rows[3][1].Text != "Person Number 4" || s.Total[0].Text != "Total" {
			t.Fatalf("part %q = %+v", s.Title, s.Columns)
		}
		for _, c := range s.Columns[2:] {
			seen = append(seen, c.Header)
		}
	}
	if !slices.Equal(seen, items) {
		t.Fatalf("columns printed = %v", seen)
	}
	b, err := GeneratePDF(d)
	if err != nil || string(b[:4]) != "%PDF" {
		t.Fatalf("pdf: %v", err)
	}
	if out := os.Getenv("MUSTER_PREVIEW"); out != "" {
		_ = os.WriteFile(out, b, 0o644)
	}
}

// Payroll-report PDFs render through the shared engine, flat and multi-sheet; a column of numbers
// is right aligned, a column of names is not.
func TestReportPDFShared(t *testing.T) {
	d := &Document{
		Type: DocTypePayrollReport, ReportTitle: "Nhif", TenantName: "Demo", DocNumber: "RPT-1", PeriodLabel: "2026-11-01",
		ReportColumns: []string{"Employee Name", "Employee Pin", "Gross Pay", "Coverage Type"},
		ReportRows: [][]string{
			{"Demo Warehouse Manager", "A001021147Z", "90,000.00", "Principal"},
			{"Demo Hospitality Manager", "A001017119Z", "80000.00", ""},
		},
		ReportTotals: []string{"Total", "", "170,000.00", ""},
	}
	b, err := GeneratePDF(d)
	if err != nil || len(b) < 1000 || string(b[:4]) != "%PDF" {
		t.Fatalf("flat: %d bytes, %v", len(b), err)
	}
	if out := os.Getenv("REPORT_PREVIEW"); out != "" {
		_ = os.WriteFile(out, b, 0o644)
	}
	s := tableSection("", d.ReportColumns, d.ReportRows, d.ReportTotals)
	if s.Columns[0].Money || s.Columns[1].Money || !s.Columns[2].Money || s.Columns[3].Money {
		t.Fatalf("money columns = %+v", s.Columns)
	}
	d.Sheets = []ReportSheet{{Name: "B1", Columns: d.ReportColumns, Rows: d.ReportRows}, {Name: "M", Columns: []string{"A"}, Rows: [][]string{{"x"}}}}
	if b, err := GeneratePDF(d); err != nil || len(b) < 1000 {
		t.Fatalf("sheets: %v", err)
	}
}
