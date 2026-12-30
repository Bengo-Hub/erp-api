package staffpurchase

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

func TestIntegration_PurchasesWrittenDownByHR(t *testing.T) {
	client := testdb.Client(t)
	ctx := context.Background()
	tenant := uuid.New()
	d := decimal.RequireFromString
	svc := NewService(client, employees.NewService(client), nil, nil, zap.NewNop())
	salim := client.Employee.Create().SetTenantID(tenant).SetFirstName("Salim").SaveX(ctx)
	lucas := client.Employee.Create().SetTenantID(tenant).SetFirstName("Lucas").SaveX(ctx)
	gone := client.Employee.Create().SetTenantID(tenant).SetFirstName("Gone").SetDeleted(true).SaveX(ctx)

	bought := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
	entry := Entry{EmployeeID: salim.ID, Description: " Margherita pizza ", Amount: d("1200"), PurchasedOn: bought}
	november := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for what, spoil := range map[string]func(*Entry){
		"no employee":                 func(e *Entry) { e.EmployeeID = uuid.Nil },
		"nothing said about the item": func(e *Entry) { e.Description = " " },
		"no amount":                   func(e *Entry) { e.Amount = decimal.Zero },
		"no date":                     func(e *Entry) { e.PurchasedOn = time.Time{} },
		"payroll before the purchase": func(e *Entry) { e.RecoverFrom = &november },
		"somebody who has left":       func(e *Entry) { e.EmployeeID = gone.ID },
	} {
		bad := entry
		spoil(&bad)
		if _, err := svc.Record(ctx, tenant, bad); err == nil {
			t.Errorf("saved a purchase with %s", what)
		}
	}

	row, err := svc.Record(ctx, tenant, entry)
	if err != nil || row.Month != "2026-12" || row.PurchasedOn != "2026-12-12" || !row.Installment.Equal(d("1200")) ||
		row.Description != "Margherita pizza" || row.EmployeeName != "Salim" || row.Origin != "manual" || row.Locked {
		t.Fatalf("recorded = %+v, %v", row, err)
	}

	// The wrong person, amount and month are corrected in one go.
	january := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	entry.EmployeeID, entry.Amount, entry.RecoverFrom, entry.Installments = lucas.ID, d("1000"), &january, 3
	if row, err = svc.Change(ctx, tenant, row.ID, entry); err != nil || row.EmployeeID != lucas.ID || row.Month != "2027-01" ||
		!row.Installment.Equal(d("333.34")) || row.Installments != 3 {
		t.Fatalf("changed = %+v, %v", row, err)
	}
	if _, err := svc.Change(ctx, uuid.New(), row.ID, entry); err == nil {
		t.Error("another company changed the purchase")
	}

	// On a payslip that is not paid it stays with the person; once payroll took a part it is closed.
	slip := client.Payslip.Create().SetTenantID(tenant).SetEmployeeID(lucas.ID).SaveX(ctx)
	line := client.RecoveryLine.Create().SetTenantID(tenant).SetPayslipID(slip.ID).SetEmployeeID(lucas.ID).
		SetRecoverableType(recoveryline.RecoverableTypeStaffPurchase).SetRecoverableID(row.ID).SetAmount(d("333.34")).SaveX(ctx)
	other := entry
	other.EmployeeID = salim.ID
	if _, err := svc.Change(ctx, tenant, row.ID, other); err == nil {
		t.Error("gave a purchase on somebody's payslip to another person")
	}
	if err := svc.Remove(ctx, tenant, row.ID); err == nil {
		t.Error("removed a purchase that is on a payslip")
	}
	line.Update().SetApplied(true).ExecX(ctx)
	if _, err := svc.Change(ctx, tenant, row.ID, entry); err == nil {
		t.Error("changed a purchase payroll has already taken off the pay")
	}
	list, total, err := svc.List(ctx, tenant, Filter{Status: "active"}, 10, 0)
	if err != nil || total != 1 || !list[0].Locked {
		t.Fatalf("list = %+v, %d, %v", list, total, err)
	}

	// One HR wrote down by mistake goes; one made at the till does not.
	entry.RecoverFrom, entry.Installments = nil, 1
	mistake, err := svc.Record(ctx, tenant, entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, tenant, mistake.ID); err != nil {
		t.Errorf("remove a mistake: %v", err)
	}
	till := client.StaffPurchaseDeduction.Create().SetTenantID(tenant).SetEmployeeID(salim.ID).
		SetOrigin(staffpurchasededuction.OriginCreditSale).SetSourceKey("pos:credit_sale:1").SetPrincipal(d("800")).
		SetInstallmentAmount(d("800")).SetPurchasedOn(bought).SaveX(ctx)
	if err := svc.Remove(ctx, tenant, till.ID); err == nil {
		t.Error("removed a sale of the till")
	}
	terms := Entry{Amount: d("1"), Installments: 2}
	if got, err := svc.Change(ctx, tenant, till.ID, terms); err != nil || !got.Amount.Equal(d("800")) || !got.Installment.Equal(d("400")) || got.EmployeeID != salim.ID {
		t.Errorf("terms of a till sale = %+v, %v: want its own buyer and amount, over two months", got, err)
	}
}
