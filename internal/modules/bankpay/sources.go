package bankpay

import (
	"context"
	"fmt"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/advance"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/consultantvoucher"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// What a file can pay.
const (
	SourcePayroll  = "payroll"
	SourceCasual   = "casual"
	SourceVouchers = "vouchers"
	SourceAdvances = "advances"
)

// Query says which payments to look at.
type Query struct {
	Month    time.Time // the first of the month
	People   people.Filter
	Currency string // of payments that do not name one themselves
}

// Due is one payment, whether it can be paid now or not.
type Due struct {
	ID         uuid.UUID
	EmployeeID uuid.UUID // who gets the money; uuid.Nil when nobody on the staff does
	// Name, Phone and IDNumber are of somebody without a staff record.
	Name, Phone, IDNumber string

	Amount    decimal.Decimal
	Currency  string // blank for the currency of the person's salary
	Method    string // blank for the person's own payout method
	Reference string // blank for the staff number
	Narration string
	Out       Reason // why it is not paid, when that is already known
	Sent      bool   // also handed to Treasury for payment
	// Settled is when the payment was last decided on. An account that changed later is pointed out.
	Settled time.Time
}

// source finds the payments of one kind.
type source func(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, q Query) ([]Due, error)

var sources = map[string]source{
	SourcePayroll:  payrollDues,
	SourceCasual:   casualDues,
	SourceVouchers: voucherDues,
	SourceAdvances: advanceDues,
}

var (
	notApproved = Reason{"not_approved", "Not approved yet"}
	alreadyPaid = Reason{"paid", "Already paid"}
)

// payrollDues are the payslips of a month. The outlet is the one of the payslip, as in a payroll run.
func payrollDues(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, q Query) ([]Due, error) {
	who := q.People
	who.OutletID = nil
	find := orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.PaymentPeriod(q.Month), payslip.DeleteStatus(false),
		payslip.PayrollStatus("complete"), who.On(tenantID, payslip.FieldEmployeeID))
	if q.People.OutletID != nil {
		find = find.Where(payslip.OutletID(*q.People.OutletID))
	}
	rows, err := find.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("bank file: payslips: %w", err)
	}
	out := make([]Due, 0, len(rows))
	for _, r := range rows {
		d := Due{ID: r.ID, EmployeeID: r.EmployeeID, Amount: r.NetPay, Narration: "Salary " + q.Month.Format("January 2006"), Sent: r.BatchRef != nil && *r.BatchRef != "", Settled: r.UpdatedAt}
		switch {
		case r.Published:
			d.Out = alreadyPaid
		case r.ApprovalStatus != "approved":
			d.Out = notApproved
		}
		out = append(out, d)
	}
	return out, nil
}

// casualDues are the casual payments of a month. A worker somebody else paid already is not paid
// again: the money goes to the person who paid them, unless they used an advance for it. A direct
// payment can also be to somebody without a staff record, who is only named on the payment.
func casualDues(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, q Query) ([]Due, error) {
	find := orm.CasualPayment.Query().Where(casualpayment.TenantID(tenantID), casualpayment.DeleteStatus(false),
		InMonth(q.Month, casualpayment.FieldPayrollMonth, casualpayment.FieldPaymentDate, casualpayment.FieldWorkDate, casualpayment.FieldCreatedAt))
	if q.People.Any() {
		find = find.Where(casualpayment.Or(
			casualpayment.And(casualpayment.SettlementModeEQ(casualpayment.SettlementModeDirectPayout), q.People.On(tenantID, casualpayment.FieldEmployeeID)),
			casualpayment.And(casualpayment.SettlementModeEQ(casualpayment.SettlementModeReimburseEngager), q.People.On(tenantID, casualpayment.FieldEngagedByEmployeeID)),
		))
	}
	rows, err := find.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("bank file: casual payments: %w", err)
	}
	out := make([]Due, 0, len(rows))
	for _, r := range rows {
		d := Due{ID: r.ID, Name: strings.TrimSpace(r.WorkerName), Phone: strings.TrimSpace(r.WorkerPhone), IDNumber: strings.TrimSpace(r.WorkerIDNumber),
			Amount: r.Amount, Currency: q.Currency, Method: r.PaymentOption, Narration: "Casual work " + q.Month.Format("January 2006")}
		payee := r.EmployeeID
		refund := r.SettlementMode == casualpayment.SettlementModeReimburseEngager
		if refund {
			payee = r.EngagedByEmployeeID
			d.Narration = "Refund for casual work"
		}
		if payee != nil {
			d.EmployeeID = *payee
		}
		switch {
		case r.Status == casualpayment.StatusPaid:
			d.Out = alreadyPaid
		case r.Status != casualpayment.StatusApproved:
			d.Out = notApproved
		case refund && r.ImprestAdvanceID != nil:
			d.Out = Reason{"from_advance", "Paid from an advance"}
		case refund && payee == nil:
			d.Out = Reason{"no_payee", "It does not say who paid this worker and gets the money back"}
		case payee == nil && d.Name == "":
			d.Out = Reason{"no_payee", "Nobody is named to get this money"}
		}
		out = append(out, d)
	}
	return out, nil
}

// voucherDues are the consultant vouchers of a month.
func voucherDues(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, q Query) ([]Due, error) {
	rows, err := orm.ConsultantVoucher.Query().Where(consultantvoucher.TenantID(tenantID), consultantvoucher.DeleteStatus(false),
		q.People.On(tenantID, consultantvoucher.FieldEmployeeID),
		InMonth(q.Month, consultantvoucher.FieldPeriod, consultantvoucher.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("bank file: consultant vouchers: %w", err)
	}
	out := make([]Due, 0, len(rows))
	for _, r := range rows {
		d := Due{ID: r.ID, EmployeeID: r.EmployeeID, Amount: r.NetAmount, Currency: r.Currency, Reference: r.DocNumber,
			Narration: "Consultancy " + q.Month.Format("January 2006"), Sent: r.BatchRef != ""}
		switch r.Status {
		case consultantvoucher.StatusApproved:
		case consultantvoucher.StatusPaid:
			d.Out = alreadyPaid
		default:
			d.Out = notApproved
		}
		out = append(out, d)
	}
	return out, nil
}

// advanceDues are the salary advances issued in a month. An advance does not record that it was paid
// out, but one that is being repaid was.
func advanceDues(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, q Query) ([]Due, error) {
	rows, err := orm.Advance.Query().Where(advance.TenantID(tenantID), q.People.On(tenantID, advance.FieldEmployeeID),
		InMonth(q.Month, advance.FieldIssueDate, advance.FieldCreatedAt),
		advance.Or(advance.Approved(true), advance.IsActive(true))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("bank file: advances: %w", err)
	}
	out := make([]Due, 0, len(rows))
	for _, r := range rows {
		d := Due{ID: r.ID, EmployeeID: r.EmployeeID, Amount: r.AmountIssued, Narration: "Salary advance"}
		switch {
		case !r.Approved:
			d.Out = notApproved
		case !r.IsActive || r.AmountRepaid.IsPositive():
			d.Out = alreadyPaid
		}
		out = append(out, d)
	}
	return out, nil
}

// InMonth keeps the rows whose first filled date falls in the month.
func InMonth(month time.Time, columns ...string) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		day := "COALESCE("
		for i, c := range columns {
			if i > 0 {
				day += ", "
			}
			day += s.C(c)
		}
		day += ")"
		s.Where(entsql.P(func(b *entsql.Builder) {
			b.WriteString(day + " >= ").Arg(month)
			b.WriteString(" AND " + day + " < ").Arg(month.AddDate(0, 1, 0))
		}))
	}
}
