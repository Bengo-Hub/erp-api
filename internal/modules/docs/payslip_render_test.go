package docs

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

// fullPayslip has one item of every kind, extra deductions with long names, and all personal details.
func fullPayslip(extra int) *Document {
	amount := decimal.RequireFromString
	d := &Document{
		Type: DocTypePayslip, DocNumber: "PAY-261231-000001", TenantName: "Demo Restaurant Limited", TaxPIN: "P000000000X",
		TenantAddress: "Main Street, Busia", CustomerName: "Jane Doe", EmployeeNumber: "DEMO/2026/001", EmployeeTitle: "Head of Service",
		PeriodLabel: "December 2026", Currency: "KES", Status: "APPROVED",
		CustomerTaxPin: "A000000000Z", EmployeeNationalID: "00000000", EmployeeShif: "CR000-1", EmployeeNssf: "0000000",
		EmployeePaymentMode: "Bank Transfer", EmployeeDepartment: "Service", EmployeeRegion: "Western",
		BankDetails: &BankDetails{BankName: "The Co-operative Demo Bank of Kenya", BranchCode: "Busia Main Street", AccountName: "Jane Doe", AccountNumber: "0000000000"},
		Earnings: []AmountRow{
			{Label: "Basic Pay", Amount: amount("40000")}, {Label: "House Allowance", Amount: amount("5000")},
			{Label: "Overtime 1.5x (12 hours)", Amount: amount("4154.40")}, {Label: "Unpaid time (2 days absent without leave)", Amount: amount("-2580.65")},
			{Label: "Expense claim: transport to the wholesale market (reimbursement)", Amount: amount("900")},
		},
		Deductions: []AmountRow{
			{Label: "N.S.S.F. Tier I", Amount: amount("540")}, {Label: "N.S.S.F. Tier II", Amount: amount("2254.43")},
			{Label: "S.H.I.F.", Amount: amount("1280.78")}, {Label: "Housing Levy", Amount: amount("698.61")},
			{Label: "P.A.Y.E.", Amount: amount("5712.30")}, {Label: "WELFARE LOAN (5% flat interest)", Amount: amount("7379.40")},
			{Label: "Losses & Damages: two trays of glasses and a coffee grinder", Amount: amount("1650")},
			{Label: "Staff purchase: POLO PIZZA", Amount: amount("1600")}, {Label: "Welfare Contribution", Amount: amount("500")},
		},
		PayNotes: []AmountList{
			{Title: "TAX RELIEF, IN THE P.A.Y.E. ABOVE", Rows: []AmountRow{{Label: "Personal Relief", Amount: amount("2400")}, {Label: "Insurance Relief", Amount: amount("300")}}},
			{Title: "PAID BY THE EMPLOYER ON TOP", Rows: []AmountRow{{Label: "N.S.S.F. Employer", Amount: amount("2794.43")}, {Label: "Housing Levy Employer", Amount: amount("698.61")}, {Label: "NITA Levy", Amount: amount("50")}}},
			{Title: "BENEFITS NOT PAID IN CASH", Rows: []AmountRow{{Label: "Company house", Amount: amount("6000")}}},
			{Title: "NOT DEDUCTED THIS MONTH", Rows: []AmountRow{{Label: "STAFF EMERGENCY LOAN (deferred to next month)", Amount: amount("1200")}}},
		},
		PreparedBy: "Payroll Officer", ApprovedBy: "Director", GeneratedAt: time.Date(2026, 12, 31, 7, 30, 0, 0, time.UTC),
	}
	for i := range extra {
		d.Deductions = append(d.Deductions, AmountRow{Label: fmt.Sprintf("Deduction %d agreed in writing with a long description of what it is for", i+1), Amount: amount("10")})
	}
	d.Subtotal = amountSum(d.Earnings)
	d.TotalAmount = d.Subtotal.Sub(amountSum(d.Deductions))
	return d
}

