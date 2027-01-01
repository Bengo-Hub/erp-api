package sequence

import (
	"fmt"
	"strings"
	"time"

	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Kinds of numbers, the values of document_sequences.doc_type.
const (
	DocTypePayslip        = "payslip"
	DocTypePayrollReport  = "payroll_report"
	DocTypePaymentVoucher = "payment_voucher"
	DocTypeEmployeeNumber = "employee_number"
	DocTypeGrievance      = "grievance"
)

// kinds in the order the settings page shows them.
var kinds = []string{DocTypeEmployeeNumber, DocTypePayslip, DocTypePayrollReport, DocTypePaymentVoucher, DocTypeGrievance}

// standards are the formats a company starts with. Staff numbers begin with the company's short name
// (see Service.standard).
var standards = map[string]Format{
	DocTypePayslip:        {Prefix: "PAY", Separator: "-", DateFormat: "YYMMDD", Padding: 6, ResetFreq: "never"},
	DocTypePayrollReport:  {Prefix: "RPT", Separator: "-", DateFormat: "YYMMDD", Padding: 6, ResetFreq: "never"},
	DocTypePaymentVoucher: {Prefix: "VOC", Separator: "-", DateFormat: "YYMMDD", Padding: 6, ResetFreq: "never"},
	DocTypeEmployeeNumber: {Prefix: "EMP", Separator: "/", DateFormat: "YYYY", Padding: 3, ResetFreq: "yearly"},
	DocTypeGrievance:      {Prefix: "GRV", Separator: "/", DateFormat: "YYYY", Padding: 3, ResetFreq: "yearly"},
}

// Format is how the numbers of one kind look, and when they start again at one.
type Format struct {
	Prefix     string `json:"prefix"`
	Separator  string `json:"separator"`
	DateFormat string `json:"date_format"` // a key of dateParts
	Padding    int    `json:"padding"`
	ResetFreq  string `json:"reset_freq"` // a key of restarts
}

// period is a length of time: how Go writes it, and how fine it is (1 a year, 2 a month, 3 a day).
type period struct {
	layout string
	fine   int
}

var (
	dateParts = map[string]period{
		"": {}, "YYYY": {"2006", 1}, "MMYY": {"0106", 2}, "YYMMDD": {"060102", 3}, "YYYYMMDD": {"20060102", 3}, "DDMMYY": {"020106", 3},
	}
	restarts = map[string]period{"never": {}, "yearly": {"2006", 1}, "monthly": {"200601", 2}, "daily": {"20060102", 3}}
)

// check refuses a format that cannot work, above all one that would give the same number twice.
func (f Format) check() error {
	part, known := dateParts[f.DateFormat]
	if !known {
		return refuse.Because("Choose one of the date formats in the list.")
	}
	restart, known := restarts[f.ResetFreq]
	if !known {
		return refuse.Because("Choose when the numbers start again: never, daily, monthly or yearly.")
	}
	switch {
	case restart.fine > part.fine:
		return refuse.Because("Numbers that start again %s need a date that changes as often, or the same number would come twice.", f.ResetFreq)
	case f.Padding < 0 || f.Padding > 12:
		return refuse.Because("The number can have up to 12 digits.")
	case len(f.Prefix) > 30 || len(f.Separator) > 3:
		return refuse.Because("The prefix can have up to 30 characters and the separator up to 3.")
	}
	return nil
}

// number writes one number: prefix, date and counter, with the separator in between.
func (f Format) number(val int64, at time.Time) string {
	parts := make([]string, 0, 3)
	if f.Prefix != "" {
		parts = append(parts, f.Prefix)
	}
	if layout := dateParts[f.DateFormat].layout; layout != "" {
		parts = append(parts, at.Format(layout))
	}
	return strings.Join(append(parts, fmt.Sprintf("%0*d", f.Padding, val)), f.Separator)
}

// startsAgain reports whether a counter that counts since a moment starts at one again by now.
func (f Format) startsAgain(since, now time.Time) bool {
	layout := restarts[f.ResetFreq].layout
	return layout != "" && since.In(now.Location()).Format(layout) != now.Format(layout)
}
