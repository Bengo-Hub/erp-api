package handlers

import (
	"context"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authtenant"
	"github.com/Bengo-Hub/erp-api/internal/ent/department"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebankaccount"
	"github.com/Bengo-Hub/erp-api/internal/ent/hrdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/region"
	"github.com/Bengo-Hub/erp-api/internal/ent/salarydetails"
	"github.com/Bengo-Hub/erp-api/internal/modules/approvals"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs/adapters"
	docseq "github.com/Bengo-Hub/erp-api/internal/modules/docs/sequence"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/reports"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/platform/signatures"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

// DocumentsHandler serves authenticated document downloads (payslip PDFs). It owns the
// branding resolution + adapter wiring; report exports are mounted on ReportsHandler.
type DocumentsHandler struct {
	log      *zap.Logger
	orm      *ent.Client
	branding *platformauth.BrandingClient
	payroll  *payroll.Service
	docs     *docs.DocumentService
	seq      *docseq.Service
	treasury *treasury.Client
	// Approver signatures on "Approved By" lines (documents_signatures.go). Both optional.
	approvals  *approvals.Service
	signatures *signatures.Service
	mail       *payemails.Service // optional
}

func NewDocumentsHandler(
	log *zap.Logger,
	orm *ent.Client,
	branding *platformauth.BrandingClient,
	payrollSvc *payroll.Service,
	docSvc *docs.DocumentService,
	seq *docseq.Service,
) *DocumentsHandler {
	return &DocumentsHandler{
		log:      log.Named("documents"),
		orm:      orm,
		branding: branding,
		payroll:  payrollSvc,
		docs:     docSvc,
		seq:      seq,
	}
}

// WithPayEmails lets payslips and vouchers be e-mailed from the older routes.
func (h *DocumentsHandler) WithPayEmails(m *payemails.Service) *DocumentsHandler {
	h.mail = m
	return h
}

// WithTreasury wires the treasury payout S2S client so an approved consultant voucher's net can
// be disbursed. Optional — nil leaves the voucher approved-but-unpaid (GL still posts via event).
func (h *DocumentsHandler) WithTreasury(t *treasury.Client) *DocumentsHandler {
	h.treasury = t
	return h
}

func (h *DocumentsHandler) RegisterRoutes(r chi.Router) {
	// Any table of a page as PDF, Excel or CSV (document_sheet.go).
	r.Post("/documents/sheet", h.PrintSheet)
	r.Get("/hrm/payroll/{id}/pdf", h.PayslipPDF)
	r.Post("/hrm/payroll/email-payslips", h.EmailPayslips)
	// Consultant WHT payment vouchers (paid via treasury AP/payout, not PAYE).
	r.Get("/hrm/payroll/wht-rates", h.GetWHTRates)
	r.Put("/hrm/payroll/wht-rates", h.SaveWHTRates)
	r.Get("/hrm/payroll/consultant-vouchers", h.ListConsultantVouchers)
	r.Post("/hrm/payroll/consultant-vouchers", h.CreateConsultantVoucher)
	r.Get("/hrm/payroll/consultant-vouchers/{id}", h.GetConsultantVoucher)
	r.Post("/hrm/payroll/consultant-vouchers/{id}/approve", h.ApproveConsultantVoucher)
	r.Delete("/hrm/payroll/consultant-vouchers/{id}", h.DeleteConsultantVoucher)
	r.Get("/hrm/payroll/consultant-vouchers/{id}/pdf", h.ConsultantVoucherPDF)
	r.Post("/hrm/payroll/consultant-vouchers/email", h.EmailConsultantVouchers)
}

// PayslipPDF streams a tenant-branded payslip PDF: any for whoever sees payroll, else the caller's
// own once it is approved.
func (h *DocumentsHandler) PayslipPDF(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}

	ps, err := h.payroll.GetPayslip(r.Context(), scope.TenantID, id)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "payslip not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch payslip")
		return
	}

	if !mayOpenPayslip(w, r, scope, ps) {
		return
	}
	emp, err := h.payroll.GetEmployee(r.Context(), scope.TenantID, ps.EmployeeID)
	if err != nil && !ent.IsNotFound(err) {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch employee")
		return
	}

	body, filename, mime, err := h.payslipPDFBytes(r.Context(), scope.TenantID, ps, emp)
	if err != nil {
		h.log.Error("payslip pdf generate", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to generate payslip")
		return
	}
	streamDownload(w, body, mime, filename)
}

