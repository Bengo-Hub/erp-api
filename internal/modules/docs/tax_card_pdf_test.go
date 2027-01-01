package docs

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// A card stays on one page, also with long names and the largest amounts.
func TestTaxCardPDF(t *testing.T) {
	line := func(amount string) (l TaxCardLine) {
		for i := range l {
			l[i] = amount
		}
		return l
	}
	long := TaxCardForm{Year: 2026, Employer: strings.Repeat("Acme Trading Company ", 6), EmployerPIN: "P000000000X", MainName: "Ngũgĩ",
		OtherNames: strings.Repeat("Jane Example ", 8), EmployeePIN: "A000000000X", PensionLimit: "30,000",
		Total: line("12,345,678.90"), Note: "Column K is after the disability exemption of Kshs. 1,800,000.00.", Draft: "The pay of January to November is missing"}
	plain := TaxCardForm{Year: 2026, Employer: "Acme Ltd", EmployerPIN: "P000000000X", MainName: "Example", OtherNames: "Jane",
		EmployeePIN: "A000000000X", PensionLimit: "30,000", Total: line("600,000.00")}
	for i := range long.Months {
		long.Months[i], plain.Months[i] = line("1,234,567.89"), line("50,000.00")
	}
	for name, f := range map[string]TaxCardForm{"long": long, "plain": plain} {
		pdf, err := TaxCardPDF(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := bytes.Count(pdf, []byte("/Type /Page\n")); n != 1 || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
			t.Errorf("%s: %d pages", name, n)
		}
		if dir := os.Getenv("PDF_OUT"); dir != "" { // to look at the result
			if err := os.WriteFile(dir+"/p9-"+name+".pdf", pdf, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
