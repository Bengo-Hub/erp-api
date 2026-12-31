package bankfile

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

// Payer is the company's account the money leaves from.
type Payer struct {
	Name     string
	Bank     string
	Account  string
	SortCode string
}

// Payment is one line of the file.
type Payment struct {
	Name        string
	StaffNumber string
	IDNumber    string
	Email       string

	// Mobile sends the money to a phone. Account then holds the phone number.
	Mobile      bool
	Account     string
	AccountName string
	BankName    string
	BankCode    string
	BranchName  string
	BranchCode  string

	Amount    decimal.Decimal
	Currency  string
	Reference string
	Narration string
}

// Batch is everything one file pays.
type Batch struct {
	From     Payer
	Date     time.Time
	Period   string
	Payments []Payment
}

// bic is the SWIFT code of a bank or branch in Kenya.
var bic = regexp.MustCompile(`^[A-Z]{4}KE[A-Z0-9]{2}([A-Z0-9]{3})?$`)

// SortCode joins a Kenyan bank code (two digits) and branch code (three digits) into the five digit
// clearing code. A branch code that already holds all five digits, or a BIC, is used as it is. It is
// blank when a part is missing or the two contradict each other.
func SortCode(bank, branch string) string {
	branch = strings.ToUpper(strings.TrimSpace(branch))
	if strings.IndexFunc(branch, unicode.IsLetter) >= 0 {
		if bic.MatchString(branch) {
			return branch
		}
		return ""
	}
	bank, branch = digits(bank), digits(branch)
	if len(bank) == 1 {
		bank = "0" + bank
	}
	switch {
	case branch == "", len(bank) > 2:
		return ""
	case len(branch) == 5 && (bank == "" || strings.HasPrefix(branch, bank)):
		return branch
	case bank == "" || len(branch) > 3:
		return ""
	}
	return bank + strings.Repeat("0", 3-len(branch)) + branch
}

// Phone writes a Kenyan mobile number the way a bank wants it: "254", "0" or "+254" in front. It is
// blank for something that is not a Kenyan mobile number.
func Phone(number, style string) string {
	d := digits(number)
	switch {
	case len(d) == 12 && strings.HasPrefix(d, "254"):
		d = d[3:]
	case len(d) == 13 && strings.HasPrefix(d, "2540"):
		d = d[4:]
	case len(d) == 10 && d[0] == '0':
		d = d[1:]
	}
	if len(d) != 9 || (d[0] != '7' && d[0] != '1') {
		return ""
	}
	if style == "" {
		style = PhoneFormats[0]
	}
	return style + d
}

func digits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

// Takes reports whether the bank's file can carry this kind of payment.
func (t Template) Takes(mobile bool) bool {
	return t.Pays == PaysBoth || (t.Pays == PaysMobile) == mobile
}

// Missing names the required columns that would be blank for a payment, without those of the paying
// account.
func (t Template) Missing(b Batch, p Payment) []string {
	return t.blank(b, p, false)
}

// MissingPayer names the required columns of the paying account that would be blank.
func (t Template) MissingPayer(from Payer) []string {
	return t.blank(Batch{From: from}, Payment{}, true)
}

func (t Template) blank(b Batch, p Payment, company bool) []string {
	var out []string
	for _, c := range t.Columns {
		if c.Required && fromCompany(c.Field) == company && t.cell(c, b, p, 0) == "" {
			out = append(out, c.label())
		}
	}
	return out
}

// Written is the amount as the file shows it. It differs from the amount due only when the bank wants
// whole amounts.
func (t Template) Written(amount decimal.Decimal) decimal.Decimal {
	for _, c := range t.Columns {
		if c.Field == FieldAmount {
			return c.amount(amount)
		}
	}
	return amount.Round(2)
}

// places is the number of decimals an amount column shows.
func (c Column) places() int32 {
	if c.WholeAmount {
		return 0
	}
	return 2
}

func (c Column) amount(a decimal.Decimal) decimal.Decimal { return a.Round(c.places()) }

// value is the raw content of a column for one payment.
func (t Template) value(c Column, b Batch, p Payment, line int) string {
	bank := func(account, mobile string) string {
		if p.Mobile {
			return mobile
		}
		return account
	}
	switch c.Field {
	case FieldText:
		return c.Text
	case FieldFromAccount:
		return b.From.Account
	case FieldFromSortCode:
		return b.From.SortCode
	case FieldFromBank:
		return b.From.Bank
	case FieldFromName:
		return b.From.Name
	case FieldName:
		return p.Name
	case FieldStaffNumber:
		return p.StaffNumber
	case FieldIDNumber:
		return p.IDNumber
	case FieldEmail:
		return p.Email
	case FieldAccountName:
		if p.Mobile || strings.TrimSpace(p.AccountName) == "" {
			return p.Name
		}
		return p.AccountName
	case FieldBankName:
		return bank(p.BankName, t.MobileName)
	case FieldBankCode:
		return bank(p.BankCode, t.MobileCode)
	case FieldBranchName:
		return bank(p.BranchName, t.MobileBranch)
	case FieldBranchCode:
		return bank(p.BranchCode, t.MobileCode)
	case FieldSortCode:
		return bank(SortCode(p.BankCode, p.BranchCode), t.MobileCode)
	case FieldAccount:
		if p.Mobile {
			return Phone(p.Account, c.Phone)
		}
		return p.Account
	case FieldAmount:
		return p.Amount.StringFixed(c.places())
	case FieldCurrency:
		return p.Currency
	case FieldPaymentDate:
		if b.Date.IsZero() {
			return ""
		}
		return b.Date.Format(dateLayouts[c.Date])
	case FieldPeriod:
		return b.Period
	case FieldReference:
		return p.Reference
	case FieldNarration:
		return p.Narration
	case FieldPaymentType:
		return bank("Bank", "Mobile money")
	case FieldLineNumber:
		return strconv.Itoa(line)
	}
	return ""
}

