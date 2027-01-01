// Package payemails sends the papers about pay to the people they belong to: payslips, a leaver's final
// payslip, consultant vouchers, advices of casual payments and the documents of somebody who left. Every
// e-mail is a row that waits for its time and keeps what became of it.
package payemails

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/consultantvoucher"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

// What an e-mail is about.
const (
	KindPayslip = payrollsettings.PaperPayslip
	KindFinal   = payrollsettings.PaperFinal
	KindVoucher = payrollsettings.PaperVoucher
	KindCasual  = payrollsettings.PaperCasual
	KindExit    = payrollsettings.PaperExit

	KindTaxCard     = payrollsettings.PaperTaxCard
	KindTaxReminder = payrollsettings.PaperTaxReminder
)

// Kinds are all of them, in the order the screens show them.
var Kinds = payrollsettings.Papers

// MetaWorkerEmail is the casual payment metadata key with the address of somebody without a staff record.
const MetaWorkerEmail = payroll.MetaWorkerEmail

// Item is one paper about pay and whom it belongs to.
type Item struct {
	Kind       string          `json:"kind"`
	ID         uuid.UUID       `json:"id"`
	EmployeeID *uuid.UUID      `json:"employee_id,omitempty"` // nil without a staff record
	Name       string          `json:"name"`
	Number     string          `json:"employee_number,omitempty"`
	Email      string          `json:"email"`
	Employment string          `json:"employment_type,omitempty"`
	Amount     decimal.Decimal `json:"amount"`
	Currency   string          `json:"currency"`
	Month      time.Time       `json:"-"` // for a tax card January of its year
	LastDay    *time.Time      `json:"-"`
	Deadline   time.Time       `json:"-"`                   // the last day to file, of a tax card
	Work       string          `json:"work,omitempty"`      // what a casual payment is for
	Reference  string          `json:"reference,omitempty"` // the number of a voucher
	Ready      bool            `json:"ready"`
	NotReady   string          `json:"not_ready,omitempty"`
}

// query says which papers to look at: the ones named by IDs, else those of the month.
type query struct {
	month  time.Time
	ids    []uuid.UUID
	people people.Filter
}

type source func(s *Service, ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error)

// sources find the papers of a kind. Payslips and final payslips are one source: whether a payslip is
// somebody's last is on the exit.
var sources = map[string]source{
	KindPayslip: (*Service).payslips, KindFinal: (*Service).payslips,
	KindVoucher: (*Service).vouchers, KindCasual: (*Service).casuals, KindExit: (*Service).exits,
	KindTaxCard: (*Service).taxCards, KindTaxReminder: (*Service).taxReminders,
}

// Papers lists what the people paid in a month can be sent, of one kind or of all. Tax cards are about a
// year and have a list of their own.
func (s *Service) Papers(ctx context.Context, tenantID uuid.UUID, month time.Time, kind string, who people.Filter) ([]Item, error) {
	var out []Item
	for _, k := range Kinds {
		if ofYear(k) || k == KindFinal || kind != "" && kind != k && !(k == KindPayslip && kind == KindFinal) {
			continue // final payslips come with the payslips
		}
		items, err := sources[k](s, ctx, tenantID, query{month: month, people: who})
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if kind == "" || it.Kind == kind {
				out = append(out, it)
			}
		}
	}
	if err := s.identify(ctx, tenantID, out); err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b Item) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

// named loads the papers behind a list of references. One that is gone is left out.
func (s *Service) named(ctx context.Context, tenantID uuid.UUID, refs []Ref) ([]Item, error) {
	ids := map[string][]uuid.UUID{}
	for _, r := range refs {
		kind := r.Kind
		if kind == KindFinal {
			kind = KindPayslip
		}
		if sources[kind] != nil {
			ids[kind] = append(ids[kind], r.ID)
		}
	}
	var out []Item
	for _, k := range Kinds {
		if len(ids[k]) == 0 {
			continue
		}
		items, err := sources[k](s, ctx, tenantID, query{ids: ids[k]})
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, s.identify(ctx, tenantID, out)
}

func (s *Service) payslips(ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error) {
	find := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.DeleteStatus(false), payslip.PayrollStatus("complete"))
	if q.ids != nil {
		find = find.Where(payslip.IDIn(q.ids...))
	} else {
		// The outlet is the one of the payslip, as in a payroll run.
		who := q.people
		who.OutletID = nil
		find = find.Where(payslip.PaymentPeriod(q.month), who.On(tenantID, payslip.FieldEmployeeID))
		if q.people.OutletID != nil {
			find = find.Where(payslip.OutletID(*q.people.OutletID))
		}
	}
	rows, err := find.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("pay emails: payslips: %w", err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	final := map[uuid.UUID]time.Time{}
	if len(ids) > 0 {
		left, err := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID), employeeexit.FinalPayslipIDIn(ids...),
			employeeexit.StatusNEQ(employeeexit.StatusCancelled)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("pay emails: final payslips: %w", err)
		}
		for _, x := range left {
			final[*x.FinalPayslipID] = x.LastWorkingDay
		}
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		it := Item{Kind: KindPayslip, ID: r.ID, EmployeeID: &r.EmployeeID, Amount: r.NetPay, Currency: "KES", Employment: r.PayType}
		if r.PaymentPeriod != nil {
			it.Month = *r.PaymentPeriod
		}
		if day, ok := final[r.ID]; ok {
			it.Kind, it.LastDay = KindFinal, &day
		}
		out = append(out, it.ready(payroll.IsReleased(r), "The payroll is not approved yet"))
	}
	return out, nil
}

