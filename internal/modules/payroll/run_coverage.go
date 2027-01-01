package payroll

import (
	"context"
	"fmt"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/payrollrunjob"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
)

// CoveragePerson is somebody whose payslip and pay do not agree.
type CoveragePerson struct {
	EmployeeID     uuid.UUID `json:"employee_id"`
	EmployeeName   string    `json:"employee_name"`
	EmployeeNumber string    `json:"employee_number,omitempty"`
	// NetPay is what a run gives now, PayslipNet what the payslip says.
	NetPay     *decimal.Decimal `json:"net_pay,omitempty"`
	PayslipNet *decimal.Decimal `json:"payslip_net,omitempty"`
}

// RunCoverage compares the payslips of a month with what a run for everybody gives now. Every page that
// shows a part of a payroll uses it to say who is not on it.
type RunCoverage struct {
	Period   string `json:"payment_period"`
	Expected int    `json:"expected"` // people a run pays
	Payslips int    `json:"payslips"`
	// Missing have pay for the month and no payslip, Changed an open payslip with another amount, Extra
	// an open payslip although a run does not pay them any more.
	Missing []CoveragePerson `json:"missing"`
	Changed []CoveragePerson `json:"changed"`
	Extra   []CoveragePerson `json:"extra"`
	// LeftOut get no payslip until HR fills in what the message names.
	LeftOut []RunIssue `json:"left_out"`
	// Attendance names the days of an open payroll that are paid although they are empty, flagged or
	// without a clock-out, so the person who approves it sees them too.
	Attendance []RunIssue `json:"attendance"`
}

// posted reports a payslip that is in the books or paid, so a new run leaves it as it is.
func posted(p *ent.Payslip) bool {
	return p.Published || p.ApprovalStatus == "approved" && p.BatchRef != nil
}

// RunCoverage works out the comparison for one month and outlet. A month without payslips has nothing to
// compare. A month that is posted in full is compared until the end of the month after it; later changes
// to the staff list say nothing about it.
func (s *Service) RunCoverage(ctx context.Context, tenantID uuid.UUID, month time.Time, outletID uuid.UUID, now time.Time) (*RunCoverage, error) {
	c := &RunCoverage{Period: month.Format(yearMonth), Missing: []CoveragePerson{}, Changed: []CoveragePerson{}, Extra: []CoveragePerson{}, LeftOut: []RunIssue{}, Attendance: []RunIssue{}}
	rows, err := s.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.PaymentPeriod(month), payslip.DeleteStatus(false)).
		Select(payslip.FieldEmployeeID, payslip.FieldOutletID, payslip.FieldNetPay, payslip.FieldApprovalStatus, payslip.FieldPublished, payslip.FieldBatchRef).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("payroll: coverage: %w", err)
	}
	slips := make(map[uuid.UUID]*ent.Payslip, len(rows))
	open := map[uuid.UUID]bool{}
	for _, p := range rows {
		slips[p.EmployeeID] = p
		if outletID != uuid.Nil && (p.OutletID == nil || *p.OutletID != outletID) {
			continue
		}
		c.Payslips++
		if !posted(p) {
			open[p.EmployeeID] = true
		}
	}
	c.Expected = c.Payslips
	current, err := s.PayrollMonth(ctx, tenantID, now)
	if err != nil {
		return nil, err
	}
	if c.Payslips == 0 || len(open) == 0 && month.Before(current.AddDate(0, -1, 0)) {
		return c, nil
	}

	recovers, err := s.lastRunRecovered(ctx, tenantID, month)
	if err != nil {
		return nil, err
	}
	rep, err := s.RunAll(ctx, RunParams{TenantID: tenantID, OutletID: outletID, Period: month, RecoverAdvances: recovers})
	if err != nil {
		return nil, err
	}
	c.Expected = len(rep.Lines)
	for _, i := range rep.Issues {
		if open[i.EmployeeID] && (i.Code == IssueEmptyDays || i.Code == IssueAttendance) {
			c.Attendance = append(c.Attendance, i)
		}
	}
	for _, l := range rep.Lines {
		net := l.Result.NetPay.Round(2)
		who := CoveragePerson{EmployeeID: l.EmployeeID, EmployeeName: l.EmployeeName, EmployeeNumber: l.EmployeeNumber, NetPay: &net}
		switch slip := slips[l.EmployeeID]; {
		case slip == nil:
			c.Missing = append(c.Missing, who)
		case open[l.EmployeeID] && !slip.NetPay.Equal(net):
			who.PayslipNet = &slip.NetPay
			c.Changed = append(c.Changed, who)
		}
		delete(open, l.EmployeeID)
	}
	for _, i := range rep.LeftOut() {
		if slips[i.EmployeeID] == nil {
			c.LeftOut = append(c.LeftOut, i)
		}
	}
	gone := make([]uuid.UUID, 0, len(open))
	for id := range open {
		gone = append(gone, id)
	}
	names := s.EmployeeLabels(ctx, tenantID, gone)
	for _, p := range rows {
		if open[p.EmployeeID] {
			who := names[p.EmployeeID]
			c.Extra = append(c.Extra, CoveragePerson{EmployeeID: p.EmployeeID, EmployeeName: who.Name, EmployeeNumber: who.Number, PayslipNet: &p.NetPay})
		}
	}
	return c, nil
}

