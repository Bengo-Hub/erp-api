// Package bankfile writes the payment files a company uploads to its bank's portal. A Template says
// how the bank wants the file, a Batch says who is paid, and Render puts the two together. The
// package knows nothing about employees or payroll, so any service that pays people or suppliers can
// use it.
package bankfile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// File formats.
const (
	FormatText  = "text"  // one line per payment, columns separated by a tab
	FormatCSV   = "csv"   // columns separated by the template's separator
	FormatExcel = "excel" // an xlsx workbook with one sheet
)

// What a bank's file can pay.
const (
	PaysBoth   = "both"
	PaysBank   = "bank"
	PaysMobile = "mobile"
)

// Column sources that are not a data field.
const (
	FieldText  = "text"  // the same text on every line
	FieldEmpty = "empty" // nothing
)

// Data fields a column can show.
const (
	FieldFromAccount  = "from_account"
	FieldFromSortCode = "from_sort_code"
	FieldFromBank     = "from_bank"
	FieldFromName     = "from_name"
	FieldName         = "name"
	FieldStaffNumber  = "staff_number"
	FieldIDNumber     = "id_number"
	FieldEmail        = "email"
	FieldAccountName  = "account_name"
	FieldBankName     = "bank_name"
	FieldBankCode     = "bank_code"
	FieldBranchName   = "branch_name"
	FieldBranchCode   = "branch_code"
	FieldSortCode     = "sort_code"
	FieldAccount      = "account"
	FieldAmount       = "amount"
	FieldCurrency     = "currency"
	FieldPaymentDate  = "payment_date"
	FieldPeriod       = "period"
	FieldReference    = "reference"
	FieldNarration    = "narration"
	FieldPaymentType  = "payment_type"
	FieldLineNumber   = "line_number"
)

// FieldInfo describes a data field to whoever builds a template.
type FieldInfo struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Group string `json:"group"`
}

var fields = []FieldInfo{
	{FieldName, "Name", "Person"},
	{FieldStaffNumber, "Staff number", "Person"},
	{FieldIDNumber, "ID number", "Person"},
	{FieldEmail, "Email", "Person"},
	{FieldAccount, "Account number or phone", "Account"},
	{FieldAccountName, "Name on the account", "Account"},
	{FieldBankName, "Bank", "Account"},
	{FieldBankCode, "Bank code", "Account"},
	{FieldBranchName, "Branch", "Account"},
	{FieldBranchCode, "Branch code", "Account"},
	{FieldSortCode, "Sort code (bank and branch)", "Account"},
	{FieldPaymentType, "Bank or mobile money", "Account"},
	{FieldAmount, "Amount", "Payment"},
	{FieldCurrency, "Currency", "Payment"},
	{FieldPaymentDate, "Payment date", "Payment"},
	{FieldPeriod, "Month", "Payment"},
	{FieldReference, "Reference", "Payment"},
	{FieldNarration, "Narration", "Payment"},
	{FieldLineNumber, "Line number", "Payment"},
	{FieldFromAccount, "Paying account", "Company"},
	{FieldFromSortCode, "Sort code of the paying branch", "Company"},
	{FieldFromBank, "Paying bank", "Company"},
	{FieldFromName, "Name on the paying account", "Company"},
}

// Fields are the data fields a column can show, in the order to offer them.
func Fields() []FieldInfo { return slices.Clone(fields) }

func knownField(key string) bool {
	return key == FieldText || key == FieldEmpty || slices.ContainsFunc(fields, func(f FieldInfo) bool { return f.Key == key })
}

// fromCompany reports whether a field belongs to the paying account and not to the person paid.
func fromCompany(key string) bool { return strings.HasPrefix(key, "from_") }

// Column is one column of the file.
type Column struct {
	Header string `json:"header"`
	// Field is a data field, FieldText or FieldEmpty.
	Field string `json:"field"`
	Text  string `json:"text,omitempty"`
	// Required leaves a person out of the file when this column would be blank for them, because the
	// bank refuses such a line.
	Required bool `json:"required,omitempty"`

	Upper      bool `json:"upper,omitempty"`
	DigitsOnly bool `json:"digits_only,omitempty"`
	// WholeAmount writes an amount without cents.
	WholeAmount bool `json:"whole_amount,omitempty"`
	// Date is one of DateFormats, for a payment date. Blank is the first one.
	Date string `json:"date,omitempty"`
	// Phone is one of PhoneFormats, for the account column of a mobile payment. Blank is the first one.
	Phone string `json:"phone,omitempty"`
	// MaxLength cuts a longer text. Not allowed on accounts, codes and amounts. 0 is no limit.
	MaxLength int `json:"max_length,omitempty"`
}

// Template says how one bank wants its file.
type Template struct {
	Name       string `json:"name"`
	Bank       string `json:"bank"`
	Format     string `json:"format"`
	Separator  string `json:"separator"` // comma | semicolon | pipe, for FormatCSV
	LineEnding string `json:"line_ending"`
	Extension  string `json:"extension"`
	TitleRow   bool   `json:"title_row"`
	Title      string `json:"title"`
	HeaderRow  bool   `json:"header_row"`
	// Pays says whether the bank's file takes bank accounts, mobile money or both.
	Pays string `json:"pays"`
	// What the bank wants in the bank, branch and code columns of a mobile payment.
	MobileName   string   `json:"mobile_name"`
	MobileBranch string   `json:"mobile_branch"`
	MobileCode   string   `json:"mobile_code"`
	Columns      []Column `json:"columns"`
	// Note tells the user what to know about this bank's file.
	Note string `json:"note"`
}

