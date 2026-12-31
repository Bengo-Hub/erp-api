package payroll

import (
	"context"
	"fmt"
	"time"

	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalrequest"
	"github.com/Bengo-Hub/erp-api/internal/ent/approvalstepaction"
	"github.com/Bengo-Hub/erp-api/internal/ent/attendancededuction"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeexit"
	"github.com/Bengo-Hub/erp-api/internal/ent/expenseclaim"
	"github.com/Bengo-Hub/erp-api/internal/ent/payrollrunjob"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipaudit"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslipline"
	"github.com/Bengo-Hub/erp-api/internal/ent/pieceoutput"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Entries in the history of a payslip.
const (
	// AuditBankFile marks a payslip that went into a bank payment file.
	AuditBankFile = "Bank file"
	// auditRunDeleted is what stays of a deleted run. It hangs on the run, not on a payslip.
	auditRunDeleted = "Run deleted"
)

// DeletedRun is what DeleteRun removed.
type DeletedRun struct {
	Payslips int             `json:"payslips"`
	NetPay   decimal.Decimal `json:"net_pay"`
}

// DeleteRun removes a month's run for good, for the whole company or for one outlet: its payslips
// with their lines and history, its approval requests and its progress records. What the run had
// picked up (attendance deductions, piece work, claims, final pay) is open again, so the next run
// starts fresh. Who deleted what stays on record.
//
// Money that has left, or may have left, is never deleted: a run posted for payment has to be
// reversed first, and an approved one whose payslips are in a bank payment file has to be sent back.
func (s *Service) DeleteRun(ctx context.Context, tenantID uuid.UUID, period time.Time, outletID, by uuid.UUID) (DeletedRun, error) {
	var out DeletedRun
	month := period.Format("January 2006")
	busy, err := s.orm.PayrollRunJob.Query().Where(payrollrunjob.TenantID(tenantID), payrollrunjob.ActiveLockNotNil()).Exist(ctx)
	if err != nil {
		return out, fmt.Errorf("payroll: delete run: %w", err)
	}
	if busy {
		return out, refuse.Because("a payroll run is still being worked out; try again when it has finished")
	}
	err = withTx(ctx, s.orm, func(tx *ent.Tx) error {
		q := tx.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.PaymentPeriod(period))
		if outletID != uuid.Nil {
			q = q.Where(payslip.OutletID(outletID))
		}
		rows, err := q.ForUpdate().All(ctx)
		if err != nil {
			return err
		}
		ids, runs := map[uuid.UUID]bool{}, map[uuid.UUID]bool{RunApprovalObjectID(tenantID, period, outletID): true}
		approved := map[uuid.UUID]bool{}
		for _, r := range rows {
			switch {
			case r.Published:
				return refuse.Because("the %s payroll is already paid, so its payslips have to stay", month)
			case r.ApprovalStatus == "approved" && r.BatchRef != nil && !r.DeleteStatus:
				return refuse.Because("the %s payroll is already posted for payment; reverse it first", month)
			}
			ids[r.ID] = true
			if r.OutletID != nil {
				runs[RunApprovalObjectID(tenantID, period, *r.OutletID)] = true
			}
			if !r.DeleteStatus {
				out.Payslips++
				out.NetPay = out.NetPay.Add(r.NetPay)
				if r.ApprovalStatus == "approved" {
					approved[r.ID] = true
				}
			}
		}
		if len(rows) == 0 {
			return refuse.Because("there is no payroll run for %s", month)
		}
		for _, chunk := range chunkIDs(approved) {
			sent, err := tx.PayslipAudit.Query().Where(payslipaudit.TenantID(tenantID), payslipaudit.PayslipIDIn(chunk...),
				payslipaudit.Action(AuditBankFile)).Exist(ctx)
			if err != nil {
				return err
			}
			if sent {
				return refuse.Because("payslips of %s are in a bank payment file, so people may have been paid; send the run back for correction first if the bank did not pay it", month)
			}
		}
		for _, chunk := range chunkIDs(ids) {
			if err := deletePayslips(ctx, tx, tenantID, chunk); err != nil {
				return err
			}
		}
		if err := deleteRunRequests(ctx, tx, tenantID, runs); err != nil {
			return err
		}
		if outletID == uuid.Nil {
			if _, err := tx.PayrollRunJob.Delete().Where(payrollrunjob.TenantID(tenantID), payrollrunjob.Period(firstOfMonth(period))).Exec(ctx); err != nil {
				return err
			}
		}
		note := fmt.Sprintf("Payroll of %s deleted: %d payslips, net pay %s", month, out.Payslips, out.NetPay.StringFixed(2))
		c := tx.PayslipAudit.Create().SetTenantID(tenantID).SetPayslipID(RunApprovalObjectID(tenantID, period, outletID)).
			SetAction(auditRunDeleted).SetRemarks(note)
		if by != uuid.Nil {
			c = c.SetActionBy(by)
		}
		return c.Exec(ctx)
	})
	if err != nil {
		return DeletedRun{}, fmt.Errorf("payroll: delete run: %w", err)
	}
	if outletID != uuid.Nil {
		// The request for the whole company covered payslips that are gone.
		if err := s.withdrawRequest(ctx, tenantID, period, uuid.Nil); err != nil {
			return out, err
		}
	}
	return out, nil
}

