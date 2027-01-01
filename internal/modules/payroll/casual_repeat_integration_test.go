package payroll

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
)

func TestNextCopy(t *testing.T) {
	month := func(y int, m time.Month) *time.Time {
		d := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		return &d
	}
	now := *month(2027, 1)
	for _, tc := range []struct {
		name  string
		start *time.Time
		r     Repeat
		want  string
		due   bool
	}{
		{"once", month(2026, 12), Repeat{}, "", false},
		{"from last month", month(2026, 12), Repeat{Every: RepeatMonthly}, "2027-02", true},
		{"from this month", month(2027, 1), Repeat{Every: RepeatMonthly}, "2027-02", false},
		{"starts later", month(2027, 3), Repeat{Every: RepeatMonthly}, "2027-04", false},
		{"this month is the last", month(2026, 12), Repeat{Every: RepeatMonthly, Until: "2027-01"}, "", true},
		{"over", month(2026, 10), Repeat{Every: RepeatMonthly, Until: "2026-12"}, "", false},
		{"no month", nil, Repeat{Every: RepeatMonthly}, "", false},
	} {
		c := &ent.CasualPayment{ID: uuid.New(), SettlementMode: casualpayment.SettlementModeDirectPayout, PayrollMonth: tc.start, Metadata: tc.r.write(nil)}
		if got := NextCopy(c, now); got != tc.want {
			t.Errorf("%s: next %q, want %q", tc.name, got, tc.want)
		}
		if got := copyDue(c, now); got != tc.due {
			t.Errorf("%s: due %v", tc.name, got)
		}
	}
}

