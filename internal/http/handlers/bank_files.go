package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/bankfile"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// previewLines is how many payments a preview shows as they are in the file.
const previewLines = 20

// BankFilesHandler serves /api/v1/hrm/bank-files: the files a company uploads to its bank to pay
// salaries, casual work, consultants and advances. They hold account numbers, so everything here
// needs the right to manage payroll.
type BankFilesHandler struct {
	log       *zap.Logger
	svc       *bankpay.Service
	downloads chi.Middlewares
}

func NewBankFilesHandler(log *zap.Logger, svc *bankpay.Service) *BankFilesHandler {
	return &BankFilesHandler{log: log.Named("hrm.bankfiles"), svc: svc}
}

// LimitDownloads puts a stricter rate limit on the download only. The preview asks again on every
// change of a filter, so it stays on the budget of the company.
func (h *BankFilesHandler) LimitDownloads(limit func(http.Handler) http.Handler) *BankFilesHandler {
	h.downloads = append(h.downloads, limit)
	return h
}

func (h *BankFilesHandler) RegisterRoutes(r chi.Router) {
	r.Get("/hrm/bank-files/accounts", h.Accounts)
	r.Put("/hrm/bank-files/accounts", h.SaveAccount)
	r.Post("/hrm/bank-files/preview", h.Preview)
	r.With(h.downloads...).Post("/hrm/bank-files/download", h.Download)
	r.Post("/hrm/bank-files/sample", h.Sample)

	manage := func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permPayrollManage) }
	one := inheritedSetting[bankfile.Template]{log: h.log, what: "the bank file template", system: h.svc.SystemTenant(), view: manage, manage: manage,
		load: func(ctx context.Context, tenant uuid.UUID) (inherited.Record[bankfile.Template], error) {
			it, err := h.svc.Template(ctx, tenant, chi.URLParamFromCtx(ctx, "key"))
			return it.Record, err
		},
		save: func(ctx context.Context, tenant uuid.UUID, patch []byte) (inherited.Record[bankfile.Template], error) {
			return h.svc.SaveTemplate(ctx, tenant, chi.URLParamFromCtx(ctx, "key"), patch)
		},
		reset: func(ctx context.Context, tenant uuid.UUID) (inherited.Record[bankfile.Template], error) {
			return h.svc.ResetTemplate(ctx, tenant, chi.URLParamFromCtx(ctx, "key"))
		}}
	one.register(r, "/hrm/bank-files/templates/{key}")

	r.Get("/hrm/bank-files/templates", func(w http.ResponseWriter, r *http.Request) {
		tenant, ok := one.tenant(w, r, manage)
		if !ok {
			return
		}
		items, err := h.svc.Templates(r.Context(), tenant)
		if err != nil {
			writeServiceError(w, h.log, err, "list the bank file templates")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"templates": items, "fields": bankfile.Fields(),
			"date_formats": bankfile.DateFormats, "phone_formats": bankfile.PhoneFormats})
	})
	r.Post("/hrm/bank-files/templates", func(w http.ResponseWriter, r *http.Request) {
		tenant, ok := one.tenant(w, r, manage)
		if !ok {
			return
		}
		var b struct {
			From string `json:"from"` // the key of the template to copy; blank starts empty
			Name string `json:"name"`
		}
		if !decodeJSONLimited(w, r, &b) {
			return
		}
		it, err := h.svc.AddTemplate(r.Context(), tenant, b.From, b.Name)
		if err != nil {
			one.answer(w, it.Record, err, "add ")
			return
		}
		writeJSON(w, http.StatusCreated, it)
	})
}