// payslipPDFBytes resolves branding + identity, builds the breakdown and renders the
// tenant-branded payslip PDF. Shared by the download endpoint and the email flow.
func (h *DocumentsHandler) payslipPDFBytes(ctx context.Context, tenantID uuid.UUID, ps *ent.Payslip, emp *ent.Employee) ([]byte, string, string, error) {
	ti := h.tenantInfo(ctx, tenantID)
	// Without its lines the payslip would show lump sums as if that were all there is: better no file.
	lines, err := h.payroll.LinesOf(ctx, tenantID, []uuid.UUID{ps.ID})
	if err != nil {
		return nil, "", "", err
	}
	in := h.payslipInput(ctx, tenantID, ps, emp)
	breakdown := payroll.BuildPayslipBreakdownWithLines(ps, lines[ps.ID])
	doc := adapters.PayslipToDocument(in, breakdown, ti)
	h.applyPayslipSignoff(ctx, tenantID, ps, doc)
	body, mime, err := h.docs.Generate(doc, docs.FormatPDF)
	if err != nil {
		return nil, "", "", err
	}
	return body, in.DocNumber + ".pdf", mime, nil
}

// payoutNames is how a payslip names the ways of paying a salary (salary_details.preferred_payout_method).
var payoutNames = map[string]string{
	"": "Bank Transfer", "bank_transfer": "Bank Transfer", "mpesa_b2c": "M-Pesa",
	"airtel": "Airtel Money", "paystack_mobile": "Mobile Money", "cash": "Cash",
}

// payslipInput assembles the employee/period identity for the payslip document,
// allocating a PAY-prefixed document number.
func (h *DocumentsHandler) payslipInput(ctx context.Context, tenantID uuid.UUID, ps *ent.Payslip, emp *ent.Employee) adapters.PayslipInput {
	name, number := h.payroll.EmployeeLabel(ctx, tenantID, ps.EmployeeID)
	in := adapters.PayslipInput{
		EmployeeName:   name,
		EmployeeNumber: number,
		Currency:       "KES",
		Status:         ps.ApprovalStatus,
	}
	if emp != nil {
		in.EmployeeEmail = emp.Email
		in.EmployeeKraPin = emp.PinNo
		in.NationalID = emp.NationalID
		if emp.ShifOrNhifNumber != nil {
			in.ShifNumber = *emp.ShifOrNhifNumber
		}
		in.NssfNumber = emp.NssfNo
	}
	// Department and region from hr_details.
	if hr, err := h.orm.HRDetails.Query().
		Where(hrdetails.TenantID(tenantID), hrdetails.EmployeeID(ps.EmployeeID)).First(ctx); err == nil && hr != nil {
		if hr.DepartmentID != nil {
			if dep, derr := h.orm.Department.Query().Where(department.ID(*hr.DepartmentID), department.TenantID(tenantID)).First(ctx); derr == nil && dep != nil {
				in.Department = dep.Title
			}
		}
		if hr.RegionID != nil {
			if reg, rerr := h.orm.Region.Query().Where(region.ID(*hr.RegionID), region.Or(region.TenantID(tenantID), region.TenantIDIsNil())).First(ctx); rerr == nil && reg != nil {
				in.Region = reg.Name
			}
		}
	}
	if ps.PaymentPeriod != nil {
		in.PeriodLabel = ps.PaymentPeriod.Format("January 2006")
	}
	if ps.Published && ps.UpdatedAt.Year() > 1 {
		in.PaymentDate = ps.UpdatedAt.Format("02 Jan 2006")
	}
	in.DocNumber = h.payslipNumber(ctx, tenantID, ps)
	// How the salary is paid, as set on the salary of that month, and the bank account it goes to.
	month := ps.CreatedAt
	if ps.PaymentPeriod != nil {
		month = *ps.PaymentPeriod
	}
	in.PaymentMode = "Bank Transfer"
	if rows, err := h.orm.SalaryDetails.Query().
		Where(salarydetails.TenantID(tenantID), salarydetails.EmployeeID(ps.EmployeeID)).All(ctx); err != nil {
		h.log.Warn("salary for a payslip not read", zap.Error(err))
	} else if sal := employees.SalaryInForce(rows, employees.MonthEnd(month)); sal != nil {
		in.PaymentMode = payoutNames[sal.PreferredPayoutMethod]
	}
	if in.PaymentMode != "Bank Transfer" {
		return in
	}
	if ba, err := h.orm.EmployeeBankAccount.Query().
		Where(employeebankaccount.TenantID(tenantID), employeebankaccount.EmployeeID(ps.EmployeeID), employeebankaccount.IsPrimary(true)).
		First(ctx); err == nil && ba != nil {
		in.Bank = &docs.BankDetails{
			BankName:      ba.BankName,
			BranchCode:    ba.BranchName,
			AccountName:   ba.AccountName,
			AccountNumber: ba.AccountNumber,
		}
	}
	return in
}

