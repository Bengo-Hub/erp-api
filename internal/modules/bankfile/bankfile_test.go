package bankfile

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

func builtIn(t *testing.T, key string) Template {
	t.Helper()
	for _, n := range BuiltIn() {
		if n.Key == key {
			return n.Template
		}
	}
	t.Fatalf("no template %q", key)
	return Template{}
}

func amount(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func batch() Batch {
	return Batch{
		From: Payer{Name: "Mfano Ltd", Bank: "KCB", Account: "0011223344", SortCode: "01100"},
		Date: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Period: "December 2026",
		Payments: []Payment{
			{Name: "Amina Mfano", Account: "0098765432", BankName: "Example Bank", BankCode: "68", BranchName: "Town", BranchCode: "1", Amount: amount("45250.5"), Currency: "KES"},
			{Name: "Peter\tMfano\r\n", Mobile: true, Account: "0712 000 000", Amount: amount("18000"), Currency: "KES"},
		},
	}
}

// The file a company uploads to KCB, byte for byte: a salary to a bank, a salary to M-Pesa and a day
// of casual work. No byte order mark, no quotes, one tab between columns and Windows line ends.
func TestKCBFile(t *testing.T) {
	kcb, b := builtIn(t, KeyKCB), batch()
	b.Payments = append(b.Payments, Payment{Name: "Juma \"JJ\" Mfano", Mobile: true, Account: "+254 110 000 000", Amount: amount("1200"), Currency: "KES", Narration: "Casual work"})
	const title = "KCB SALARIES TEMPLATE\t\t\t\t\t\t\t\r\n"
	const header = "Debit/From Account\tYour Branch BIC/SORT Code\tBeneficiary Name\tBank\tBranch\tBIC/SORT Code (Mpesa 99999)\tAccount No./ Phone Number\tNet Pay/Amount\r\n"
	const lines = "0011223344\t01100\tAmina Mfano\tExample Bank\tTown\t68001\t0098765432\t45250.50\r\n" +
		"0011223344\t01100\tPeter Mfano\tMpesa\tMpesa\t99999\t254712000000\t18000.00\r\n" +
		"0011223344\t01100\tJuma \"JJ\" Mfano\tMpesa\tMpesa\t99999\t254110000000\t1200.00\r\n"
	check := func(what, want string) {
		t.Helper()
		out, mime, err := kcb.Render(b)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != want {
			t.Fatalf("%s: got\n%q\nwant\n%q", what, out, want)
		}
		if !strings.HasPrefix(mime, "text/plain") {
			t.Fatalf("media type %q", mime)
		}
	}
	check("as KCB gives it", title+header+lines)
	kcb.TitleRow = false
	check("without the title", header+lines)
	kcb.HeaderRow = false
	check("only the payments", lines)
}

func TestBuiltInTemplatesAreValid(t *testing.T) {
	seen := map[string]bool{}
	for _, n := range append(BuiltIn(), Named{"blank", Blank()}) {
		if seen[n.Key] {
			t.Errorf("%s is listed twice", n.Key)
		}
		seen[n.Key] = true
		if err := n.Template.Validate(); err != nil {
			t.Errorf("%s: %v", n.Key, err)
		}
		if out, _, err := n.Template.Render(Sample(time.Now())); err != nil || len(out) == 0 {
			t.Errorf("%s: sample: %v", n.Key, err)
		}
	}
}

func TestEveryFieldHasAValue(t *testing.T) {
	b := Sample(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC))
	for _, f := range Fields() {
		if got := (Template{}).cell(Column{Field: f.Key}, b, b.Payments[0], 1); got == "" {
			t.Errorf("%s shows nothing for a complete payment", f.Key)
		}
	}
}

func TestCSVGuardsNamesAndKeepsNumbers(t *testing.T) {
	tpl := Blank()
	tpl.Separator = "semicolon"
	tpl.LineEnding = "lf"
	tpl.Columns[1].Phone = "+254"
	b := batch()
	b.Payments[0].Name = `=HYPERLINK("http://x";"y")`
	b.Payments[1].Name = "@Peter; Mfano"
	out, _, err := tpl.Render(b)
	if err != nil {
		t.Fatal(err)
	}
	want := "Name;Account;Amount\n" +
		`"HYPERLINK(""http://x"";""y"")";0098765432;45250.50` + "\n" +
		`"Peter; Mfano";+254712000000;18000.00` + "\n"
	if string(out) != want {
		t.Fatalf("got\n%q\nwant\n%q", out, want)
	}
}

// In Excel an account keeps its leading zeros as text, a name with a formula stays a text and the
// amount is a number.
func TestExcelCells(t *testing.T) {
	tpl := Blank()
	tpl.Format, tpl.Extension = FormatExcel, "xlsx"
	b := batch()
	b.Payments[0].Name = "=1+1"
	out, _, err := tpl.Render(b)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for cell, want := range map[string]string{"A1": "Name", "A2": "=1+1", "B2": "0098765432", "C2": "45250.50", "B3": "254712000000", "C3": "18000.00"} {
		if got, _ := f.GetCellValue("Sheet1", cell); got != want {
			t.Errorf("%s: %q, want %q", cell, got, want)
		}
	}
	if formula, _ := f.GetCellFormula("Sheet1", "A2"); formula != "" {
		t.Errorf("a name became the formula %q", formula)
	}
	if kind, _ := f.GetCellType("Sheet1", "B2"); kind != excelize.CellTypeSharedString && kind != excelize.CellTypeInlineString {
		t.Errorf("the account is stored as %v, not as text", kind)
	}
}

