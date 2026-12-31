package handlers

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/customuser"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/approvals"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/platform/signatures"
)

// WithSignatures puts the approver's signature on the "Approved By" line of payslips and consultant
// vouchers: the fixed copy kept when they approved, or their current auth-api signature for an
// approval made before copies existed. Optional: without it the line shows the tenant's default
// signatory name and no image. A missing signature never stops a document.
func (h *DocumentsHandler) WithSignatures(a *approvals.Service, s *signatures.Service) *DocumentsHandler {
	h.approvals = a
	h.signatures = s
	return h
}

// applySignoff writes the approver's name and signature onto the document's "Approved By" line.
func (h *DocumentsHandler) applySignoff(ctx context.Context, tenantID, userID uuid.UUID, sig signatures.Copy, doc *docs.Document) {
	if doc == nil || userID == uuid.Nil {
		return
	}
	if name := h.userDisplayName(ctx, tenantID, userID); name != "" {
		doc.ApprovedBy = name
	}
	doc.ApprovedBySignature = h.signatures.ForRecord(ctx, tenantID, userID, sig)
}

// applyPayslipSignoff names whoever ran the payroll on the "Prepared By" line and signs an approved
// payslip with the final approver of its run. A run is approved company-wide or for one outlet, so
// both scopes are checked.
func (h *DocumentsHandler) applyPayslipSignoff(ctx context.Context, tenantID uuid.UUID, ps *ent.Payslip, doc *docs.Document) {
	if ps == nil || doc == nil {
		return
	}
	if ps.CreatedBy != nil {
		if name := h.userDisplayName(ctx, tenantID, *ps.CreatedBy); name != "" {
			doc.PreparedBy = name
		}
	}
	if h.approvals == nil || ps.PaymentPeriod == nil || ps.ApprovalStatus != "approved" {
		return
	}
	period := ps.PaymentPeriod.UTC()
	ids := []uuid.UUID{payroll.RunApprovalObjectID(tenantID, period, uuid.Nil)}
	if ps.OutletID != nil && *ps.OutletID != uuid.Nil {
		ids = append(ids, payroll.RunApprovalObjectID(tenantID, period, *ps.OutletID))
	}
	so, err := h.approvals.FinalSignoff(ctx, tenantID, payroll.ModulePayroll, ids...)
	if err != nil {
		h.log.Warn("payslip sign-off lookup", zap.Error(err))
		return
	}
	if so == nil {
		return
	}
	h.applySignoff(ctx, tenantID, so.UserID, so.Signature, doc)
}

// applyVoucherSignoff signs an approved consultant voucher with its approver.
func (h *DocumentsHandler) applyVoucherSignoff(ctx context.Context, tenantID uuid.UUID, v *ent.ConsultantVoucher, doc *docs.Document) {
	if v == nil || v.ApproverID == nil {
		return
	}
	h.applySignoff(ctx, tenantID, *v.ApproverID, signatures.FromMetadata(v.Metadata), doc)
}

// userDisplayName is the name of an SSO user in the tenant: the one HR keeps for them, else the one on
// their login, "" when neither is known.
func (h *DocumentsHandler) userDisplayName(ctx context.Context, tenantID, userID uuid.UUID) string {
	logins, err := h.orm.CustomUser.Query().
		Where(customuser.Or(customuser.ID(userID), customuser.ExternalID(userID.String()))).All(ctx)
	if err != nil {
		h.log.Warn("name of a login", zap.Error(err))
	}
	ids := []uuid.UUID{userID}
	for _, u := range logins {
		ids = append(ids, u.ID)
	}
	emp, err := h.orm.Employee.Query().
		Where(employee.TenantID(tenantID), employee.UserIDIn(ids...)).
		Order(ent.Asc(employee.FieldDeleted)). // the record in use before a removed one
		First(ctx)
	if err == nil {
		return strings.TrimSpace(emp.FirstName + " " + emp.LastName)
	}
	for _, u := range logins {
		if name := strings.TrimSpace(u.FirstName + " " + u.LastName); name != "" {
			return name
		}
	}
	return ""
}
