package bankfile

import (
	"time"

	"github.com/shopspring/decimal"
)

// Keys of the built-in templates.
const (
	KeyKCB   = "kcb"
	KeyMpesa = "mpesa"
)

// Named is a template with the key it is kept under.
type Named struct {
	Key      string
	Template Template
}

// BuiltIn are the templates every company can use. A bank is listed here only when its layout is
// known from a real or a published source, which docs/bank-payment-files.md names for each. For any
// other bank a company starts from Blank or from a copy.
func BuiltIn() []Named {
	return []Named{
		{KeyKCB, Template{
			Name: "KCB salaries", Bank: "KCB Bank Kenya",
			Format: FormatText, Separator: "comma", LineEnding: "crlf", Extension: "txt",
			TitleRow: true, Title: "KCB SALARIES TEMPLATE", HeaderRow: true,
			Pays: PaysBoth, MobileName: "Mpesa", MobileBranch: "Mpesa", MobileCode: "99999",
			Columns: []Column{
				{Header: "Debit/From Account", Field: FieldFromAccount, Required: true},
				{Header: "Your Branch BIC/SORT Code", Field: FieldFromSortCode, Required: true},
				{Header: "Beneficiary Name", Field: FieldName, Required: true},
				{Header: "Bank", Field: FieldBankName},
				{Header: "Branch", Field: FieldBranchName},
				{Header: "BIC/SORT Code (Mpesa 99999)", Field: FieldSortCode, Required: true},
				{Header: "Account No./ Phone Number", Field: FieldAccount, Required: true},
				{Header: "Net Pay/Amount", Field: FieldAmount, Required: true},
			},
			Note: "One file pays bank accounts and M-Pesa together.",
		}},
		{KeyMpesa, Template{
			Name: "M-PESA bulk payment", Bank: "Safaricom M-PESA",
			Format: FormatExcel, Separator: "comma", LineEnding: "crlf", Extension: "xlsx",
			HeaderRow: true, Pays: PaysMobile, MobileName: "M-PESA",
			Columns: []Column{
				{Header: "Credit Identity String Type", Field: FieldText, Text: "MSISDN"},
				{Header: "Credit Identity String", Field: FieldAccount, Required: true, Phone: "254"},
				{Header: "Amount", Field: FieldAmount, Required: true},
			},
			Note: "Copy these columns into the Excel template from the M-PESA portal. That template makes the file you upload.",
		}},
	}
}

// Blank is where a company starts for a bank without a built-in template.
func Blank() Template {
	return Template{
		Name: "New template", Format: FormatCSV, Separator: "comma", LineEnding: "crlf", Extension: "csv",
		HeaderRow: true, Pays: PaysBoth, MobileName: "M-PESA",
		Columns: []Column{
			{Header: "Name", Field: FieldName, Required: true},
			{Header: "Account", Field: FieldAccount, Required: true},
			{Header: "Amount", Field: FieldAmount, Required: true},
		},
	}
}

// Sample is an invented batch that shows what a template makes of a bank and a mobile payment.
func Sample(day time.Time) Batch {
	period := day.Format("January 2006")
	return Batch{
		From: Payer{Name: "Our Company", Bank: "Our Bank", Account: "0100000001", SortCode: "01100"},
		Date: day, Period: period,
		Payments: []Payment{
			{Name: "Amina Sample", StaffNumber: "S-001", IDNumber: "00000001", Email: "amina@example.com",
				Account: "0012345678", AccountName: "Amina Sample", BankName: "Example Bank", BankCode: "68", BranchName: "Town", BranchCode: "001",
				Amount: decimal.RequireFromString("45250.50"), Currency: "KES", Reference: "S-001", Narration: "Salary " + period},
			{Name: "Peter Sample", StaffNumber: "S-002", IDNumber: "00000002", Email: "peter@example.com",
				Mobile: true, Account: "0700000000",
				Amount: decimal.RequireFromString("18000"), Currency: "KES", Reference: "S-002", Narration: "Salary " + period},
		},
	}
}
