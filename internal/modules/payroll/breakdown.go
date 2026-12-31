package payroll

import (
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// AmountItem is a labelled money figure on a payslip breakdown (earnings/deductions row).
type AmountItem struct {
	Label  string
	Amount decimal.Decimal
}

// PayslipBreakdown is the single source of truth for the figures shown on a payslip,
// shared by the JSON payslip view AND the PDF document adapter so the two never drift.
// All amounts are decimals; the caller formats for its surface.
type PayslipBreakdown struct {
	GrossPay        decimal.Decimal
	BasicSalary     decimal.Decimal // the basic pay line; gross on old payslips without lines
	TotalEarnings   decimal.Decimal // gross plus expense claims repaid with the pay
	PAYE            decimal.Decimal
	NSSF            decimal.Decimal // employee tiers 1+2
	SHIF            decimal.Decimal // SHIF/NHIF
	HousingLevy     decimal.Decimal
	OtherDeductions decimal.Decimal // anything in (gross - net) not covered by the statutory rows
	TotalDeductions decimal.Decimal // total earnings - net
	NetPay          decimal.Decimal

	Earnings   []AmountItem // ordered earnings rows for the two-column payslip layout
	Deductions []AmountItem // ordered deduction rows (statutory + other)

	// The rest explains the pay and is not part of the two columns, so it never changes net pay.
	Benefits    []AmountItem // taxed or given, but not paid in cash with this payslip
	Relief      []AmountItem // tax relief already taken off the PAYE
	Employer    []AmountItem // what the employer pays on top
	NotDeducted []AmountItem // left for later months, or still owed
}

// BuildPayslipBreakdown derives the earnings/deductions/net figures from a stored
// payslip. It is the ONE place that decides how net pay decomposes, so the JSON view
// and the PDF render identical numbers. Statutory deductions come from the dedicated
// columns; any residual (gross - net - statutory) is grouped under "Other Deductions"
// so the deduction column always sums exactly to (gross - net).
func BuildPayslipBreakdown(ps *ent.Payslip) PayslipBreakdown {
	nssf := ps.NssfEmployeeTier1.Add(ps.NssfEmployeeTier2)
	totalDeductions := ps.GrossPay.Sub(ps.NetPay)

	statutory := ps.Paye.Add(nssf).Add(ps.ShifOrNhifContribution).Add(ps.HousingLevy)
	other := totalDeductions.Sub(statutory)
	if other.IsNegative() {
		other = decimal.Zero
	}

	b := PayslipBreakdown{
		GrossPay:        ps.GrossPay,
		BasicSalary:     ps.GrossPay,
		TotalEarnings:   ps.GrossPay,
		PAYE:            ps.Paye,
		NSSF:            nssf,
		SHIF:            ps.ShifOrNhifContribution,
		HousingLevy:     ps.HousingLevy,
		OtherDeductions: other,
		TotalDeductions: totalDeductions,
		NetPay:          ps.NetPay,
	}

	b.Earnings = []AmountItem{
		{Label: "Gross Pay", Amount: ps.GrossPay},
	}
	b.Deductions = []AmountItem{
		{Label: "PAYE", Amount: ps.Paye},
		{Label: "NSSF", Amount: nssf},
		{Label: "SHIF / NHIF", Amount: ps.ShifOrNhifContribution},
		{Label: "Housing Levy", Amount: ps.HousingLevy},
	}
	if other.IsPositive() {
		b.Deductions = append(b.Deductions, AmountItem{Label: "Other Deductions", Amount: other})
	}
	return b
}

// BuildPayslipBreakdownWithLines is BuildPayslipBreakdown but, when itemised payslip_line rows
// exist, it replaces the lumped "Gross Pay" earning and the statutory rows with one row per item
// (Basic Pay, House Allowance, N.S.S.F. Tier I/II, a loan, a loss), as section 20 of the Employment
// Act asks: gross pay, every deduction and what each one is for. Earnings less deductions is net pay;
// what does not change net pay has lists of its own. Payslips without lines keep the aggregate rows.
func BuildPayslipBreakdownWithLines(ps *ent.Payslip, lines []*ent.PayslipLine) PayslipBreakdown {
	b := BuildPayslipBreakdown(ps)
	if len(lines) == 0 {
		return b
	}
	b.Earnings, b.Deductions, b.BasicSalary = nil, nil, decimal.Zero
	// A claim is repaid with net pay but is not part of gross: it stands with the earnings, so the two
	// columns still end at net pay.
	lists := map[string]*[]AmountItem{
		secEarningCash: &b.Earnings, secReimbursement: &b.Earnings,
		secBeforeTax: &b.Deductions, secTax: &b.Deductions, secAfterPaye: &b.Deductions,
		secBenefitNonCash: &b.Benefits, secRelief: &b.Relief, secEmployer: &b.Employer, secShortfall: &b.NotDeducted,
	}
	reimbursed := decimal.Zero
	for _, l := range lines {
		section, amount := LineAmount(l)
		list := lists[section]
		if list == nil || amount.IsZero() {
			continue
		}
		*list = append(*list, AmountItem{Label: l.Label, Amount: amount})
		if l.Code == "basic" {
			b.BasicSalary = b.BasicSalary.Add(amount)
		}
		if section == secReimbursement {
			reimbursed = reimbursed.Add(amount)
		}
	}
	// Net pay includes the claims, so total deductions are gross + claims - net.
	b.TotalEarnings = ps.GrossPay.Add(reimbursed)
	b.TotalDeductions = b.TotalEarnings.Sub(ps.NetPay)
	statutory := ps.Paye.Add(b.NSSF).Add(ps.ShifOrNhifContribution).Add(ps.HousingLevy)
	b.OtherDeductions = decimal.Max(b.TotalDeductions.Sub(statutory), decimal.Zero)
	return b
}
