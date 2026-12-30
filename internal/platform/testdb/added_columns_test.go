package testdb

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
)

// Production starts with tables full of rows, and the migration at start-up adds the new columns
// to them. A NOT NULL column that has its default in Go only is refused there, while a test that
// starts from an empty schema never notices. So: fill the tables, take the columns away and
// migrate again.
func TestIntegration_ColumnsAddedToFilledTables(t *testing.T) {
	client := Client(t)
	ctx := context.Background()
	tenant := uuid.New()

	kind, err := client.LoanType.Create().SetTenantID(tenant).SetTitle("Welfare loan").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loan, err := client.EmployeeLoan.Create().SetTenantID(tenant).SetEmployeeID(uuid.New()).SetLoanTypeID(kind.ID).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	line, err := client.RecoveryLine.Create().SetTenantID(tenant).SetPayslipID(uuid.New()).SetEmployeeID(loan.EmployeeID).
		SetRecoverableType(recoveryline.RecoverableTypeLoan).SetRecoverableID(loan.ID).SetAmount(decimal.NewFromInt(500)).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range [][2]string{
		{"employee_loans", "total_interest"},
		{"loan_types", "interest_rate"},
		{"recovery_lines", "interest"},
	} {
		if _, err := client.ExecContext(ctx, `ALTER TABLE "`+c[0]+`" DROP COLUMN "`+c[1]+`"`); err != nil {
			t.Fatalf("%s.%s: %v", c[0], c[1], err)
		}
	}
	if err := client.Schema.Create(ctx); err != nil {
		t.Fatalf("the migration must add the columns to tables with rows: %v", err)
	}

	loan, err = client.EmployeeLoan.Get(ctx, loan.ID)
	if err != nil || !loan.TotalInterest.IsZero() {
		t.Fatalf("total interest of an existing loan: %v, %v", loan, err)
	}
	kind, err = client.LoanType.Get(ctx, kind.ID)
	if err != nil || !kind.InterestRate.IsZero() {
		t.Fatalf("interest rate of an existing loan type: %v, %v", kind, err)
	}
	line, err = client.RecoveryLine.Get(ctx, line.ID)
	if err != nil || !line.Interest.IsZero() || !line.Amount.Equal(decimal.NewFromInt(500)) {
		t.Fatalf("existing recovery line: %v, %v", line, err)
	}
}
