package bankpay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/consultantvoucher"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebankaccount"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipaudit"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankfile"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

var december = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// fakeTreasury fills its accounts like Treasury does. Without room for an account nothing can be added.
type fakeTreasury struct{ accounts []treasury.BankAccount }

func (f fakeTreasury) SetClearingCodes(_ context.Context, _, id uuid.UUID, bank, branch string) error {
	for i := range f.accounts {
		if f.accounts[i].ID == id {
			f.accounts[i].BankCode, f.accounts[i].BranchCode = bank, branch
		}
	}
	return nil
}

func (f fakeTreasury) CreateBankAccount(_ context.Context, _ uuid.UUID, a treasury.BankAccount) (uuid.UUID, error) {
	for i := range f.accounts {
		if f.accounts[i].ID == uuid.Nil {
			a.ID = uuid.New()
			f.accounts[i] = a
			return a.ID, nil
		}
	}
	return uuid.Nil, treasury.ErrAccountExists
}

func (f fakeTreasury) Enabled() bool { return true }
func (f fakeTreasury) ListPayingAccounts(context.Context, uuid.UUID) ([]treasury.BankAccount, error) {
	return f.accounts, nil
}
func (f fakeTreasury) ListBanks(context.Context, uuid.UUID, string) (json.RawMessage, error) {
	return json.RawMessage(`{"banks":[{"code":"68","name":"Example Bank"},{"code":"01","name":"Other Bank"}]}`), nil
}

