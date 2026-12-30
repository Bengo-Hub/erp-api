package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Bengo-Hub/pagination"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent/staffpurchasededuction"
	"github.com/Bengo-Hub/erp-api/internal/modules/staffpurchase"
)

// StaffPurchaseHandler serves what employees buy and pay from their salary: the purchases pos-api
// sends, the ones HR writes down, and the balances.
type StaffPurchaseHandler struct {
	log *zap.Logger
	svc *staffpurchase.Service
}

func NewStaffPurchaseHandler(log *zap.Logger, svc *staffpurchase.Service) *StaffPurchaseHandler {
	return &StaffPurchaseHandler{log: log.Named("hrm.staff_purchase"), svc: svc}
}

func (h *StaffPurchaseHandler) RegisterRoutes(r chi.Router) {
	r.Get("/hrm/staff-purchases", h.List)
	r.Post("/hrm/staff-purchases", h.Create)
	r.Put("/hrm/staff-purchases/{id}", h.Update)
	r.Delete("/hrm/staff-purchases/{id}", h.Delete)
	r.Get("/hrm/staff-sync/status", h.SyncStatus)
}

// List pages through the purchases. Employees see their own; whoever sees payroll sees everybody's.
func (h *StaffPurchaseHandler) List(w http.ResponseWriter, r *http.Request) {
	scope, f, ok := payrollList(w, r)
	if !ok {
		return
	}
	if f.Status != "" && staffpurchasededuction.StatusValidator(staffpurchasededuction.Status(f.Status)) != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown status")
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.List(r.Context(), scope.TenantID, staffpurchase.Filter{
		Who: f.People.On(scope.TenantID, staffpurchasededuction.FieldEmployeeID), Status: f.Status, From: f.From, To: f.To}, p.Limit, p.Offset)
	if err != nil {
		writeServiceError(w, h.log, err, "list staff purchases")
		return
	}
	writePaginated(w, rows, total, p)
}

// staffPurchaseBody is HR's form.
type staffPurchaseBody struct {
	EmployeeID   string          `json:"employee_id"`
	Description  string          `json:"description"`
	Amount       decimal.Decimal `json:"amount"`
	PurchasedOn  string          `json:"purchased_on"`
	RecoverFrom  string          `json:"recover_from"` // YYYY-MM, empty = the month of the purchase
	Installments int             `json:"installments"`
}

func readPurchase(w http.ResponseWriter, r *http.Request) (staffpurchase.Entry, bool) {
	var b staffPurchaseBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return staffpurchase.Entry{}, false
	}
	e := staffpurchase.Entry{Description: b.Description, Amount: b.Amount, Installments: b.Installments}
	e.EmployeeID, _ = uuid.Parse(b.EmployeeID) // the service refuses an empty one
	if b.PurchasedOn != "" {
		d, err := parseDate(b.PurchasedOn)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "purchased_on must be YYYY-MM-DD")
			return e, false
		}
		e.PurchasedOn = d
	}
	if b.RecoverFrom != "" {
		m, err := time.Parse("2006-01", b.RecoverFrom)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "recover_from must be YYYY-MM")
			return e, false
		}
		e.RecoverFrom = &m
	}
	return e, true
}

// Create takes a purchase from HR's form or, from pos-api, one made at the till.
func (h *StaffPurchaseHandler) Create(w http.ResponseWriter, r *http.Request) {
	if c, ok := authclient.ClaimsFromContext(r.Context()); ok && c != nil && c.TrustedService() {
		h.createFromTill(w, r)
		return
	}
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	e, ok := readPurchase(w, r)
	if !ok {
		return
	}
	row, err := h.svc.Record(r.Context(), scope.TenantID, e)
	if err != nil {
		writeServiceError(w, h.log, err, "save the staff purchase")
		return
	}
	writeJSON(w, http.StatusCreated, row)
}

func (h *StaffPurchaseHandler) Update(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	e, ok := readPurchase(w, r)
	if !ok {
		return
	}
	row, err := h.svc.Change(r.Context(), scope.TenantID, id, e)
	if err != nil {
		writeServiceError(w, h.log, err, "save the staff purchase")
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (h *StaffPurchaseHandler) Delete(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.Remove(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "remove the staff purchase")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type tillPurchaseBody struct {
	AuthUserID        string `json:"auth_user_id"`
	Origin            string `json:"origin"`
	POSReference      string `json:"pos_reference"`
	SourceKey         string `json:"source_key"`
	Principal         string `json:"principal"`
	InstallmentAmount string `json:"installment_amount"`
	InstallmentsTotal int    `json:"installments_total"`
	EmployeeEmail     string `json:"employee_email"`
	EmployeeName      string `json:"employee_name"`
	Description       string `json:"description"`
}

// createFromTill takes a sale pos-api wants taken off the salary (idempotent on source_key). The
// company is the X-Tenant-ID of the service call.
func (h *StaffPurchaseHandler) createFromTill(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil || tenantID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "bad_request", "X-Tenant-ID is required")
		return
	}
	var body tillPurchaseBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	authUserID, err := uuid.Parse(body.AuthUserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid auth_user_id")
		return
	}
	principal, err := decimal.NewFromString(body.Principal)
	if err != nil || !principal.IsPositive() {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid principal")
		return
	}
	install, _ := decimal.NewFromString(body.InstallmentAmount)

	res, err := h.svc.Create(r.Context(), tenantID, staffpurchase.CreateInput{
		AuthUserID:        authUserID,
		Origin:            body.Origin,
		POSReference:      body.POSReference,
		SourceKey:         body.SourceKey,
		Principal:         principal,
		InstallmentAmount: install,
		InstallmentsTotal: body.InstallmentsTotal,
		EmployeeEmail:     body.EmployeeEmail,
		EmployeeName:      body.EmployeeName,
		Description:       body.Description,
	})
	if errors.Is(err, staffpurchase.ErrNotEntitled) {
		writeError(w, http.StatusForbidden, "feature_not_available", "staff_fund_from_salary is not included in this tenant's plan")
		return
	}
	if err != nil {
		h.log.Error("create staff purchase", zap.Error(err))
		writeError(w, http.StatusUnprocessableEntity, "create_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

// SyncStatus returns what each employee still owes on staff purchases.
func (h *StaffPurchaseHandler) SyncStatus(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	rows, err := h.svc.SyncStatus(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "load the staff purchase balances")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}
