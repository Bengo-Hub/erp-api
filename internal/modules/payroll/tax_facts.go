package payroll

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipline"
)

// MedicalFundCode is the payslip line of a contribution to a post-retirement medical fund.
const MedicalFundCode = "post_retirement_medical"

// TaxFact is what the returns to KRA need to know about a payslip beyond its totals. It is read from the
// stored lines, so nothing is calculated a second time.
type TaxFact struct {
	// Cash is the gross pay without the earnings that are not taxed with the month's pay: per diem
	// within the daily limit, other tax-free income and lump sums of final pay.
	Cash decimal.Decimal
	// LumpSum is the final pay that is taxed by a rule of its own (severance spread over the years
	// worked, pay instead of notice) and LumpSumTax the PAYE on it. The returns list both apart: the
	// month's chargeable pay and its tax must agree with each other.
	LumpSum, LumpSumTax decimal.Decimal
	// MedicalFund is what the person paid into a post-retirement medical fund, and Scheme into a pension
	// or provident fund. Only a part of either may be deductible.
	MedicalFund, Scheme decimal.Decimal
}

// TaxFacts reads the facts of the given payslips. A payslip without lines keeps its gross.
func TaxFacts(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, slips []*ent.Payslip) (map[uuid.UUID]TaxFact, error) {
	out := make(map[uuid.UUID]TaxFact, len(slips))
	ids := make([]uuid.UUID, 0, len(slips))
	for _, p := range slips {
		out[p.ID] = TaxFact{Cash: p.GrossPay}
		ids = append(ids, p.ID)
	}
	for some := range slices.Chunk(ids, 1000) {
		lines, err := orm.PayslipLine.Query().Where(payslipline.TenantID(tenantID), payslipline.PayslipIDIn(some...),
			payslipline.Or(
				payslipline.And(payslipline.Section(secEarningCash), payslipline.Taxable(false)),
				payslipline.Code(LumpSumTaxCode),
				payslipline.And(payslipline.Section(secAfterPaye), payslipline.CodeIn(MedicalFundCode, "pension", "provident_fund")),
			)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("payroll: read the tax lines of payslips: %w", err)
		}
		for _, l := range lines {
			f := out[l.PayslipID]
			switch {
			case l.Section == secEarningCash:
				f.Cash = f.Cash.Sub(l.CashAmount)
			case l.Code == LumpSumTaxCode:
				f.LumpSum, f.LumpSumTax = l.TaxableAmount, l.CashAmount
			case l.Code == MedicalFundCode:
				f.MedicalFund = f.MedicalFund.Add(l.CashAmount)
			default:
				f.Scheme = f.Scheme.Add(l.CashAmount)
			}
			out[l.PayslipID] = f
		}
	}
	return out, nil
}