// payslipNumber is the number printed on a payslip. It is drawn the first time and kept, so the copy in
// somebody's mailbox and the one HR prints next year carry the same number.
func (h *DocumentsHandler) payslipNumber(ctx context.Context, tenantID uuid.UUID, ps *ent.Payslip) string {
	if ps.Number != "" {
		return ps.Number
	}
	num, err := h.seq.GenerateNumber(ctx, tenantID, docseq.DocTypePayslip)
	if err != nil {
		h.log.Warn("number for a payslip", zap.Error(err), zap.Stringer("payslip_id", ps.ID))
		return "PAY-" + ps.ID.String()[:8]
	}
	if err := h.orm.Payslip.Update().Where(payslip.TenantID(tenantID), payslip.ID(ps.ID)).SetNumber(num).Exec(ctx); err != nil {
		h.log.Warn("keep the number of a payslip", zap.Error(err), zap.Stringer("payslip_id", ps.ID))
	}
	ps.Number = num
	return num
}

// tenantInfo resolves the tenant slug from the local AuthTenant shadow, fetches auth-api
// branding (logo/colors/name/address/KRA pin) and maps it to a docs TenantInfo. Branding
// failures degrade gracefully — the document renders with the slug + default palette.
func (h *DocumentsHandler) tenantInfo(ctx context.Context, tenantID uuid.UUID) adapters.TenantInfo {
	slug := ""
	if at, err := h.orm.AuthTenant.Query().Where(authtenant.ID(tenantID)).Only(ctx); err == nil {
		slug = at.Slug
	}
	var bd *adapters.BrandingData
	if slug != "" && h.branding != nil {
		if b, err := h.branding.GetBySlug(ctx, slug); err == nil && b != nil {
			bd = &adapters.BrandingData{
				Name:         b.Name,
				Slug:         b.Slug,
				LogoURL:      b.LogoURL,
				PrimaryColor: b.PrimaryColor,
				KraPin:       b.KraPin,
				Address:      b.Address,
			}
		}
	}
	ti := adapters.FromBranding(slug, bd)
	zone, err := attendance.CompanyZone(ctx, h.orm, tenantID)
	if err != nil {
		h.log.Warn("read the company time zone for a document", zap.Error(err), zap.Stringer("tenant_id", tenantID))
	}
	ti.Zone = zone
	return ti
}

// ReportToDocumentSvc adapts + generates a report export. It is exported on
// DocumentsHandler so ReportsHandler can reuse the same branding/adapter/generate path.
func (h *DocumentsHandler) GenerateReport(ctx context.Context, tenantID uuid.UUID, rep *reports.Report, format docs.Format, sign func(*docs.Document)) ([]byte, string, string, error) {
	ti := h.tenantInfo(ctx, tenantID)
	docNumber := ""
	if num, err := h.seq.GenerateNumber(ctx, tenantID, docseq.DocTypePayrollReport); err == nil {
		docNumber = num
	}
	doc := adapters.ReportToDocument(rep, docNumber, ti)
	sign(doc)
	body, mime, err := h.docs.Generate(doc, format)
	if err != nil {
		return nil, "", "", err
	}
	filename := rep.Report
	if filename == "" {
		filename = "report"
	}
	ext := "pdf"
	if format == docs.FormatXLSX {
		ext = "xlsx"
	} else if format == docs.FormatCSV {
		ext = "csv"
	}
	return body, mime, fmt.Sprintf("%s-%s.%s", filename, ti.Now().Format("20060102"), ext), nil
}

// streamDownload writes a binary document as an attachment download.
func streamDownload(w http.ResponseWriter, body []byte, mime, filename string) {
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