// DateFormats are the ways to write a date, as the user sees them.
var DateFormats = []string{"DD/MM/YYYY", "YYYY-MM-DD", "DD-MM-YYYY", "DD.MM.YYYY", "YYYYMMDD", "DDMMYYYY"}

var dateLayouts = map[string]string{
	"": "02/01/2006", "DD/MM/YYYY": "02/01/2006", "YYYY-MM-DD": "2006-01-02", "DD-MM-YYYY": "02-01-2006",
	"DD.MM.YYYY": "02.01.2006", "YYYYMMDD": "20060102", "DDMMYYYY": "02012006",
}

// PhoneFormats are the ways to write a Kenyan mobile number.
var PhoneFormats = []string{"254", "0", "+254"}

var separators = map[string]rune{"comma": ',', "semicolon": ';', "pipe": '|'}

const (
	maxColumns = 40
	maxText    = 200
)

var extensionPattern = regexp.MustCompile(`^[a-z0-9]{1,5}$`)

// uncut are the fields where a shorter value would pay somebody else or another amount.
var uncut = map[string]bool{FieldFromAccount: true, FieldFromSortCode: true, FieldAccount: true, FieldSortCode: true,
	FieldBankCode: true, FieldBranchCode: true, FieldAmount: true}

// Validate checks a template. The messages are meant for the person who edits it.
func (t Template) Validate() error {
	switch {
	case strings.TrimSpace(t.Name) == "":
		return fmt.Errorf("give the template a name")
	case tooLong(t.Name), tooLong(t.Bank), tooLong(t.Title), tooLong(t.MobileName), tooLong(t.MobileBranch), tooLong(t.MobileCode):
		return fmt.Errorf("a name or title can have at most %d characters", maxText)
	case utf8.RuneCountInString(t.Note) > 1000:
		return fmt.Errorf("the note can have at most 1000 characters")
	case t.Format != FormatText && t.Format != FormatCSV && t.Format != FormatExcel:
		return fmt.Errorf("the file must be text, CSV or Excel")
	case t.Format == FormatCSV && separators[t.Separator] == 0:
		return fmt.Errorf("choose what separates the columns: a comma, a semicolon or a bar")
	case t.LineEnding != "crlf" && t.LineEnding != "lf":
		return fmt.Errorf("choose how a line ends: Windows or Linux")
	case !extensionPattern.MatchString(t.Extension):
		return fmt.Errorf("the file ending must be 1 to 5 small letters or digits, such as txt")
	case t.Format == FormatExcel && t.Extension != "xlsx":
		return fmt.Errorf("an Excel file must end in xlsx")
	case t.Format != FormatExcel && t.Extension == "xlsx":
		return fmt.Errorf("only an Excel file can end in xlsx")
	case t.TitleRow && strings.TrimSpace(t.Title) == "":
		return fmt.Errorf("write the title, or switch the title row off")
	case t.Pays != PaysBoth && t.Pays != PaysBank && t.Pays != PaysMobile:
		return fmt.Errorf("say whether the file pays bank accounts, mobile money or both")
	case len(t.Columns) > maxColumns:
		return fmt.Errorf("a file can have at most %d columns", maxColumns)
	}
	has := map[string]bool{}
	for i, c := range t.Columns {
		if err := c.validate(); err != nil {
			return fmt.Errorf("column %d (%s): %w", i+1, c.label(), err)
		}
		has[c.Field] = true
	}
	if !has[FieldAccount] {
		return fmt.Errorf("add a column with the account number or phone")
	}
	if !has[FieldAmount] {
		return fmt.Errorf("add a column with the amount")
	}
	return nil
}

func (c Column) validate() error {
	_, dateOK := dateLayouts[c.Date]
	switch {
	case !knownField(c.Field):
		return fmt.Errorf("choose what it shows")
	case tooLong(c.Header), tooLong(c.Text):
		return fmt.Errorf("a text can have at most %d characters", maxText)
	case !dateOK:
		return fmt.Errorf("choose how the date is written")
	case c.Phone != "" && !slices.Contains(PhoneFormats, c.Phone):
		return fmt.Errorf("choose how phone numbers are written")
	case c.MaxLength < 0 || c.MaxLength > maxText:
		return fmt.Errorf("the length must be between 0 and %d", maxText)
	case c.MaxLength > 0 && uncut[c.Field]:
		return fmt.Errorf("an account, a code or an amount cannot be cut short")
	}
	return nil
}

// label names a column in a message, also when its header is blank.
func (c Column) label() string {
	if h := strings.TrimSpace(c.Header); h != "" {
		return h
	}
	for _, f := range fields {
		if f.Key == c.Field {
			return f.Label
		}
	}
	return "no header"
}

func tooLong(s string) bool { return utf8.RuneCountInString(s) > maxText }