func (s *Service) vouchers(ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error) {
	find := s.orm.ConsultantVoucher.Query().Where(consultantvoucher.TenantID(tenantID), consultantvoucher.DeleteStatus(false))
	if q.ids != nil {
		find = find.Where(consultantvoucher.IDIn(q.ids...))
	} else {
		find = find.Where(q.people.On(tenantID, consultantvoucher.FieldEmployeeID),
			bankpay.InMonth(q.month, consultantvoucher.FieldPeriod, consultantvoucher.FieldCreatedAt))
	}
	rows, err := find.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("pay emails: consultant vouchers: %w", err)
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		it := Item{Kind: KindVoucher, ID: r.ID, EmployeeID: &r.EmployeeID, Amount: r.NetAmount, Currency: cmp.Or(r.Currency, "KES"),
			Reference: r.DocNumber, Month: r.CreatedAt}
		if r.Period != nil {
			it.Month = *r.Period
		}
		out = append(out, it.ready(r.Status == consultantvoucher.StatusApproved || r.Status == consultantvoucher.StatusPaid, "The voucher is not approved yet"))
	}
	return out, nil
}

// casuals are payments for a piece of work. When somebody on the staff paid the worker, the money and
// the advice go to them.
func (s *Service) casuals(ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error) {
	find := s.orm.CasualPayment.Query().Where(casualpayment.TenantID(tenantID), casualpayment.DeleteStatus(false))
	if q.ids != nil {
		find = find.Where(casualpayment.IDIn(q.ids...))
	} else {
		find = find.Where(bankpay.InMonth(q.month, casualpayment.FieldPayrollMonth, casualpayment.FieldPaymentDate, casualpayment.FieldWorkDate, casualpayment.FieldCreatedAt))
		if q.people.Any() {
			find = find.Where(casualpayment.Or(
				casualpayment.And(casualpayment.SettlementModeEQ(casualpayment.SettlementModeDirectPayout), q.people.On(tenantID, casualpayment.FieldEmployeeID)),
				casualpayment.And(casualpayment.SettlementModeEQ(casualpayment.SettlementModeReimburseEngager), q.people.On(tenantID, casualpayment.FieldEngagedByEmployeeID)),
			))
		}
	}
	rows, err := find.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("pay emails: casual payments: %w", err)
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		it := Item{Kind: KindCasual, ID: r.ID, EmployeeID: r.EmployeeID, Amount: r.Amount, Currency: "KES", Employment: "casual",
			Work: cmp.Or(strings.TrimSpace(r.TaskDescription), "casual work"), Month: r.CreatedAt}
		for _, day := range []*time.Time{r.WorkDate, r.PaymentDate, r.PayrollMonth} {
			if day != nil {
				it.Month = *day
			}
		}
		if r.SettlementMode == casualpayment.SettlementModeReimburseEngager {
			it.EmployeeID = r.EngagedByEmployeeID
		}
		if it.EmployeeID == nil {
			it.Name = strings.TrimSpace(r.WorkerName)
			it.Email, _ = r.Metadata[MetaWorkerEmail].(string)
		}
		out = append(out, it.ready(r.Status == casualpayment.StatusApproved || r.Status == casualpayment.StatusPaid, "The payment is not approved yet"))
	}
	return out, nil
}

func (s *Service) exits(ctx context.Context, tenantID uuid.UUID, q query) ([]Item, error) {
	find := s.orm.EmployeeExit.Query().Where(employeeexit.TenantID(tenantID),
		employeeexit.StatusIn(employeeexit.StatusOpen, employeeexit.StatusClosed))
	if q.ids != nil {
		find = find.Where(employeeexit.IDIn(q.ids...))
	} else {
		find = find.Where(q.people.On(tenantID, employeeexit.FieldEmployeeID), bankpay.InMonth(q.month, employeeexit.FieldLastWorkingDay))
	}
	rows, err := find.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("pay emails: exits: %w", err)
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		it := Item{Kind: KindExit, ID: r.ID, EmployeeID: &r.EmployeeID, Currency: "KES", Month: r.LastWorkingDay, LastDay: &r.LastWorkingDay}
		out = append(out, it.ready(r.Status == employeeexit.StatusClosed, "The exit is not closed yet"))
	}
	return out, nil
}

func (it Item) ready(ok bool, why string) Item {
	it.Month = firstOfMonth(it.Month)
	if it.Ready = ok; !ok {
		it.NotReady = why
	}
	return it
}

// identify fills in the names, staff numbers, addresses and employment types of the staff.
func (s *Service) identify(ctx context.Context, tenantID uuid.UUID, items []Item) error {
	var ids []uuid.UUID
	for _, it := range items {
		if it.EmployeeID != nil {
			ids = append(ids, *it.EmployeeID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	who, err := s.staff.People(ctx, tenantID, ids...)
	if err != nil {
		return err
	}
	mail, err := s.staff.Addresses(ctx, tenantID, ids...)
	if err != nil {
		return err
	}
	jobs, err := s.orm.HRDetails.Query().Where(hrdetails.TenantID(tenantID), hrdetails.EmployeeIDIn(ids...)).
		Order(ent.Asc(hrdetails.FieldCreatedAt)).All(ctx)
	if err != nil {
		return fmt.Errorf("pay emails: employment: %w", err)
	}
	kind := map[uuid.UUID]string{}
	for _, j := range jobs {
		kind[j.EmployeeID] = j.EmploymentType
	}
	for i := range items {
		id := items[i].EmployeeID
		if id == nil {
			continue
		}
		p := who[*id]
		items[i].Name, items[i].Number, items[i].Email = p.Name, p.EmployeeNumber, mail[*id]
		items[i].Employment = cmp.Or(kind[*id], items[i].Employment)
	}
	return nil
}

func firstOfMonth(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}