func money(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// company is one tenant with helpers to fill it with invented people.
type company struct {
	t      *testing.T
	ctx    context.Context
	c      *ent.Client
	tenant uuid.UUID
	svc    *Service
}

func newCompany(t *testing.T, c *ent.Client, system uuid.UUID, books Treasury) company {
	return company{t, context.Background(), c, uuid.New(), NewService(c, system, books, zap.NewNop())}
}

func (co company) person(first, number, method, phone string) uuid.UUID {
	e := co.c.Employee.Create().SetTenantID(co.tenant).SetFirstName(first).SetLastName("Mfano").SetEmployeeNumber(number).SaveX(co.ctx)
	co.c.SalaryDetails.Create().SetTenantID(co.tenant).SetEmployeeID(e.ID).SetPreferredPayoutMethod(method).SetPayoutPhone(phone).SaveX(co.ctx)
	return e.ID
}

func (co company) account(employee uuid.UUID, number, branchCode string) {
	co.c.EmployeeBankAccount.Create().SetTenantID(co.tenant).SetEmployeeID(employee).SetBankName("Example Bank").
		SetBranchName("Town").SetBranchCode(branchCode).SetAccountName("Mfano").SetAccountNumber(number).SetIsPrimary(true).SaveX(co.ctx)
}

func (co company) payslip(employee uuid.UUID, net, approval string, paid bool) uuid.UUID {
	return co.c.Payslip.Create().SetTenantID(co.tenant).SetEmployeeID(employee).SetNetPay(money(net)).SetPaymentPeriod(december).
		SetPayrollStatus("complete").SetApprovalStatus(approval).SetPublished(paid).SaveX(co.ctx).ID
}

func (co company) casual(employee uuid.UUID, amount string, status casualpayment.Status, option string) uuid.UUID {
	return co.c.CasualPayment.Create().SetTenantID(co.tenant).SetEmployeeID(employee).SetAmount(money(amount)).
		SetPayrollMonth(december).SetStatus(status).SetPaymentOption(option).SaveX(co.ctx).ID
}

func (co company) plan(req Request) *Plan {
	co.t.Helper()
	p, err := co.svc.Plan(co.ctx, co.tenant, req)
	if err != nil {
		co.t.Fatal(err)
	}
	return p
}

// left lists who is not in the file as "name: code".
func left(p *Plan) string {
	var out []string
	for _, l := range p.LeftOut {
		out = append(out, strings.TrimSuffix(l.Name, " Mfano")+": "+l.Code)
	}
	return strings.Join(out, ", ")
}

func kcb(source string) Request {
	return Request{Source: source, Month: december, Template: bankfile.KeyKCB, Date: december.AddDate(0, 0, 30),
		Payer: Payer{Account: "0011223344", SortCode: "01100"}}
}

const kcbHead = "KCB SALARIES TEMPLATE\t\t\t\t\t\t\t\r\n" +
	"Debit/From Account\tYour Branch BIC/SORT Code\tBeneficiary Name\tBank\tBranch\tBIC/SORT Code (Mpesa 99999)\tAccount No./ Phone Number\tNet Pay/Amount\r\n"

func refused(err error, words string) bool {
	var r *refuse.Error
	return errors.As(err, &r) && strings.Contains(r.Message, words)
}

func TestBankPay(t *testing.T) {
	client := testdb.Client(t)

	// Salaries: the whole KCB file, who is left out, and totals that add up to the run.
	t.Run("payroll", func(t *testing.T) {
		co := newCompany(t, client, uuid.Nil, fakeTreasury{})
		amina := co.person("Amina", "S-1", "bank_transfer", "")
		co.account(amina, "0098765432", "001") // saved without a bank code: it comes from the bank's name
		peter := co.person("Peter", "S-2", "mpesa_b2c", "0712 000 000")
		first := co.payslip(amina, "45250.5", "approved", false)
		co.payslip(peter, "18000", "approved", false)
		co.payslip(co.person("Cash", "S-3", "cash", ""), "9000", "approved", false)
		co.payslip(co.person("Draft", "S-4", "mpesa_b2c", "0712000001"), "8000", "draft", false)
		co.payslip(co.person("Gone", "S-5", "mpesa_b2c", "0712000002"), "7000", "approved", true)
		co.payslip(co.person("Nobank", "S-6", "bank_transfer", ""), "6000", "approved", false)
		nobranch := co.person("Nobranch", "S-7", "bank_transfer", "")
		co.account(nobranch, "0055", "")
		co.payslip(nobranch, "5000", "approved", false)
		co.payslip(co.person("Landline", "S-8", "mpesa_b2c", "020 2000000"), "4000", "approved", false)
		co.payslip(co.person("Zero", "S-9", "bank_transfer", ""), "0", "approved", false)

		// Another company's payslip never shows.
		other := newCompany(t, client, uuid.Nil, fakeTreasury{})
		other.payslip(other.person("Stranger", "X-1", "mpesa_b2c", "0712000009"), "99999", "approved", false)

		p := co.plan(kcb(SourcePayroll))
		if !p.Total.Equal(money("63250.5")) || !p.Total.Add(p.LeftSum).Equal(money("102250.5")) {
			t.Fatalf("totals %s and %s left out", p.Total, p.LeftSum)
		}
		if got, want := left(p), "Gone: paid, Landline: no_phone, Nobank: no_account, Draft: not_approved, Zero: nothing_due, Cash: cash, Nobranch: no_branch_code"; !sameWords(got, want) {
			t.Fatalf("left out %q, want %q", got, want)
		}
		if _, err := co.svc.Download(co.ctx, co.tenant, uuid.New(), kcb(SourcePayroll), money("1")); !refused(err, "changed") {
			t.Fatalf("a download with another total: %v", err)
		}
		f, err := co.svc.Download(co.ctx, co.tenant, uuid.New(), kcb(SourcePayroll), p.Total)
		if err != nil {
			t.Fatal(err)
		}
		want := kcbHead + "0011223344\t01100\tAmina Mfano\tExample Bank\tTown\t68001\t0098765432\t45250.50\r\n" +
			"0011223344\t01100\tPeter Mfano\tMpesa\tMpesa\t99999\t254712000000\t18000.00\r\n"
		if string(f.Body) != want {
			t.Fatalf("got\n%q\nwant\n%q", f.Body, want)
		}
		if f.Name != "kcb-salaries-payroll-2026-12.txt" {
			t.Fatalf("file name %q", f.Name)
		}

		// The payslips stay unpaid, their history shows the file, and a second file leaves them out
		// until the user asks for them again.
		if co.c.Payslip.GetX(co.ctx, first).Published {
			t.Fatal("a download marked a payslip as paid")
		}
		if n := co.c.PayslipAudit.Query().Where(payslipaudit.TenantID(co.tenant), payslipaudit.PayslipID(first), payslipaudit.Action(payroll.AuditBankFile)).CountX(co.ctx); n != 1 {
			t.Fatalf("%d entries in the payslip history", n)
		}
		p = co.plan(kcb(SourcePayroll))
		if len(p.Batch.Payments) != 0 || !strings.Contains(left(p), "Amina: downloaded") {
			t.Fatalf("second file pays %d, left out %q", len(p.Batch.Payments), left(p))
		}
		again := kcb(SourcePayroll)
		again.Again = true
		if _, err := co.svc.Download(co.ctx, co.tenant, uuid.New(), again, money("63250.5")); err != nil {
			t.Fatalf("the same file again: %v", err)
		}
		if saved, err := co.svc.Accounts(co.ctx, co.tenant); err != nil || saved.Saved[bankfile.KeyKCB].Account != "0011223344" {
			t.Fatalf("the paying account is not kept: %+v %v", saved, err)
		}
	})

	// An account that changed after the approval is pointed out before the money goes there.
	t.Run("changed account", func(t *testing.T) {
		co := newCompany(t, client, uuid.Nil, fakeTreasury{})
		amina := co.person("Amina", "S-1", "bank_transfer", "")
		co.account(amina, "0098765432", "001")
		co.payslip(amina, "45250.5", "approved", false)
		if p := co.plan(kcb(SourcePayroll)); len(p.Batch.Payments) != 1 || len(p.Warnings) != 0 {
			t.Fatalf("%d payments, warnings %q", len(p.Batch.Payments), p.Warnings)
		}
		co.c.EmployeeBankAccount.Update().Where(employeebankaccount.EmployeeID(amina)).SetAccountNumber("0011").ExecX(co.ctx)
		if p := co.plan(kcb(SourcePayroll)); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "after this pay was approved: Amina Mfano.") {
			t.Fatalf("warnings %q", p.Warnings)
		}
	})

	// Casual work with the same template, one line per person, and only what is new the next week.
	t.Run("casual", func(t *testing.T) {
		co := newCompany(t, client, uuid.Nil, fakeTreasury{})
		juma := co.person("Juma", "C-1", "mpesa_b2c", "0110000000")
		co.casual(juma, "1200", casualpayment.StatusApproved, "")
		co.casual(juma, "800", casualpayment.StatusApproved, "mobile_money")
		co.casual(juma, "500", casualpayment.StatusPending, "")
		co.casual(juma, "300", casualpayment.StatusApproved, "cash")
		pm := co.person("Boss", "S-1", "bank_transfer", "")
		co.account(pm, "0077", "68002")
		float := uuid.New()
		refund := func(paidBy, advance *uuid.UUID) {
			co.c.CasualPayment.Create().SetTenantID(co.tenant).SetSettlementMode(casualpayment.SettlementModeReimburseEngager).
				SetWorkerName("Plumber").SetAmount(money("2500")).SetPayrollMonth(december).SetStatus(casualpayment.StatusApproved).
				SetNillableEngagedByEmployeeID(paidBy).SetNillableImprestAdvanceID(advance).SaveX(co.ctx)
		}
		refund(&pm, nil)
		refund(nil, nil)
		refund(&pm, &float)

		req := kcb(SourceCasual)
		req.Merge = true
		p := co.plan(req)
		if got, want := left(p), "Juma: not_approved, Juma: cash, Plumber: no_payee, Boss: from_advance"; !sameWords(got, want) {
			t.Fatalf("left out %q, want %q", got, want)
		}
		f, err := co.svc.Download(co.ctx, co.tenant, uuid.New(), req, p.Total)
		if err != nil {
			t.Fatal(err)
		}
		want := kcbHead + "0011223344\t01100\tBoss Mfano\tExample Bank\tTown\t68002\t0077\t2500.00\r\n" +
			"0011223344\t01100\tJuma Mfano\tMpesa\tMpesa\t99999\t254110000000\t2000.00\r\n"
		if string(f.Body) != want {
			t.Fatalf("got\n%q\nwant\n%q", f.Body, want)
		}
		co.casual(juma, "700", casualpayment.StatusApproved, "")
		if p = co.plan(req); !p.Total.Equal(money("700")) {
			t.Fatalf("the next file pays %s, want only the new 700", p.Total)
		}
	})

	// Rubbish collection or a repair: the person is only named on the payment and has no staff record.
	t.Run("named workers", func(t *testing.T) {
		co := newCompany(t, client, uuid.Nil, fakeTreasury{})
		pay := func(name, phone, id, amount, option string, status casualpayment.Status) {
			co.c.CasualPayment.Create().SetTenantID(co.tenant).SetWorkerName(name).SetWorkerPhone(phone).SetWorkerIDNumber(id).
				SetAmount(money(amount)).SetPayrollMonth(december).SetStatus(status).SetPaymentOption(option).SaveX(co.ctx)
		}
		approved := casualpayment.StatusApproved
		pay("Collector Mfano", "0712 000 001", "00112233", "1500", "mobile_money", approved)
		pay("collector  mfano ", "254712000001", "00112233", "500", "", approved)
		pay("Painter Mfano", "0712000002", "", "3000", "", approved)
		pay("Helper Mfano", "0712000002", "", "100", "", approved)
		pay("Nophone Mfano", "", "", "10", "", approved)
		pay("Shortphone Mfano", "12345", "", "10", "mobile_money", approved)
		pay("Banker Mfano", "0712000003", "", "10", "bank_transfer", approved)
		pay("Casher Mfano", "0712000004", "", "10", "cash", approved)
		pay("Waiter Mfano", "0712000005", "", "10", "", casualpayment.StatusPending)
		pay("", "0712000006", "", "10", "", approved)

		req := kcb(SourceCasual)
		if p := co.plan(req); len(p.Batch.Payments) != 4 || len(p.Warnings) != 1 {
			t.Fatalf("%d payments, warnings %q", len(p.Batch.Payments), p.Warnings)
		}
		req.Merge = true
		p := co.plan(req)
		if got, want := left(p), "Nophone: no_phone, Shortphone: no_phone, Banker: no_record, Casher: cash, Waiter: not_approved, No name: no_payee"; !sameWords(got, want) {
			t.Fatalf("left out %q, want %q", got, want)
		}
		for _, l := range p.LeftOut {
			if l.Name == "Nophone Mfano" && l.Text != "No M-Pesa number" {
				t.Fatalf("no phone number: %q", l.Text)
			}
		}
		// Two people with one phone stay two lines, and the page says so.
		if len(p.Batch.Payments) != 3 || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "Helper Mfano, Painter Mfano") {
			t.Fatalf("%d payments, warnings %q", len(p.Batch.Payments), p.Warnings)
		}
		if first := p.Batch.Payments[0]; first.IDNumber != "00112233" || !first.Amount.Equal(money("2000")) {
			t.Fatalf("one person in two payments: %+v", first)
		}
		f, err := co.svc.Download(co.ctx, co.tenant, uuid.New(), req, p.Total)
		if err != nil {
			t.Fatal(err)
		}
		row := func(name, phone, amount string) string {
			return "0011223344\t01100\t" + name + " Mfano\tMpesa\tMpesa\t99999\t" + phone + "\t" + amount + "\r\n"
		}
		if want := kcbHead + row("Collector", "254712000001", "2000.00") + row("Helper", "254712000002", "100.00") + row("Painter", "254712000002", "3000.00"); string(f.Body) != want {
			t.Fatalf("got\n%q\nwant\n%q", f.Body, want)
		}
	})

	t.Run("filters and warnings", func(t *testing.T) {
		co := newCompany(t, client, uuid.Nil, fakeTreasury{})
		bank, phone := co.person("Bank", "S-1", "bank_transfer", ""), co.person("Phone", "S-2", "mpesa_b2c", "0712000000")
		co.account(bank, "0100", "001")
		twin := co.person("Twin", "S-3", "mpesa_b2c", "254712000000")
		for _, id := range []uuid.UUID{bank, phone, twin} {
			co.payslip(id, "100", "approved", false)
		}
		p := co.plan(kcb(SourcePayroll))
		if len(p.Batch.Payments) != 3 || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "Phone Mfano, Twin Mfano") {
			t.Fatalf("%d payments, warnings %q", len(p.Batch.Payments), p.Warnings)
		}
		req := kcb(SourcePayroll)
		req.Kind = bankfile.PaysBank
		if p = co.plan(req); len(p.Batch.Payments) != 1 || left(p) != "Phone: other_kind, Twin: other_kind" {
			t.Fatalf("only banks: %d payments, left out %q", len(p.Batch.Payments), left(p))
		}
		req = kcb(SourcePayroll)
		req.Template = bankfile.KeyMpesa
		if p = co.plan(req); len(p.Batch.Payments) != 2 || left(p) != "Bank: other_kind" {
			t.Fatalf("the M-Pesa file: %d payments, left out %q", len(p.Batch.Payments), left(p))
		}
		req = kcb(SourcePayroll)
		req.People = people.Only(&phone)
		if p = co.plan(req); len(p.Batch.Payments) != 1 || len(p.LeftOut) != 0 {
			t.Fatalf("one person: %d payments", len(p.Batch.Payments))
		}
		req.Source = "suppliers"
		if _, err := co.svc.Plan(co.ctx, co.tenant, req); !refused(err, "what to pay") {
			t.Fatalf("unknown source: %v", err)
		}
	})

	t.Run("vouchers and advances", func(t *testing.T) {
		co := newCompany(t, client, uuid.Nil, fakeTreasury{})
		who := co.person("Expert", "K-1", "mpesa_b2c", "0712000000")
		voucher := func(net, currency string, status consultantvoucher.Status) {
			co.c.ConsultantVoucher.Create().SetTenantID(co.tenant).SetEmployeeID(who).SetNetAmount(money(net)).SetCurrency(currency).
				SetPeriod(december).SetStatus(status).SetDocNumber("VOC-1").SaveX(co.ctx)
		}
		voucher("9500", "KES", consultantvoucher.StatusApproved)
		voucher("100", "USD", consultantvoucher.StatusApproved)
		voucher("50", "KES", consultantvoucher.StatusDraft)
		p := co.plan(kcb(SourceVouchers))
		if !p.Total.Equal(money("9500")) || !sameWords(left(p), "Expert: currency, Expert: not_approved") || p.Batch.Payments[0].Reference != "VOC-1" {
			t.Fatalf("vouchers: %s, left out %q", p.Total, left(p))
		}
		advance := func(issued, repaid string, approved bool) {
			co.c.Advance.Create().SetTenantID(co.tenant).SetEmployeeID(who).SetAmountIssued(money(issued)).SetAmountRepaid(money(repaid)).
				SetApproved(approved).SetIsActive(true).SetIssueDate(december.AddDate(0, 0, 9)).SaveX(co.ctx)
		}
		advance("3000", "0", true)
		advance("4000", "1000", true)
		advance("5000", "0", false)
		p = co.plan(kcb(SourceAdvances))
		if !p.Total.Equal(money("3000")) || !sameWords(left(p), "Expert: paid, Expert: not_approved") {
			t.Fatalf("advances: %s, left out %q", p.Total, left(p))
		}
	})

	t.Run("save the paying account in Treasury", func(t *testing.T) {
		id := uuid.New()
		co := newCompany(t, client, uuid.Nil, fakeTreasury{accounts: []treasury.BankAccount{{ID: id, Name: "Main", Bank: "Other Bank", Number: "0044 55"}, {}}})
		if err := co.svc.rememberPayer(co.ctx, co.tenant, Request{Template: bankfile.KeyKCB, Payer: Payer{Account: "004455", SortCode: "01303"}}); err != nil {
			t.Fatal(err)
		}
		// Typed by hand, but Treasury has this number: only the codes are filled in.
		got, err := co.svc.SaveAccount(co.ctx, co.tenant, Payer{Account: "004455", SortCode: "01303"})
		if err != nil || got.ID != id || got.SortCode != "01303" || got.Name != "Main" {
			t.Fatalf("known account: %+v, %v", got, err)
		}
		all, err := co.svc.Accounts(co.ctx, co.tenant)
		if err != nil || all.Accounts[0].SortCode != "01303" {
			t.Fatalf("accounts: %+v, %v", all, err)
		}
		if saved := all.Saved[bankfile.KeyKCB]; saved.AccountID == nil || *saved.AccountID != id || saved.Account+saved.SortCode != "" {
			t.Errorf("the template still keeps its own copy: %+v", saved)
		}
		if got, err := co.svc.SaveAccount(co.ctx, co.tenant, Payer{Name: "Wages", Bank: "Example Bank", Account: "7788", SortCode: "68001"}); err != nil || got.ID == uuid.Nil || got.SortCode != "68001" {
			t.Errorf("new account: %+v, %v", got, err)
		}
		gone := uuid.New()
		for want, p := range map[string]Payer{
			"five digits":    {AccountID: &id, SortCode: "303"},
			"no longer in":   {AccountID: &gone, SortCode: "01303"},
			"Fill in the":    {Account: "99", SortCode: "01303"},
			"exists already": {Name: "Wages", Bank: "Example Bank", Account: "99", SortCode: "01303"},
		} {
			if _, err := co.svc.SaveAccount(co.ctx, co.tenant, p); !refused(err, want) {
				t.Errorf("%s: %v", want, err)
			}
		}
	})

	t.Run("paying account", func(t *testing.T) {
		id := uuid.New()
		co := newCompany(t, client, uuid.Nil, fakeTreasury{accounts: []treasury.BankAccount{{ID: id, Name: "Main", Bank: "Other Bank", Number: "0044", BankCode: "01", BranchCode: "303"}}})
		req := kcb(SourcePayroll)
		req.Payer = Payer{AccountID: &id}
		if p := co.plan(req); p.Batch.From.Account != "0044" || p.Batch.From.SortCode != "01303" || len(p.NoPayer) != 0 {
			t.Fatalf("from Treasury: %+v", p.Batch.From)
		}
		req.Payer = Payer{Account: "0044"}
		if p := co.plan(req); len(p.NoPayer) != 1 {
			t.Fatalf("without a branch code: %v", p.NoPayer)
		}
		req.Payer = Payer{Account: "0044", SortCode: "303"}
		if _, err := co.svc.Plan(co.ctx, co.tenant, req); !refused(err, "five digits") {
			t.Fatalf("half a branch code: %v", err)
		}
		gone := uuid.New()
		req.Payer = Payer{AccountID: &gone}
		if _, err := co.svc.Plan(co.ctx, co.tenant, req); !refused(err, "Treasury") {
			t.Fatalf("an account that is gone: %v", err)
		}
	})

	t.Run("templates", func(t *testing.T) {
		platform := uuid.New()
		co, other := newCompany(t, client, platform, fakeTreasury{}), newCompany(t, client, platform, fakeTreasury{})
		// The company switches the title and the heading row off. Other companies keep the default.
		rec, err := co.svc.SaveTemplate(co.ctx, co.tenant, bankfile.KeyKCB, []byte(`{"title_row":false,"header_row":false}`))
		if err != nil || rec.Value.TitleRow || rec.Value.HeaderRow || !rec.Customised || rec.Sources["columns"] != "platform" {
			t.Fatalf("own copy: %+v %v", rec, err)
		}
		if it, err := other.svc.Template(co.ctx, other.tenant, bankfile.KeyKCB); err != nil || !it.Value.TitleRow || it.Customised {
			t.Fatalf("another company: %+v %v", it, err)
		}
		// What the platform changes reaches the company for the fields it did not touch.
		if _, err := co.svc.SaveTemplate(co.ctx, platform, bankfile.KeyKCB, []byte(`{"note":"New note","title_row":true}`)); err != nil {
			t.Fatal(err)
		}
		if it, err := co.svc.Template(co.ctx, co.tenant, bankfile.KeyKCB); err != nil || it.Value.Note != "New note" || it.Value.TitleRow {
			t.Fatalf("after a platform change: %+v %v", it, err)
		}
		if rec, err := co.svc.ResetTemplate(co.ctx, co.tenant, bankfile.KeyKCB); err != nil || !rec.Value.TitleRow || rec.Customised {
			t.Fatalf("back to the default: %+v %v", rec, err)
		}
		if _, err := co.svc.SaveTemplate(co.ctx, co.tenant, bankfile.KeyKCB, []byte(`{"columns":[]}`)); !errors.Is(err, inherited.ErrInvalid) {
			t.Fatalf("a template without columns: %v", err)
		}

		// A copy is the company's own, and deleting it leaves nothing.
		own, err := co.svc.AddTemplate(co.ctx, co.tenant, bankfile.KeyKCB, "Our bank")
		if err != nil || own.Inherited || own.Value.Name != "Our bank" || len(own.Value.Columns) != 8 {
			t.Fatalf("copy: %+v %v", own, err)
		}
		if _, err := other.svc.Template(co.ctx, other.tenant, own.Key); !refused(err, "no longer exists") {
			t.Fatalf("another company opens the copy: %v", err)
		}
		if _, err := other.svc.SaveTemplate(co.ctx, other.tenant, own.Key, []byte(`{"name":"Mine"}`)); !refused(err, "no longer exists") {
			t.Fatalf("another company changes the copy: %v", err)
		}
		items, err := co.svc.Templates(co.ctx, co.tenant)
		if err != nil || len(items) != 3 || items[0].Key != bankfile.KeyKCB || items[2].Key != own.Key {
			t.Fatalf("list: %+v %v", items, err)
		}
		if _, err := co.svc.ResetTemplate(co.ctx, co.tenant, own.Key); err != nil {
			t.Fatal(err)
		}
		if items, _ = co.svc.Templates(co.ctx, co.tenant); len(items) != 2 {
			t.Fatalf("%d templates after deleting the copy", len(items))
		}
	})
}

// sameWords compares two comma separated lists whatever their order.
func sameWords(a, b string) bool {
	count := map[string]int{}
	for _, s := range strings.Split(a, ", ") {
		count[s]++
	}
	for _, s := range strings.Split(b, ", ") {
		count[s]--
	}
	for _, n := range count {
		if n != 0 {
			return false
		}
	}
	return true
}