func TestColumnFormats(t *testing.T) {
	b := batch()
	p := Payment{Name: "Wanjiru wa Mfano", Account: "01-234 567", Amount: amount("1000.50")}
	for name, c := range map[string]struct {
		col  Column
		want string
	}{
		"capitals and length": {Column{Field: FieldName, Upper: true, MaxLength: 8}, "WANJIRU"},
		"digits only":         {Column{Field: FieldAccount, DigitsOnly: true}, "01234567"},
		"cents":               {Column{Field: FieldAmount, DigitsOnly: true}, "1000.50"},
		"no cents":            {Column{Field: FieldAmount, WholeAmount: true}, "1001"},
		"date":                {Column{Field: FieldPaymentDate, Date: "YYYYMMDD"}, "20261231"},
		"date by default":     {Column{Field: FieldPaymentDate}, "31/12/2026"},
		"fixed text":          {Column{Field: FieldText, Text: "SALARY"}, "SALARY"},
		"empty":               {Column{Field: FieldEmpty, Text: "x"}, ""},
		"account name":        {Column{Field: FieldAccountName}, "Wanjiru wa Mfano"},
	} {
		if got := (Template{}).cell(c.col, b, p, 1); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	whole := Template{Columns: []Column{{Field: FieldAmount, WholeAmount: true}}}
	if got := whole.Written(amount("1000.50")); !got.Equal(amount("1001")) {
		t.Errorf("written amount %s", got)
	}
}

func TestSortCode(t *testing.T) {
	for _, c := range [][3]string{
		{"01", "100", "01100"}, {"1", "2", "01002"}, {"68", "68001", "68001"}, {"", "01100", "01100"},
		{"01", "68001", ""}, {"800", "001", ""}, {"MPESA", "001", ""}, {"01", "", ""}, {"", "100", ""}, {"01", "1234", ""},
		{"01", "kcblkenx", "KCBLKENX"}, {"01", "Town", ""}, {"01", "WESTLAND", ""},
	} {
		if got := SortCode(c[0], c[1]); got != c[2] {
			t.Errorf("SortCode(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestPhone(t *testing.T) {
	for _, c := range [][3]string{
		{"0712000000", "", "254712000000"}, {"+254 712 000 000", "0", "0712000000"}, {"254110000000", "+254", "+254110000000"},
		{"712000000", "254", "254712000000"}, {"2540712000000", "", "254712000000"},
		{"020 2000000", "", ""}, {"12345", "", ""}, {"", "", ""}, {"0212000000", "", ""},
	} {
		if got := Phone(c[0], c[1]); got != c[2] {
			t.Errorf("Phone(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestMissing(t *testing.T) {
	kcb, b := builtIn(t, KeyKCB), batch()
	if got := kcb.Missing(b, b.Payments[0]); len(got) != 0 {
		t.Errorf("a complete payment misses %v", got)
	}
	noBranch := b.Payments[0]
	noBranch.BranchCode = ""
	if got := kcb.Missing(b, noBranch); len(got) != 1 || !strings.HasPrefix(got[0], "BIC/SORT") {
		t.Errorf("without a branch code: %v", got)
	}
	if got := kcb.MissingPayer(b.From); len(got) != 0 {
		t.Errorf("complete paying account misses %v", got)
	}
	if got := kcb.MissingPayer(Payer{Account: "1"}); len(got) != 1 || got[0] != "Your Branch BIC/SORT Code" {
		t.Errorf("paying account without a branch: %v", got)
	}
	if mpesa := builtIn(t, KeyMpesa); mpesa.Takes(false) || !mpesa.Takes(true) || !kcb.Takes(false) || !kcb.Takes(true) {
		t.Error("what the files take")
	}
}

func TestValidate(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Template)
		want   string
	}{
		"no name":            {func(t *Template) { t.Name = " " }, "name"},
		"format":             {func(t *Template) { t.Format = "pdf" }, "text, CSV or Excel"},
		"separator":          {func(t *Template) { t.Separator = "x" }, "separates"},
		"ending with a path": {func(t *Template) { t.Extension = "../x" }, "file ending"},
		"excel as txt":       {func(t *Template) { t.Format = FormatExcel }, "xlsx"},
		"empty title":        {func(t *Template) { t.TitleRow = true }, "title"},
		"pays":               {func(t *Template) { t.Pays = "" }, "mobile money"},
		"no amount":          {func(t *Template) { t.Columns = t.Columns[:2] }, "amount"},
		"no account":         {func(t *Template) { t.Columns[1].Field = FieldEmpty }, "account"},
		"unknown field":      {func(t *Template) { t.Columns[0].Field = "salary" }, "column 1 (Name)"},
		"account cut short":  {func(t *Template) { t.Columns[1].MaxLength = 5 }, "cut short"},
		"too many columns":   {func(t *Template) { t.Columns = make([]Column, 41) }, "40"},
		"date":               {func(t *Template) { t.Columns[0].Date = "soon" }, "date"},
	} {
		tpl := Blank()
		c.change(&tpl)
		if err := tpl.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to mention %q", name, err, c.want)
		}
	}
}