// Long names, addresses and numbers carry on below their line instead of being cut, and the box grows.
func TestPayslipDetailsWrap(t *testing.T) {
	d := fullPayslip(0)
	p, _ := testPainter(t)
	usual := p.drawParties(d, 40)

	d.EmployeeShif, d.EmployeeNssf = "CR000000000000-0", "00000000000-LONG"
	d.CustomerAddress = "Plot 000, a building with a long name, near the main bus park, Demo Street, Busia"
	d.BankDetails.BankName = "The Co-operative Demo Bank of Kenya and Western Region Savings Society Limited"
	p, _ = testPainter(t)
	p.pdf.SetCompression(false)
	if end := p.drawParties(d, 40); end <= usual {
		t.Errorf("the box ends at %.1f with long values, want more than %.1f", end, usual)
	}
	var out bytes.Buffer
	if err := p.pdf.Output(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{d.EmployeeShif, d.EmployeeNssf, "Society", "Limited", "Main", "Street", "Demo", "Busia"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q is not on the payslip", want)
		}
	}
	if strings.Contains(out.String(), "...") {
		t.Error("a value is cut")
	}
}

// Every item stays on the payslip in every format, however many there are, and no block is cut by the
// end of a page.
func TestPayslipShowsEveryItem(t *testing.T) {
	for _, extra := range []int{0, 12, 60} {
		d := fullPayslip(extra)
		for start := 60.0; start < pageBodyBottom; start += 9.1 {
			p, autoBreaks := testPainter(t)
			end := p.drawPayslipBody(d, start)
			if *autoBreaks != 0 || p.pdf.Err() {
				t.Fatalf("%d more deductions from y=%.1f: %d automatic page breaks, error %v", extra, start, *autoBreaks, p.pdf.Error())
			}
			if end > pageBodyBottom {
				t.Fatalf("%d more deductions from y=%.1f: ends at %.1f, past the page body %.1f", extra, start, end, pageBodyBottom)
			}
		}
		b, err := GeneratePDF(d)
		if err != nil || string(b[:4]) != "%PDF" {
			t.Fatalf("pdf: %v", err)
		}
		if out := os.Getenv("PAYSLIP_PREVIEW"); out != "" {
			_ = os.WriteFile(fmt.Sprintf("%s-%d.pdf", out, extra), b, 0o644)
		}
		if pages := bytes.Count(b, []byte("/Type /Page\n")); extra == 12 && pages != 2 {
			t.Errorf("a payslip with 21 deductions takes %d pages, want 2", pages)
		}
	}
	usual := fullPayslip(0)
	usual.PayNotes = usual.PayNotes[:2] // relief and the employer's part, which every payslip has
	b, err := GeneratePDF(usual)
	if err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("PAYSLIP_PREVIEW"); out != "" {
		_ = os.WriteFile(out+"-usual.pdf", b, 0o644)
	}
	if pages := bytes.Count(b, []byte("/Type /Page\n")); pages != 1 {
		t.Errorf("a payslip with nine deductions takes %d pages, want 1", pages)
	}

	d := fullPayslip(0)
	want := map[string]string{"Net Pay": d.TotalAmount.StringFixed(2)}
	for _, list := range append([]AmountList{{Rows: d.Earnings}, {Rows: d.Deductions}}, d.PayNotes...) {
		for _, r := range list.Rows {
			want[r.Label] = r.Amount.StringFixed(2)
		}
	}
	check := func(format string, rows [][]string) {
		t.Helper()
		got := map[string]string{}
		for _, r := range rows {
			if len(r) > 1 {
				if v, err := decimal.NewFromString(strings.ReplaceAll(r[1], ",", "")); err == nil {
					got[r[0]] = v.StringFixed(2)
				}
			}
		}
		for label, amount := range want {
			if got[label] != amount {
				t.Errorf("%s: %q = %q, want %s", format, label, got[label], amount)
			}
		}
	}
	if b, err = GenerateCSV(d); err != nil {
		t.Fatal(err)
	}
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	check("csv", rows)
	if b, err = GenerateXLSX(d); err != nil {
		t.Fatal(err)
	}
	book, err := excelize.OpenReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if rows, err = book.GetRows(book.GetSheetName(0)); err != nil {
		t.Fatal(err)
	}
	check("xlsx", rows)
}