func (t Template) cell(c Column, b Batch, p Payment, line int) string {
	v := oneLine(t.value(c, b, p, line))
	if c.DigitsOnly && c.Field != FieldAmount {
		v = digits(v)
	}
	if c.Upper {
		v = strings.ToUpper(v)
	}
	if r := []rune(v); c.MaxLength > 0 && len(r) > c.MaxLength {
		v = strings.TrimSpace(string(r[:c.MaxLength]))
	}
	return v
}

// oneLine keeps a value inside its cell: a tab or a line break in a name would move every column
// after it.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, ""), func(r rune) bool {
		return unicode.IsControl(r) || r == ' ' || r == '\u00a0'
	}), " ")
}

// Rows are the lines of the file as text: the title and the header when the template has them, then
// one line per payment. The title line is filled up to the full width, as Excel does when it saves a
// sheet as text.
func (t Template) Rows(b Batch) [][]string {
	rows := t.head()
	for i, p := range b.Payments {
		row := make([]string, len(t.Columns))
		for j, c := range t.Columns {
			row[j] = t.cell(c, b, p, i+1)
		}
		rows = append(rows, row)
	}
	return rows
}

func (t Template) head() [][]string {
	var rows [][]string
	if t.TitleRow {
		row := make([]string, max(len(t.Columns), 1))
		row[0] = oneLine(t.Title)
		rows = append(rows, row)
	}
	if t.HeaderRow {
		row := make([]string, len(t.Columns))
		for i, c := range t.Columns {
			row[i] = oneLine(c.Header)
		}
		rows = append(rows, row)
	}
	return rows
}

// Render writes the file and names its media type. Text and CSV are UTF-8 without a byte order mark.
func (t Template) Render(b Batch) ([]byte, string, error) {
	if err := t.Validate(); err != nil {
		return nil, "", err
	}
	switch t.Format {
	case FormatExcel:
		out, err := t.excel(b)
		return out, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", err
	case FormatCSV:
		out, err := t.csv(b)
		return out, "text/csv; charset=utf-8", err
	}
	end := "\n"
	if t.LineEnding == "crlf" {
		end = "\r\n"
	}
	var out bytes.Buffer
	for _, row := range t.Rows(b) {
		out.WriteString(strings.Join(row, "\t"))
		out.WriteString(end)
	}
	return out.Bytes(), "text/plain; charset=utf-8", nil
}

func (t Template) csv(b Batch) ([]byte, error) {
	var out bytes.Buffer
	w := csv.NewWriter(&out)
	w.Comma, w.UseCRLF = separators[t.Separator], t.LineEnding == "crlf"
	for _, row := range t.Rows(b) {
		for i := range row {
			row[i] = noFormula(row[i])
		}
		if err := w.Write(row); err != nil {
			return nil, fmt.Errorf("bank file: %w", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("bank file: %w", err)
	}
	return out.Bytes(), nil
}

// noFormula drops the signs that make a spreadsheet read a value as a formula. A phone number keeps
// its plus sign.
func noFormula(s string) string {
	if strings.HasPrefix(s, "+") && s[1:] != "" && digits(s) == s[1:] {
		return s
	}
	return strings.TrimLeft(s, "=+-@ ")
}

// excel writes every value as text, so leading zeros stay and nothing is read as a formula. Only the
// amounts are numbers.
func (t Template) excel(b Batch) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	const sheet = "Sheet1"
	head := len(t.head())
	for i, row := range t.Rows(b) {
		cells := make([]any, len(row))
		for j, v := range row {
			cells[j] = v
			if c := t.Columns[j]; i >= head && c.Field == FieldAmount {
				cells[j] = c.amount(b.Payments[i-head].Amount).InexactFloat64()
			}
		}
		if err := f.SetSheetRow(sheet, fmt.Sprintf("A%d", i+1), &cells); err != nil {
			return nil, fmt.Errorf("bank file: %w", err)
		}
	}
	for j, c := range t.Columns {
		if c.Field != FieldAmount || len(b.Payments) == 0 {
			continue
		}
		style, err := f.NewStyle(&excelize.Style{NumFmt: map[int32]int{0: 1, 2: 2}[c.places()]}) // "0" and "0.00"
		if err != nil {
			return nil, fmt.Errorf("bank file: %w", err)
		}
		col, err := excelize.ColumnNumberToName(j + 1)
		if err != nil {
			return nil, fmt.Errorf("bank file: %w", err)
		}
		if err := f.SetCellStyle(sheet, fmt.Sprintf("%s%d", col, head+1), fmt.Sprintf("%s%d", col, head+len(b.Payments)), style); err != nil {
			return nil, fmt.Errorf("bank file: %w", err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("bank file: %w", err)
	}
	return buf.Bytes(), nil
}