// deletePayslips removes payslips with everything written for them, and frees what they had picked up.
func deletePayslips(ctx context.Context, tx *ent.Tx, tenantID uuid.UUID, ids []uuid.UUID) error {
	if err := freePickedUp(ctx, tx, tenantID, ids); err != nil {
		return err
	}
	if _, err := tx.RecoveryLine.Delete().Where(recoveryline.TenantID(tenantID), recoveryline.PayslipIDIn(ids...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := tx.PayslipLine.Delete().Where(payslipline.TenantID(tenantID), payslipline.PayslipIDIn(ids...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := tx.PayslipAudit.Delete().Where(payslipaudit.TenantID(tenantID), payslipaudit.PayslipIDIn(ids...)).Exec(ctx); err != nil {
		return err
	}
	_, err := tx.Payslip.Delete().Where(payslip.TenantID(tenantID), payslip.IDIn(ids...)).Exec(ctx)
	return err
}

// freePickedUp opens what unpaid payslips carried, attendance deductions, piece work, a leaver's final
// pay and claims, so the next run can pay it.
func freePickedUp(ctx context.Context, tx *ent.Tx, tenantID uuid.UUID, ids []uuid.UUID) error {
	if err := tx.AttendanceDeduction.Update().Where(attendancededuction.TenantID(tenantID), attendancededuction.PayslipIDIn(ids...)).
		SetStatus(attendancededuction.StatusApproved).ClearPayslipID().Exec(ctx); err != nil {
		return err
	}
	if err := tx.PieceOutput.Update().Where(pieceoutput.TenantID(tenantID), pieceoutput.PayslipIDIn(ids...)).
		SetStatus(pieceoutput.StatusApproved).ClearPayslipID().Exec(ctx); err != nil {
		return err
	}
	if err := tx.EmployeeExit.Update().Where(employeeexit.TenantID(tenantID), employeeexit.FinalPayslipIDIn(ids...)).
		ClearFinalPayslipID().Exec(ctx); err != nil {
		return err
	}
	return unlinkClaims(ctx, tx, tenantID, ids)
}

// unlinkClaims takes unpaid claims off the payslips that carried them, so another month can pay them.
func unlinkClaims(ctx context.Context, tx *ent.Tx, tenantID uuid.UUID, payslipIDs []uuid.UUID) error {
	vals := make([]any, len(payslipIDs))
	for i, id := range payslipIDs {
		vals[i] = id.String()
	}
	rows, err := tx.ExpenseClaim.Query().Where(expenseclaim.TenantID(tenantID), expenseclaim.IsPaid(false), func(sel *sql.Selector) {
		sel.Where(sqljson.ValueIn(sel.C(expenseclaim.FieldMetadata), vals, sqljson.Path(claimMetaPayslip)))
	}).All(ctx)
	if err != nil {
		return err
	}
	for _, c := range rows {
		meta := make(map[string]any, len(c.Metadata))
		for k, v := range c.Metadata {
			if k != claimMetaPeriod && k != claimMetaPayslip {
				meta[k] = v
			}
		}
		if err := tx.ExpenseClaim.UpdateOneID(c.ID).SetMetadata(meta).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// deleteRunRequests removes the approval requests of the given runs with their steps.
func deleteRunRequests(ctx context.Context, tx *ent.Tx, tenantID uuid.UUID, runs map[uuid.UUID]bool) error {
	for _, chunk := range chunkIDs(runs) {
		asked, err := tx.ApprovalRequest.Query().Where(approvalrequest.TenantID(tenantID),
			approvalrequest.ModuleEQ(approvalrequest.ModulePayroll), approvalrequest.ObjectIDIn(chunk...)).IDs(ctx)
		if err != nil {
			return err
		}
		if len(asked) == 0 {
			continue
		}
		if _, err := tx.ApprovalStepAction.Delete().Where(approvalstepaction.TenantID(tenantID), approvalstepaction.RequestIDIn(asked...)).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.ApprovalRequest.Delete().Where(approvalrequest.TenantID(tenantID), approvalrequest.IDIn(asked...)).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}