// Accounts lists the company's bank accounts to pay from.
func (h *BankFilesHandler) Accounts(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	out, err := h.svc.Accounts(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "list the paying accounts")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// SaveAccount keeps the details of a paying account in Treasury, so invoices, payments and the next
// files use the same ones.
func (h *BankFilesHandler) SaveAccount(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b bankpay.Payer
	if !decodeJSONLimited(w, r, &b) {
		return
	}
	out, err := h.svc.SaveAccount(r.Context(), scope.TenantID, b)
	if err != nil {
		writeServiceError(w, h.log, err, "save the paying account")
		return
	}
	h.log.Info("paying account saved in treasury", zap.Stringer("tenant_id", scope.TenantID), zap.Stringer("account_id", out.ID), zap.Stringer("by", scope.UserID))
	writeJSON(w, http.StatusOK, out)
}

// bankFileBody says which file to make. Who is paid is narrowed with the people filters in the
// query string, as in every payroll list.
type bankFileBody struct {
	Source   string          `json:"source"`
	Month    string          `json:"month"` // YYYY-MM
	Kind     string          `json:"kind"`
	Template string          `json:"template"`
	Payer    bankpay.Payer   `json:"payer"`
	Date     string          `json:"date"`
	Merge    bool            `json:"merge"`
	Again    bool            `json:"again"`
	Total    decimal.Decimal `json:"total"` // of the preview, for a download
}

func (h *BankFilesHandler) request(w http.ResponseWriter, r *http.Request) (RequestScope, bankpay.Request, decimal.Decimal, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return scope, bankpay.Request{}, decimal.Zero, false
	}
	var b bankFileBody
	if !decodeJSONLimited(w, r, &b) {
		return scope, bankpay.Request{}, decimal.Zero, false
	}
	month, ok := parsePeriod(b.Month)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "choose a month")
		return scope, bankpay.Request{}, decimal.Zero, false
	}
	date := time.Now()
	if b.Date != "" {
		var err error
		if date, err = parseDate(b.Date); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "the payment date is not a date")
			return scope, bankpay.Request{}, decimal.Zero, false
		}
	}
	return scope, bankpay.Request{Source: b.Source, Month: month, People: peopleFilter(r, scope), Kind: b.Kind,
		Template: b.Template, Payer: b.Payer, Date: date, Merge: b.Merge, Again: b.Again}, b.Total, true
}

// Preview shows the first lines as they will be in the file, the totals and who is left out.
func (h *BankFilesHandler) Preview(w http.ResponseWriter, r *http.Request) {
	scope, req, _, ok := h.request(w, r)
	if !ok {
		return
	}
	p, err := h.svc.Plan(r.Context(), scope.TenantID, req)
	if err != nil {
		writeServiceError(w, h.log, err, "preview the bank file")
		return
	}
	left := p.LeftOut
	if left == nil {
		left = []bankpay.LeftOut{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rows":         firstRows(p.Template.Value, p.Batch),
		"payments":     len(p.Batch.Payments),
		"total":        p.Total.StringFixed(4),
		"file_total":   p.Written.StringFixed(2),
		"currency":     p.Currency,
		"left_out":     left,
		"left_total":   p.LeftSum.StringFixed(4),
		"due_total":    p.Total.Add(p.LeftSum).StringFixed(4),
		"warnings":     append([]string{}, p.Warnings...),
		"payer_blanks": append([]string{}, p.NoPayer...),
	})
}

func firstRows(t bankfile.Template, b bankfile.Batch) [][]string {
	b.Payments = b.Payments[:min(len(b.Payments), previewLines)]
	return append([][]string{}, t.Rows(b)...)
}

// Download sends the file.
func (h *BankFilesHandler) Download(w http.ResponseWriter, r *http.Request) {
	scope, req, seen, ok := h.request(w, r)
	if !ok {
		return
	}
	f, err := h.svc.Download(r.Context(), scope.TenantID, scope.UserID, req, seen)
	if err != nil {
		writeServiceError(w, h.log, err, "write the bank file")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	streamDownload(w, f.Body, f.Mime, f.Name)
}

// Sample shows what a template that is being edited makes of two invented people.
func (h *BankFilesHandler) Sample(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var t bankfile.Template
	if !decodeJSONLimited(w, r, &t) {
		return
	}
	if err := t.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_setting", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": firstRows(t, bankfile.Sample(time.Now()))})
}
