package payroll

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/platform/events"
	"github.com/Bengo-Hub/erp-api/internal/platform/jobs"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Metadata of a casual payment. A copy names the payment its chain began with, and a chain makes at
// most one copy a month, whichever of its payments repeats.
const (
	// MetaWorkerEmail is the address of somebody without a staff record.
	MetaWorkerEmail = "worker_email"

	metaRepeat       = "repeat"
	metaRepeatUntil  = "repeat_until"
	metaRepeatedFrom = "repeated_from"
)

// RepeatMonthly is a payment that comes back every month.
const RepeatMonthly = "monthly"

const yearMonth = "2006-01"

// Repeat says whether a casual payment comes back. Every is blank or RepeatMonthly. Until is the last
// month (YYYY-MM), or blank for until somebody stops it.
type Repeat struct{ Every, Until string }

// RepeatOf reads how a payment comes back.
func RepeatOf(c *ent.CasualPayment) Repeat {
	return Repeat{Every: metaText(c, metaRepeat), Until: metaText(c, metaRepeatUntil)}
}

// RepeatedFrom is the payment a copy began with, or blank.
func RepeatedFrom(c *ent.CasualPayment) string { return metaText(c, metaRepeatedFrom) }

func metaText(c *ent.CasualPayment, key string) string {
	text, _ := c.Metadata[key].(string)
	return text
}

// check refuses a repeat that cannot work. Payroll already pays employees every month, so only
// somebody without a staff record is paid again this way.
func (r *Repeat) check(in *CasualPaymentInput) error {
	if r.Every == "" {
		r.Until = ""
		return nil
	}
	switch {
	case r.Every != RepeatMonthly:
		return refuse.Because("A payment can only repeat every month.")
	case in.SettlementMode != casualpayment.SettlementModeDirectPayout.String() || in.EmployeeID != nil:
		return refuse.Because("Only a payment to a person without a staff record can repeat. Payroll pays employees every month by itself.")
	case in.PayrollMonth == nil:
		return refuse.Because("Choose the payroll month the payment starts in.")
	}
	if r.Until == "" {
		return nil
	}
	last, err := time.Parse(yearMonth, r.Until)
	if err != nil || !last.After(firstOfMonth(*in.PayrollMonth)) {
		return refuse.Because("The last month has to come after the payroll month.")
	}
	return nil
}

// write answers the metadata with this repeat in it.
func (r Repeat) write(meta map[string]any) map[string]any {
	out := maps.Clone(meta)
	if out == nil {
		out = map[string]any{}
	}
	delete(out, metaRepeat)
	delete(out, metaRepeatUntil)
	if r.Every != "" {
		out[metaRepeat] = r.Every
	}
	if r.Until != "" {
		out[metaRepeatUntil] = r.Until
	}
	return out
}

// NextCopy is the month (YYYY-MM) a repeating payment is copied to next, seen from the current month.
// It is blank when no more copies come.
func NextCopy(c *ent.CasualPayment, month time.Time) string {
	r := RepeatOf(c)
	if r.Every == "" || c.PayrollMonth == nil {
		return ""
	}
	last := firstOfMonth(*c.PayrollMonth)
	if last.Before(month) {
		last = month
	}
	if next := last.AddDate(0, 1, 0).Format(yearMonth); r.Until == "" || next <= r.Until {
		return next
	}
	return ""
}

// copyDue reports whether a payment has to be in the list of the month.
func copyDue(c *ent.CasualPayment, month time.Time) bool {
	r := RepeatOf(c)
	return r.Every == RepeatMonthly && c.SettlementMode == casualpayment.SettlementModeDirectPayout && c.EmployeeID == nil &&
		c.PayrollMonth != nil && firstOfMonth(*c.PayrollMonth).Before(month) && (r.Until == "" || month.Format(yearMonth) <= r.Until)
}