// lastRunRecovered reports whether the last finished run of a month took salary advances back, which is
// what a run does unless HR switched it off.
func (s *Service) lastRunRecovered(ctx context.Context, tenantID uuid.UUID, month time.Time) (bool, error) {
	job, err := s.orm.PayrollRunJob.Query().Where(payrollrunjob.TenantID(tenantID), payrollrunjob.Period(month),
		payrollrunjob.StatusEQ(payrollrunjob.StatusCompleted)).Order(ent.Desc(payrollrunjob.FieldCreatedAt)).First(ctx)
	if ent.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("payroll: last run: %w", err)
	}
	recovers, set := job.Params["recover_advances"].(bool)
	return recovers || !set, nil
}

// RunCounts is where the payslips of a month stand. Each payslip counts once.
type RunCounts struct {
	Draft    int `json:"draft"`
	Pending  int `json:"pending"`
	Approved int `json:"approved"`
	Rejected int `json:"rejected"`
	Posted   int `json:"posted"`
	Paid     int `json:"paid"`
}

// MonthTotals is one payroll month in the list of payrolls.
type MonthTotals struct {
	Period   time.Time       `json:"payment_period"`
	Payslips int             `json:"payslips"`
	GrossPay decimal.Decimal `json:"gross_pay"`
	NetPay   decimal.Decimal `json:"net_pay"`
	RunCounts
}

// PayrollMonths adds up the payslips a filter picks, one row a month, the newest first.
func (s *Service) PayrollMonths(ctx context.Context, tenantID uuid.UUID, f PayslipFilter) ([]MonthTotals, error) {
	sum := func(column, name string) ent.AggregateFunc {
		return func(sel *entsql.Selector) string {
			return entsql.As("COALESCE(SUM("+sel.C(column)+"), 0)", name)
		}
	}
	const inBooks = "(published OR approval_status = 'approved' AND batch_ref IS NOT NULL)"
	count := func(name, where string) ent.AggregateFunc {
		return func(*entsql.Selector) string { return entsql.As("COUNT(*) FILTER (WHERE "+where+")", name) }
	}
	months := []MonthTotals{}
	err := s.payslips(tenantID, f).Where(payslip.PaymentPeriodNotNil()).Order(ent.Desc(payslip.FieldPaymentPeriod)).
		GroupBy(payslip.FieldPaymentPeriod).
		Aggregate(
			func(*entsql.Selector) string { return entsql.As("COUNT(*)", "payslips") },
			sum(payslip.FieldGrossPay, "gross_pay"), sum(payslip.FieldNetPay, "net_pay"),
			count("paid", "published"), count("posted", "NOT published AND "+inBooks),
			count("approved", "NOT "+inBooks+" AND approval_status = 'approved'"),
			count("pending", "NOT "+inBooks+" AND approval_status = 'pending'"),
			count("rejected", "NOT "+inBooks+" AND approval_status = 'rejected'"),
			count("draft", "NOT "+inBooks+" AND approval_status NOT IN ('approved', 'pending', 'rejected')"),
		).Scan(ctx, &months)
	if err != nil {
		return nil, fmt.Errorf("payroll: months: %w", err)
	}
	return months, nil
}
