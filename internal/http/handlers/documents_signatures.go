package handlers

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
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
	if name := h.signers().name(ctx, tenantID, userID); name != "" {
		doc.ApprovedBy = name
	}
	doc.ApprovedBySignature = h.signatures.ForRecord(ctx, tenantID, userID, sig)
}

// applyPayslipSignoff names whoever ran the payroll on the "Prepared By" line and signs an approved
// payslip with the final approver of its run.
func (h *DocumentsHandler) applyPayslipSignoff(ctx context.Context, tenantID uuid.UUID, ps *ent.Payslip, doc *docs.Document) {
	if ps == nil || doc == nil || ps.PaymentPeriod == nil {
		return
	}
	var by, outlet uuid.UUID
	if ps.CreatedBy != nil {
		by = *ps.CreatedBy
	}
	if ps.OutletID != nil {
		outlet = *ps.OutletID
	}
	h.applyRunSignoff(ctx, tenantID, ps.PaymentPeriod.UTC(), outlet, by, ps.ApprovalStatus == "approved", doc)
}

// applyRunSignoff signs a document of a payroll run: prepared by whoever ran it, approved by its final
// approver. A run is approved company-wide or for one outlet, so both scopes are checked.
func (h *DocumentsHandler) applyRunSignoff(ctx context.Context, tenantID uuid.UUID, month time.Time, outlet, by uuid.UUID, approved bool, doc *docs.Document) {
	who := h.signers()
	if name := who.name(ctx, tenantID, append([]uuid.UUID{by}, who.payrollRunners(ctx, tenantID, month)...)...); name != "" {
		doc.PreparedBy = name
	}
	if h.approvals == nil || !approved {
		return
	}
	ids := []uuid.UUID{payroll.RunApprovalObjectID(tenantID, month, uuid.Nil)}
	if outlet != uuid.Nil {
		ids = append(ids, payroll.RunApprovalObjectID(tenantID, month, outlet))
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

// applyVoucherSignoff names who made a consultant voucher and signs an approved one with its approver.
func (h *DocumentsHandler) applyVoucherSignoff(ctx context.Context, tenantID uuid.UUID, v *ent.ConsultantVoucher, doc *docs.Document) {
	if v == nil {
		return
	}
	if v.CreatedBy != nil {
		if name := h.signers().name(ctx, tenantID, *v.CreatedBy); name != "" {
			doc.PreparedBy = name
		}
	}
	if v.ApproverID == nil {
		return
	}
	h.applySignoff(ctx, tenantID, *v.ApproverID, signatures.FromMetadata(v.Metadata), doc)
}

func (h *DocumentsHandler) signers() signers {
	return signers{log: h.log, orm: h.orm, signatures: h.signatures}
}

// signedBy names whoever exports a report as the one who prepared it.
func (h *DocumentsHandler) signedBy(ctx context.Context, scope RequestScope) func(*docs.Document) {
	return func(doc *docs.Document) {
		if name := h.signers().name(ctx, scope.TenantID, scope.UserID); name != "" {
			doc.PreparedBy = name
		}
	}
}

// signedAsRun signs a report on a payroll run the way its payslips are signed.
func (h *DocumentsHandler) signedAsRun(ctx context.Context, scope RequestScope, month time.Time, outlet *uuid.UUID) func(*docs.Document) {
	return func(doc *docs.Document) {
		h.signedBy(ctx, scope)(doc)
		id := uuid.Nil
		if outlet != nil {
			id = *outlet
		}
		h.applyRunSignoff(ctx, scope.TenantID, month, id, uuid.Nil, true, doc)
	}
}