// chainOf is the payment a chain of copies began with.
func chainOf(c *ent.CasualPayment) uuid.UUID {
	if id, err := uuid.Parse(RepeatedFrom(c)); err == nil {
		return id
	}
	return c.ID
}

func metaIs(key, value string) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		s.Where(sqljson.ValueEQ(s.C(casualpayment.FieldMetadata), value, sqljson.Path(key)))
	}
}

// PayrollMonth is the current month of a company.
func (s *Service) PayrollMonth(ctx context.Context, tenantID uuid.UUID, now time.Time) (time.Time, error) {
	zone, err := attendance.CompanyZone(ctx, s.orm, tenantID)
	if err != nil {
		return time.Time{}, fmt.Errorf("payroll: company time zone: %w", err)
	}
	return firstOfMonth(now.In(zone)), nil
}

// startRepeat follows up a payment that was just set to repeat. The payment is saved and the hourly job
// makes what is missing, so a failure here is only logged.
func (s *Service) startRepeat(ctx context.Context, c *ent.CasualPayment) {
	if err := s.takeOverChain(ctx, c); err != nil && s.log != nil {
		s.log.Warn("casual payment set to repeat, the follow-up waits for the job", zap.Stringer("payment", c.ID), zap.Error(err))
	}
}

// takeOverChain stops the other payments of a chain from repeating, so that from now on this one gives
// the amount, and makes this month's copy of a payment of an earlier month at once.
func (s *Service) takeOverChain(ctx context.Context, c *ent.CasualPayment) error {
	chain := chainOf(c)
	others, err := s.orm.CasualPayment.Query().Where(casualpayment.TenantID(c.TenantID), casualpayment.IDNEQ(c.ID),
		metaIs(metaRepeat, RepeatMonthly), casualpayment.Or(casualpayment.ID(chain), metaIs(metaRepeatedFrom, chain.String()))).All(ctx)
	if err != nil {
		return fmt.Errorf("casual payment: repeating copies: %w", err)
	}
	for _, o := range others {
		if err := o.Update().SetMetadata(Repeat{}.write(o.Metadata)).Exec(ctx); err != nil {
			return fmt.Errorf("casual payment: stop an older repeat: %w", err)
		}
	}
	month, err := s.PayrollMonth(ctx, c.TenantID, time.Now())
	if err != nil {
		return err
	}
	_, err = s.copyInto(ctx, c.TenantID, month, c)
	return err
}