// A payment that repeats is copied once a month, waits for approval and can be changed there.
func TestIntegration_CasualPaymentRepeats(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	svc, tenant := NewService(client, nil), uuid.New()
	this, err := svc.PayrollMonth(ctx, tenant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	at := func(months int) time.Time { return this.AddDate(0, months, 14) } // the middle of a later month
	in := CasualPaymentInput{WageType: "lump_sum", WorkerName: "Demo Collector", WorkerPhone: "0700000000", TaskDescription: "Rubbish collection",
		Rate: decimal.NewFromInt(3500), PayrollMonth: &this, PaymentOption: "mobile_money", Repeat: &Repeat{Every: RepeatMonthly}}

	for what, change := range map[string]func(*CasualPaymentInput){
		"every week":  func(i *CasualPaymentInput) { i.Repeat = &Repeat{Every: "weekly"} },
		"no month":    func(i *CasualPaymentInput) { i.PayrollMonth = nil },
		"ends before": func(i *CasualPaymentInput) { i.Repeat = &Repeat{Every: RepeatMonthly, Until: this.Format(yearMonth)} },
		"an employee": func(i *CasualPaymentInput) {
			id := client.Employee.Create().SetTenantID(tenant).SetFirstName("Demo").SaveX(ctx).ID
			i.EmployeeID = &id
		},
	} {
		bad := in
		change(&bad)
		if _, err := svc.CreateCasualPayment(ctx, tenant, bad); err == nil {
			t.Errorf("%s: saved", what)
		}
	}

	first, err := svc.CreateCasualPayment(ctx, tenant, in)
	if err != nil {
		t.Fatal(err)
	}
	list := func(f CasualPaymentFilter) []*ent.CasualPayment {
		t.Helper()
		rows, total, err := svc.ListCasualPayments(ctx, tenant, f, 50, 0)
		if err != nil || total != len(rows) {
			t.Fatalf("list: %d of %d, %v", len(rows), total, err)
		}
		return rows
	}
	run := func(when time.Time) []*ent.CasualPayment {
		t.Helper()
		made, err := svc.RepeatCasualPayments(ctx, when)
		if err != nil {
			t.Fatal(err)
		}
		return made[tenant]
	}
	if made := run(at(0)); len(made) != 0 || len(list(CasualPaymentFilter{})) != 1 {
		t.Fatalf("a copy in the month it starts: %v", made)
	}

	// Approved and paid: the cost stays, the copies go on.
	if _, err := svc.ApproveCasualPayment(ctx, tenant, first.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
	client.CasualPayment.UpdateOneID(first.ID).SetStatus("paid").ExecX(ctx)
	made := run(at(1))
	if len(made) != 1 {
		t.Fatalf("copies of the next month: %v", made)
	}
	second := client.CasualPayment.GetX(ctx, made[0].ID)
	if second.Status != casualpayment.StatusPending || !second.Amount.Equal(in.Rate) || second.WorkerPhone != in.WorkerPhone || second.PaymentDate != nil ||
		!second.PayrollMonth.Equal(this.AddDate(0, 1, 0)) || RepeatOf(second).Every != "" || RepeatedFrom(second) != first.ID.String() {
		t.Fatalf("copy = %+v", second)
	}
	if again := run(at(1)); len(again) != 0 {
		t.Fatalf("the same month twice: %v", again)
	}
	if got := repeatNotice(made); got.Title == "" || got.Page == "" {
		t.Errorf("notice = %+v", got)
	}

	// A copy that was deleted stays away. The month after gets its own.
	if err := svc.DeleteCasualPayment(ctx, tenant, second.ID); err != nil {
		t.Fatal(err)
	}
	if back := run(at(1)); len(back) != 0 {
		t.Fatalf("the deleted copy came back: %v", back)
	}
	third := run(at(2))[0]

	// The price went up for good: the later payment takes over, and gives the next amount.
	dearer := in
	dearer.Rate, dearer.PayrollMonth = decimal.NewFromInt(4000), third.PayrollMonth
	if _, err := svc.UpdateCasualPayment(ctx, tenant, third.ID, dearer); err != nil {
		t.Fatal(err)
	}
	if rows := list(CasualPaymentFilter{Repeat: RepeatMonthly}); len(rows) != 1 || rows[0].ID != third.ID {
		t.Fatalf("repeating now: %v", rows)
	}
	fourth := run(at(3))
	if len(fourth) != 1 || !fourth[0].Amount.Equal(dearer.Rate) || RepeatedFrom(fourth[0]) != first.ID.String() {
		t.Fatalf("after the new price: %+v", fourth)
	}

	// Stopping also works on a payment that is already paid, and changes nothing else of it.
	client.CasualPayment.UpdateOneID(third.ID).SetStatus("paid").ExecX(ctx)
	stop := dearer
	stop.Repeat = &Repeat{}
	other := stop
	day := at(2)
	other.PaymentDate = &day
	if _, err := svc.UpdateCasualPayment(ctx, tenant, third.ID, other); err == nil {
		t.Error("the payment date of a paid payment changed")
	}
	if c, err := svc.UpdateCasualPayment(ctx, tenant, third.ID, stop); err != nil || RepeatOf(c) != (Repeat{}) || c.Status != casualpayment.StatusPaid {
		t.Fatalf("stopped = %+v, %v", c, err)
	}
	if more := run(at(4)); len(more) != 0 {
		t.Fatalf("copies after the stop: %v", more)
	}

	// Switched on for a payment of last month, this month's copy is there at once.
	before := this.AddDate(0, -1, 0)
	late := in
	late.PayrollMonth, late.WorkerName = &before, "Demo Painter"
	if _, err := svc.CreateCasualPayment(ctx, tenant, late); err != nil {
		t.Fatal(err)
	}
	if rows := list(CasualPaymentFilter{PayrollMonth: &this, People: people.Filter{Search: "painter"}}); len(rows) != 1 || rows[0].Status != casualpayment.StatusPending {
		t.Errorf("this month's copy: %v", rows)
	}
}

// The search finds a name, a phone number or the work, of somebody with and without a staff record.
func TestIntegration_CasualAndVoucherFilters(t *testing.T) {
	client := testClient(t)
	ctx := context.Background()
	svc, tenant, project, shop := NewService(client, nil), uuid.New(), uuid.New(), uuid.New()
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asha := client.Employee.Create().SetTenantID(tenant).SetFirstName("Asha").SetLastName("Demo").SetOutletID(shop).SaveX(ctx)
	musa := client.Employee.Create().SetTenantID(tenant).SetFirstName("Musa").SetLastName("Demo").SetOutletID(uuid.New()).SaveX(ctx)
	one := decimal.NewFromInt(1)
	for _, in := range []CasualPaymentInput{
		{EmployeeID: &asha.ID, Quantity: one, Rate: decimal.NewFromInt(100), PayrollMonth: &month, ProjectID: &project},
		{EmployeeID: &musa.ID, Quantity: one, Rate: decimal.NewFromInt(200), TaskDescription: "Painting the gate"},
		{WorkerName: "Juma Collector", WorkerPhone: "0700111222", Quantity: one, Rate: decimal.NewFromInt(400), TaskDescription: "Rubbish collection"},
	} {
		if _, err := svc.CreateCasualPayment(ctx, tenant, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		f     CasualPaymentFilter
		count int
		total int64
	}{
		{"all", CasualPaymentFilter{}, 3, 700},
		{"staff name", CasualPaymentFilter{People: people.Filter{Search: "asha"}}, 1, 100},
		{"both words", CasualPaymentFilter{People: people.Filter{Search: "juma coll"}}, 1, 400},
		{"phone", CasualPaymentFilter{People: people.Filter{Search: "0700111"}}, 1, 400},
		{"work", CasualPaymentFilter{People: people.Filter{Search: "painting"}}, 1, 200},
		{"nobody", CasualPaymentFilter{People: people.Filter{Search: "asha gate"}}, 0, 0},
		{"an outlet and whoever belongs to none", CasualPaymentFilter{People: people.Filter{OutletID: &shop}}, 2, 500},
		{"one employee", CasualPaymentFilter{People: people.Only(&musa.ID)}, 1, 200},
		{"project", CasualPaymentFilter{ProjectID: &project}, 1, 100},
		{"month", CasualPaymentFilter{PayrollMonth: &month}, 1, 100},
		{"status", CasualPaymentFilter{Status: "approved"}, 0, 0},
	} {
		rows, count, err := svc.ListCasualPayments(ctx, tenant, tc.f, 50, 0)
		if err != nil || count != tc.count || len(rows) != tc.count {
			t.Errorf("%s: %d of %d, %v", tc.name, len(rows), count, err)
		}
		if sum, err := svc.CasualTotalIssued(ctx, tenant, tc.f); err != nil || !sum.Equal(decimal.NewFromInt(tc.total)) {
			t.Errorf("%s: total %s, %v", tc.name, sum, err)
		}
	}

	draft, err := svc.CreateConsultantVoucher(ctx, tenant, ConsultantVoucherInput{EmployeeID: asha.ID, DocNumber: "VOC-0001", Title: "Menu design", Period: &month, GrossAmount: decimal.NewFromInt(1000), IsResident: true, ProjectID: &project})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := svc.CreateConsultantVoucher(ctx, tenant, ConsultantVoucherInput{EmployeeID: musa.ID, DocNumber: "VOC-0002", Title: "Audit", GrossAmount: decimal.NewFromInt(2000), IsResident: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApproveConsultantVoucher(ctx, tenant, signed.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		f    VoucherFilter
		want uuid.UUID
	}{
		{"name", VoucherFilter{People: people.Filter{Search: "musa"}}, signed.ID},
		{"number", VoucherFilter{People: people.Filter{Search: "voc-0001"}}, draft.ID},
		{"title", VoucherFilter{People: people.Filter{Search: "menu"}}, draft.ID},
		{"month", VoucherFilter{Period: &month}, draft.ID},
		{"project", VoucherFilter{ProjectID: &project}, draft.ID},
		{"status", VoucherFilter{Status: "approved"}, signed.ID},
		{"outlet", VoucherFilter{People: people.Filter{OutletID: &shop}}, draft.ID},
	} {
		rows, count, _, err := svc.ListConsultantVouchers(ctx, tenant, tc.f, 50, 0)
		if err != nil || count != 1 || len(rows) != 1 || rows[0].ID != tc.want {
			t.Errorf("vouchers by %s: %d, %v", tc.name, count, err)
		}
	}
	if err := svc.DeleteConsultantVoucher(ctx, tenant, signed.ID); err == nil {
		t.Error("an approved voucher was deleted")
	}
	if err := svc.DeleteConsultantVoucher(ctx, uuid.New(), draft.ID); !ent.IsNotFound(err) {
		t.Errorf("another company deletes a voucher: %v", err)
	}
	if err := svc.DeleteConsultantVoucher(ctx, tenant, draft.ID); err != nil {
		t.Error(err)
	}
}
