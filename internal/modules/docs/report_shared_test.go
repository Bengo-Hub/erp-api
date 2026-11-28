package docs

import (
	"os"
	"testing"
)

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