// copyInto makes the copies of a month that are still missing. They wait for approval, without a
// payment date. A copy somebody deleted does not come back.
func (s *Service) copyInto(ctx context.Context, tenantID uuid.UUID, month time.Time, rows ...*ent.CasualPayment) ([]*ent.CasualPayment, error) {
	due := map[uuid.UUID]*ent.CasualPayment{}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, c := range rows {
		if !copyDue(c, month) {
			continue
		}
		id := uuid.NewSHA1(chainOf(c), []byte(month.Format(yearMonth)))
		if due[id] == nil {
			due[id] = c
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	have, err := s.orm.CasualPayment.Query().Where(casualpayment.TenantID(tenantID), casualpayment.IDIn(ids...)).IDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("casual payment: copies of the month: %w", err)
	}
	for _, id := range have {
		delete(due, id)
	}
	var made []*ent.CasualPayment
	for _, id := range ids {
		c := due[id]
		if c == nil {
			continue
		}
		meta := map[string]any{metaRepeatedFrom: chainOf(c).String()}
		if mail := metaText(c, MetaWorkerEmail); mail != "" {
			meta[MetaWorkerEmail] = mail
		}
		row, err := s.orm.CasualPayment.Create().SetID(id).SetTenantID(tenantID).SetSettlementMode(c.SettlementMode).
			SetWorkerName(c.WorkerName).SetWorkerIDNumber(c.WorkerIDNumber).SetWorkerPhone(c.WorkerPhone).
			SetWageType(c.WageType).SetQuantity(c.Quantity).SetRate(c.Rate).SetAmount(c.Amount).
			SetTaskDescription(c.TaskDescription).SetPaymentOption(c.PaymentOption).SetPayrollMonth(month).
			SetNillableProjectID(c.ProjectID).SetNillableCostCenterID(c.CostCenterID).SetMetadata(meta).Save(ctx)
		if ent.IsConstraintError(err) {
			continue // another request made it
		}
		if err != nil {
			return made, fmt.Errorf("casual payment: copy %s: %w", c.ID, err)
		}
		made = append(made, row)
	}
	return made, nil
}

// RepeatCasualPayments copies every repeating payment into the current month of its company and returns
// the new payments per company. A company that fails does not stop the others.
func (s *Service) RepeatCasualPayments(ctx context.Context, now time.Time) (map[uuid.UUID][]*ent.CasualPayment, error) {
	// The newest first: of two in one chain the later one gives the amount.
	rows, err := s.orm.CasualPayment.Query().Where(casualpayment.DeleteStatus(false), metaIs(metaRepeat, RepeatMonthly)).
		Order(ent.Desc(casualpayment.FieldCreatedAt), ent.Asc(casualpayment.FieldID)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("casual payment: repeating payments: %w", err)
	}
	companies := map[uuid.UUID][]*ent.CasualPayment{}
	for _, c := range rows {
		companies[c.TenantID] = append(companies[c.TenantID], c)
	}
	made := map[uuid.UUID][]*ent.CasualPayment{}
	var failed []error
	for tenantID, list := range companies {
		month, err := s.PayrollMonth(ctx, tenantID, now)
		if err == nil {
			var fresh []*ent.CasualPayment
			if fresh, err = s.copyInto(ctx, tenantID, month, list...); len(fresh) > 0 {
				made[tenantID] = fresh
			}
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("company %s: %w", tenantID, err))
		}
	}
	return made, errors.Join(failed...)
}

// TellManagers sends a notice to the people of a company who manage its payroll.
type TellManagers func(ctx context.Context, tenantID uuid.UUID, notice events.NotificationRequest) error

// StartCasualRepeats runs RepeatCasualPayments every hour until ctx ends, and says which payments wait
// for approval.
func (s *Service) StartCasualRepeats(ctx context.Context, log *zap.Logger, tell TellManagers) {
	log = log.Named("payroll.casual_repeats")
	jobs.Every(ctx, "casual-repeats", 2*time.Minute, time.Hour, func() {
		made, err := s.RepeatCasualPayments(ctx, time.Now())
		if err != nil {
			log.Error("repeating casual payments failed", zap.Error(err))
		}
		for tenantID, rows := range made {
			log.Info("casual payments repeated", zap.Stringer("tenant_id", tenantID), zap.Int("count", len(rows)))
			if err := tell(ctx, tenantID, repeatNotice(rows)); err != nil {
				log.Warn("repeated casual payments not announced", zap.Stringer("tenant_id", tenantID), zap.Error(err))
			}
		}
	})
}

// repeatNotice says what waits. Everybody named is somebody the company pays again this month.
func repeatNotice(rows []*ent.CasualPayment) events.NotificationRequest {
	month := rows[0].PayrollMonth.Format("January 2006")
	names := make([]string, 0, 5)
	for _, c := range rows[:min(len(rows), 5)] {
		names = append(names, c.WorkerName)
	}
	who := strings.Join(names, ", ")
	if more := len(rows) - len(names); more > 0 {
		who += fmt.Sprintf(" and %d more", more)
	}
	return events.NotificationRequest{
		NotificationType: "hrm.casual_payments_repeated", Page: "/payroll/casual-labor?tab=payments",
		Title:   "Monthly payments for " + month + " wait for your approval",
		Message: fmt.Sprintf("These payments repeat every month and are ready for %s: %s. Check the amounts, change what is different this month, then approve them.", month, who),
	}
}
