package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebenefit"
	"github.com/Bengo-Hub/erp-api/internal/ent/generalhrsettings"
	"github.com/Bengo-Hub/erp-api/internal/ent/payrollcomponent"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

// PayrollSettingsHandler serves /api/v1/hrm/payroll-settings/* (components, loans,
// formulas, relief, general HR settings). Reuses the payrollsettings service for
// formula resolution and direct tenant-scoped Ent access for the config tables.
type PayrollSettingsHandler struct {
	log *zap.Logger
	svc *payrollsettings.Service
	orm *ent.Client
	// rates reads treasury's approved statutory rates (nil when treasury is not configured).
	rates func(ctx context.Context) ([]treasury.StatutoryRate, error)
}

func NewPayrollSettingsHandler(log *zap.Logger, svc *payrollsettings.Service, orm *ent.Client) *PayrollSettingsHandler {
	return &PayrollSettingsHandler{log: log.Named("hrm.payroll-settings"), svc: svc, orm: orm}
}

// WithTreasuryRates wires the treasury statutory rate reader used by the platform rate sync.
func (h *PayrollSettingsHandler) WithTreasuryRates(f func(ctx context.Context) ([]treasury.StatutoryRate, error)) *PayrollSettingsHandler {
	h.rates = f
	return h
}

func (h *PayrollSettingsHandler) RegisterRoutes(r chi.Router) {
	r.Route("/hrm/payroll-settings", func(pr chi.Router) {
		pr.Get("/payroll-components", h.ListComponents)
		pr.Post("/payroll-components", h.CreateComponent)
		pr.Get("/payroll-components/{id}", h.GetComponent)
		pr.Put("/payroll-components/{id}", h.UpdateComponent)
		pr.Delete("/payroll-components/{id}", h.DeleteComponent)
		pr.Post("/payroll-components/{id}/activation", h.SetComponentActive)
		pr.Post("/payroll-components/{id}/revert", h.RevertComponent)

		// Earnings and deductions given to one employee (employee_pay_components.go).
		pr.Get("/employees/{employeeId}/components", h.ListEmployeeComponents)
		pr.Post("/employees/{employeeId}/components", h.SaveEmployeeComponent)
		pr.Put("/employees/{employeeId}/components/{id}", h.SaveEmployeeComponent)
		pr.Delete("/employees/{employeeId}/components/{id}", h.DeleteEmployeeComponent)

		pr.Get("/loans", h.ListLoans)
		pr.Post("/loans", h.CreateLoan)
		pr.Post("/loans/schedule", h.LoanSchedule)
		pr.Get("/loans/{id}", h.GetLoan)
		pr.Put("/loans/{id}", h.UpdateLoan)
		pr.Delete("/loans/{id}", h.DeleteLoan)
		pr.Get("/loans/{id}/recoveries", h.LoanRecoveries)

		// Loan types (the products an employee loan is issued under).
		pr.Get("/loan-types", h.ListLoanTypes)
		pr.Post("/loan-types", h.CreateLoanType)
		pr.Put("/loan-types/{id}", h.UpdateLoanType)
		pr.Delete("/loan-types/{id}", h.DeleteLoanType)

		pr.Get("/formulas", h.ListFormulas)
		pr.Get("/formulas/relief-status", h.ReliefStatus)
		pr.Get("/formulas/reliefs", h.ListReliefs)
		pr.Get("/levy-bases", h.ListLevyBases)
		pr.Put("/levy-bases/{code}", h.SetLevyRule)
		pr.Delete("/levy-bases/{code}/{from}", h.CancelLevyRule)
		pr.Get("/deduction-limits", h.GetDeductionLimits)
		pr.Put("/deduction-limits", h.SetDeductionLimits)
		pr.Post("/formula-management", h.FormulaManagement)
		pr.Post("/formulas", h.CreateFormula)
		pr.Get("/formulas/{id}", h.GetFormula)
		pr.Put("/formulas/{id}", h.UpdateFormula)
		pr.Delete("/formulas/{id}", h.DeleteFormula)
		pr.Post("/formulas/{id}/customise", h.CustomiseFormula)
		pr.Post("/formulas/{id}/revert", h.RevertFormula)
		pr.Post("/platform/treasury-rate-sync", h.SyncTreasuryRates)

		pr.Get("/general-hr-settings", h.GetGeneralHR)
		pr.Post("/general-hr-settings", h.UpsertGeneralHR)
		pr.Put("/general-hr-settings/{id}", h.UpsertGeneralHR)

		// Rates of a leaver's final pay (inherited_settings.go).
		registerFinalPay(pr, h.log, h.svc)
	})
}

// ---- Components ----

// How a component's amount is worked out.
const (
	calcAmount     = "amount"
	calcPercentage = "percentage"
	calcUnits      = "units"
)

func componentCalculation(rc payrollsettings.ResolvedComponent) string {
	switch {
	case rc.Percentage.IsPositive():
		return calcPercentage
	case rc.UnitRate.IsPositive():
		return calcUnits
	}
	return calcAmount
}

// componentView serialises a resolved component: its effective values plus where they come from
// (source platform or tenant), whether the tenant customised it and what drives it.
func componentView(rc payrollsettings.ResolvedComponent) map[string]any {
	c := rc.Component
	platformRow := rc.Source == payrollsettings.SourcePlatform || rc.Customised
	v := map[string]any{
		"id":             c.ID,
		"code":           rc.Code,
		"name":           rc.Title,
		"title":          rc.Title,
		"category":       c.Category,
		"mode":           c.Mode,
		"is_active":      rc.Active,
		"default_active": rc.DefaultActive,
		"source":         rc.Source,
		"is_platform":    platformRow,
		"customised":     rc.Customised,
		"managed_by":     rc.ManagedBy,
		"opt_in":         platformRow && !rc.Statutory && rc.ManagedBy == "",
		// assignable: switched on and given to employees one by one (not statutory, not driven by
		// its own module); reference_label names the number an assignment must carry, if any.
		"assignable":      payrollsettings.Assignable(rc),
		"reference_label": payrollsettings.ReferenceLabel(rc.Code),
		"non_cash":        c.NonCash,
		"statutory":       rc.Statutory,
		"checkoff":        c.Checkoff,
		// Default monetary config (employee + employer side) so the UI shows the rate/amount.
		"amount":              rc.Amount.StringFixed(2),
		"percentage":          rc.Percentage.StringFixed(2),
		"percent_of":          rc.PercentOf,
		"employer_amount":     rc.EmployerAmount.StringFixed(2),
		"employer_percentage": rc.EmployerPercentage.StringFixed(2),
		"unit_type":           rc.UnitType,
		"unit_rate":           rc.UnitRate.StringFixed(2),
		"quantity":            rc.Quantity.StringFixed(2),
		"calculation":         componentCalculation(rc),
		"applies_to":          rc.AppliesTo,
		"description":         rc.Description,
		"registration_no":     rc.RegistrationNo,
		"deduction_phase":     c.DeductionPhase,
		"created_at":          c.CreatedAt.Format(time.RFC3339),
	}
	if rc.EffectiveFrom != nil {
		v["effective_from"] = rc.EffectiveFrom.Format("2006-01-02")
	}
	if rc.EffectiveTo != nil {
		v["effective_to"] = rc.EffectiveTo.Format("2006-01-02")
	}
	if rc.TaxableStatus != "" {
		v["is_taxable"] = rc.TaxableStatus == "taxable"
		v["taxable_status"] = rc.TaxableStatus
	}
	return v
}

func (h *PayrollSettingsHandler) ListComponents(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	tenant := h.settingsTenant(r, scope)
	rows, err := h.svc.ResolveComponents(r.Context(), tenant, r.URL.Query().Get("category"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list components")
		return
	}
	people, err := h.svc.PeopleCounts(r.Context(), tenant, firstOfThisMonth())
	if err != nil {
		h.log.Error("count people per component", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list components")
		return
	}
	activeOnly := r.URL.Query().Get("active") == "true"
	out := make([]map[string]any, 0, len(rows))
	for _, c := range rows {
		if activeOnly && !c.Active {
			continue
		}
		v := componentView(c)
		n := people[c.Component.ID]
		v["people"], v["people_left_out"] = n.Given, n.LeftOut
		out = append(out, v)
	}
	writePagedSlice(w, out, pagination.Parse(r))
}

// settingsTenant is the tenant whose payroll settings a request reads or writes: the platform
// tenant when a platform owner asks for scope=platform, else the caller's tenant.
func (h *PayrollSettingsHandler) settingsTenant(r *http.Request, scope RequestScope) uuid.UUID {
	if r.URL.Query().Get("scope") == "platform" && scope.Claims != nil && scope.Claims.IsPlatformOwner && h.svc.SystemTenant() != uuid.Nil {
		return h.svc.SystemTenant()
	}
	return scope.TenantID
}

// writeSettingsError maps payroll settings errors onto HTTP answers.
func writeSettingsError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, payrollsettings.ErrNotFound), ent.IsNotFound(err):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, payrollsettings.ErrPlatformReadOnly):
		writeError(w, http.StatusForbidden, "platform_default", err.Error())
	case errors.Is(err, payrollsettings.ErrAlreadyCustomised):
		writeError(w, http.StatusConflict, "already_customised", err.Error())
	default:
		writeError(w, http.StatusBadRequest, fallback, err.Error())
	}
}

func (h *PayrollSettingsHandler) GetComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	c, err := h.svc.Component(r.Context(), h.settingsTenant(r, scope), id)
	if err != nil {
		writeSettingsError(w, err, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, componentView(*c))
}

// componentActionBody is the body of the activation endpoint.
type componentActionBody struct {
	IsActive *bool `json:"is_active"`
}

// SetComponentActive switches a component on or off for the tenant (opt-in catalogue items,
// statutory toggles, or the tenant's own components).
func (h *PayrollSettingsHandler) SetComponentActive(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var b componentActionBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.IsActive == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "is_active is required")
		return
	}
	c, err := h.svc.SetComponentActive(r.Context(), h.settingsTenant(r, scope), id, *b.IsActive)
	if err != nil {
		writeSettingsError(w, err, "update_failed")
		return
	}
	writeJSON(w, http.StatusOK, componentView(*c))
}

// RevertComponent drops the tenant's choice for a platform component.
func (h *PayrollSettingsHandler) RevertComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	c, err := h.svc.RevertComponent(r.Context(), scope.TenantID, id)
	if err != nil {
		writeSettingsError(w, err, "revert_failed")
		return
	}
	writeJSON(w, http.StatusOK, componentView(*c))
}

// componentBody is the component form. A field that is not sent stays as it is, one that is sent empty
// is cleared.
type componentBody struct {
	// Code is the stable catalogue code (platform components; optional for tenant ones).
	Code        string  `json:"code"`
	Name        string  `json:"name"`
	Title       string  `json:"title"`
	Category    string  `json:"category"`
	Description *string `json:"description"`
	Mode        string  `json:"mode"`
	IsActive    *bool   `json:"is_active"`
	IsTaxable   *bool   `json:"is_taxable"`
	// TaxableStatus sets the tax treatment directly and wins over is_taxable: taxable, nontaxable,
	// gratuity (contract gratuity rule) or gratuity_pension (gratuity paid into a registered
	// pension scheme).
	TaxableStatus string `json:"taxable_status"`
	NonCash       *bool  `json:"non_cash"`
	Checkoff      *bool  `json:"checkoff"`
	// Calculation is how the amount is worked out: amount, percentage or units. The values of the
	// other ways are dropped.
	Calculation        string  `json:"calculation"`
	Amount             *string `json:"amount"`
	Percentage         *string `json:"percentage"`
	PercentOf          *string `json:"percent_of"`
	EmployerAmount     *string `json:"employer_amount"`
	EmployerPercentage *string `json:"employer_percentage"`
	RegistrationNo     *string `json:"registration_no"`
	UnitType           *string `json:"unit_type"`
	UnitRate           *string `json:"unit_rate"`
	Quantity           *string `json:"quantity"`
	EffectiveFrom      *string `json:"effective_from"`
	EffectiveTo        *string `json:"effective_to"`
	// AppliesTo is everyone (everybody on the payroll) or chosen (the people it is given to).
	AppliesTo *string `json:"applies_to"`
}

// over puts the sent fields over a component as it is now. The row itself is copied, never changed.
func (b componentBody) over(rc *payrollsettings.ResolvedComponent) error {
	row := *rc.Component
	rc.Component = &row
	if t := b.title(); t != "" {
		rc.Title = t
	}
	if b.Category != "" {
		row.Category = b.Category
	}
	if b.Mode != "" {
		row.Mode = b.Mode
	}
	for _, f := range []struct{ sent, dst *bool }{{b.IsActive, &rc.Active}, {b.NonCash, &row.NonCash}, {b.Checkoff, &row.Checkoff}} {
		if f.sent != nil {
			*f.dst = *f.sent
		}
	}
	for _, f := range []struct{ sent, dst *string }{{b.Description, &rc.Description}, {b.RegistrationNo, &rc.RegistrationNo},
		{b.PercentOf, &rc.PercentOf}, {b.UnitType, &rc.UnitType}, {b.AppliesTo, &rc.AppliesTo}} {
		if f.sent != nil {
			*f.dst = strings.TrimSpace(*f.sent)
		}
	}
	for _, f := range []struct {
		sent *string
		dst  *decimal.Decimal
		what string
	}{{b.Amount, &rc.Amount, "the amount"}, {b.Percentage, &rc.Percentage, "the percentage"}, {b.UnitRate, &rc.UnitRate, "the rate"},
		{b.Quantity, &rc.Quantity, "the quantity"}, {b.EmployerAmount, &rc.EmployerAmount, "the employer's amount"},
		{b.EmployerPercentage, &rc.EmployerPercentage, "the employer's percentage"}} {
		if f.sent == nil {
			continue
		}
		d, err := parseDecimalDefault(strings.TrimSpace(*f.sent))
		if err != nil {
			return fmt.Errorf("%s must be a number", f.what)
		}
		*f.dst = d
	}
	for _, f := range []struct {
		sent *string
		dst  **time.Time
		what string
	}{{b.EffectiveFrom, &rc.EffectiveFrom, "the start"}, {b.EffectiveTo, &rc.EffectiveTo, "the end"}} {
		if f.sent == nil {
			continue
		}
		d, err := parseMonth(*f.sent, f.what)
		if err != nil {
			return err
		}
		*f.dst = d
	}
	switch b.Calculation {
	case "":
	case calcAmount:
		rc.Percentage, rc.UnitRate, rc.Quantity, rc.UnitType = decimal.Zero, decimal.Zero, decimal.Zero, ""
	case calcPercentage:
		rc.Amount, rc.UnitRate, rc.Quantity, rc.UnitType = decimal.Zero, decimal.Zero, decimal.Zero, ""
	case calcUnits:
		rc.Amount, rc.Percentage = decimal.Zero, decimal.Zero
	default:
		return errors.New("calculation must be amount, percentage or units")
	}
	if b.TaxableStatus != "" && !validTaxableStatuses[b.TaxableStatus] {
		return errors.New("taxable_status must be taxable, nontaxable, gratuity or gratuity_pension")
	}
	if st, ok := b.taxableStatus(rc.TaxableStatus); ok {
		rc.TaxableStatus = st
	}
	return nil
}

func (b componentBody) title() string {
	if b.Name != "" {
		return b.Name
	}
	return b.Title
}

// validTaxableStatuses are the tax treatments a component can carry.
var validTaxableStatuses = map[string]bool{"taxable": true, "nontaxable": true, "gratuity": true, "gratuity_pension": true}

// taxableStatus is the treatment the body asks for: taxable_status when sent, else is_taxable. A
// plain "taxable" from is_taxable keeps a gratuity rule already on the component, so a form that
// only knows taxable or not never drops it. ok is false when the body asks for no change.
func (b componentBody) taxableStatus(current string) (string, bool) {
	if b.TaxableStatus != "" {
		return b.TaxableStatus, true
	}
	if b.IsTaxable == nil {
		return "", false
	}
	if !*b.IsTaxable {
		return "nontaxable", true
	}
	if current == "gratuity" || current == "gratuity_pension" {
		return current, true
	}
	return "taxable", true
}

func (h *PayrollSettingsHandler) CreateComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b componentBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	tenant := h.settingsTenant(r, scope)
	rc := payrollsettings.ResolvedComponent{Component: &ent.PayrollComponent{TenantID: tenant, Checkoff: true}, Code: strings.TrimSpace(b.Code), Active: true}
	if err := b.over(&rc); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	switch rc.Component.Category {
	case payrollsettings.CategoryEarnings, payrollsettings.CategoryDeductions, payrollsettings.CategoryBenefits:
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "choose whether it is an earning, a deduction or a benefit")
		return
	}
	saved, err := h.svc.SaveComponent(r.Context(), tenant, rc)
	if err != nil {
		writeSettingsError(w, err, "create_failed")
		return
	}
	writeJSON(w, http.StatusCreated, componentView(*saved))
}

// editsForEveryone reports whether the platform owner's edit of a platform row is meant for every
// company. Inside a client's company they change that company's own values, like anybody else there.
func editsForEveryone(scope RequestScope) bool {
	if scope.Claims == nil || !scope.Claims.IsPlatformOwner {
		return false
	}
	own, err := scope.Claims.TenantUUID()
	return err == nil && own != nil && *own == scope.TenantID
}

func (h *PayrollSettingsHandler) UpdateComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	tenant := h.settingsTenant(r, scope)
	resolved, err := h.svc.Component(r.Context(), tenant, id)
	if err != nil {
		writeSettingsError(w, err, "internal_error")
		return
	}
	var b componentBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if owner := resolved.Component.TenantID; owner != tenant && editsForEveryone(scope) && h.svc.IsPlatformTenant(owner) {
		// The platform owner edits the platform component itself: the change reaches every
		// tenant that has not set its own values (same rule as platform formulas). The form's
		// on/off reflects the owner's own organisation, so it never retires the platform row.
		tenant, b.IsActive, b.AppliesTo = owner, nil, nil
		if resolved, err = h.svc.Component(r.Context(), tenant, id); err != nil {
			writeSettingsError(w, err, "internal_error")
			return
		}
	}
	if resolved.Component.TenantID != tenant && b.TaxableStatus == "" {
		b.IsTaxable = nil // the tax treatment of a platform item changes by taxable_status only
	}
	if err := b.over(resolved); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	saved, err := h.svc.SaveComponent(r.Context(), tenant, *resolved)
	if err != nil {
		writeSettingsError(w, err, "update_failed")
		return
	}
	writeJSON(w, http.StatusOK, componentView(*saved))
}

func (h *PayrollSettingsHandler) DeleteComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	tenant := h.settingsTenant(r, scope)
	c, err := h.svc.Component(r.Context(), tenant, id)
	if err != nil {
		writeSettingsError(w, err, "internal_error")
		return
	}
	if c.Component.TenantID != tenant {
		writeError(w, http.StatusForbidden, "platform_default",
			"this is a platform default: switch it off or revert your changes instead of deleting it")
		return
	}
	if c.Statutory && h.svc.IsPlatformTenant(tenant) {
		writeError(w, http.StatusConflict, "statutory_component", "statutory platform components cannot be deleted")
		return
	}
	if used, uerr := h.orm.EmployeeBenefit.Query().Where(employeebenefit.ComponentID(id)).Exist(r.Context()); uerr != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to check component use")
		return
	} else if used {
		writeError(w, http.StatusConflict, "component_in_use", "employees have benefits on this component; switch it off instead of deleting it")
		return
	}
	n, err := h.orm.PayrollComponent.Delete().
		Where(payrollcomponent.ID(id), payrollcomponent.TenantID(tenant)).Exec(r.Context())
	if err != nil || n == 0 {
		writeError(w, http.StatusNotFound, "not_found", "component not found")
		return
	}
	if err := h.svc.ForgetOwnComponent(r.Context(), tenant, id); err != nil {
		h.log.Warn("forget deleted component", zap.Error(err))
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Formulas (read via the settings service) ----

// formulaView serialises a resolved formula row with where it comes from: source platform rows
// are inherited (read-only for the tenant, "Customise" makes the tenant's own copy), source
// tenant rows are the tenant's own versions (overrides_id names the platform row they replace).
func formulaView(rf payrollsettings.ResolvedFormula) map[string]any {
	f := rf.Formula
	v := map[string]any{
		"id":         f.ID,
		"name":       f.Title,
		"title":      f.Title,
		"type":       f.Type,
		"category":   f.Category,
		"is_current": f.IsCurrent,
		"version":    f.Version,
		"source":     rf.Source,
		"created_at": f.CreatedAt.Format(time.RFC3339),
	}
	if rf.OverridesID != nil {
		v["overrides_id"] = *rf.OverridesID
	}
	if f.EffectiveFrom != nil {
		v["effective_date"] = f.EffectiveFrom.Format("2006-01-02")
		v["effective_from"] = f.EffectiveFrom.Format("2006-01-02")
	}
	if f.EffectiveTo != nil {
		v["effective_to"] = f.EffectiveTo.Format("2006-01-02")
	}
	if f.RegulatorySource != nil {
		v["regulatory_source"] = *f.RegulatorySource
	}
	return v
}

// ListFormulas lists the tenant's own formulas plus every platform formula it has not customised,
// so a tenant with no rows of its own still sees the full inherited statutory set.
func (h *PayrollSettingsHandler) ListFormulas(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	rows, err := h.svc.ListFormulas(r.Context(), h.settingsTenant(r, scope))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list formulas")
		return
	}
	want := r.URL.Query().Get("type")
	out := make([]map[string]any, 0, len(rows))
	for _, f := range rows {
		if want != "" && f.Formula.Type != want {
			continue
		}
		out = append(out, formulaView(f))
	}
	writePagedSlice(w, out, pagination.Parse(r))
}

// reliefView serialises one resolved relief.
func reliefView(rr payrollsettings.ResolvedRelief) map[string]any {
	v := map[string]any{
		"id":            rr.ID,
		"key":           rr.Key,
		"relief_type":   rr.Key,
		"type":          rr.Type,
		"title":         rr.Title,
		"is_active":     rr.IsActive,
		"statutory":     rr.Statutory,
		"source":        rr.Source,
		"actual_amount": rr.ActualAmount,
		"amount":        rr.FixedLimit.StringFixed(2),
		"fixed_limit":   rr.FixedLimit.StringFixed(2),
		"percentage":    rr.Percentage.StringFixed(2),
		"percent_of":    rr.PercentOf,
	}
	if rr.PlatformID != nil {
		v["platform_id"] = *rr.PlatformID
	}
	return v
}

// ListReliefs lists the tenant's resolved KRA reliefs (platform reliefs with its choices applied).
// ListLevyBases returns, per earning, which levies it counts for: the tenant's own dated rules
// and the platform's (?scope=platform for the platform owner editing the platform rules). An
// earning without a rule follows its tax treatment (taxable: every levy; basic: pensionable).
func (h *PayrollSettingsHandler) ListLevyBases(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	tenant := h.settingsTenant(r, scope)
	own, err := h.svc.LevyBases(r.Context(), tenant)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read levy bases")
		return
	}
	platform := payrollsettings.LevyBases{}
	if tenant != h.svc.SystemTenant() {
		if platform, err = h.svc.LevyBases(r.Context(), h.svc.SystemTenant()); err != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to read levy bases")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"own": own, "platform": platform})
}

// SetLevyRule sets an earning's levies from a month: {"from": "2026-12", "flags": {"paye": true,
// "nssf": false, "shif": true, "housing_levy": true, "pensionable": false}}. Earlier months keep
// their rules, so payroll already run is unchanged.
func (h *PayrollSettingsHandler) SetLevyRule(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var rule payrollsettings.LevyRule
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	bases, err := h.svc.SetLevyRule(r.Context(), h.settingsTenant(r, scope), chi.URLParam(r, "code"), rule)
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"own": bases})
}

// CancelLevyRule removes an earning's levy rule that starts in a later month ({from} like
// 2027-01). A rule already in force is history and cannot be removed.
func (h *PayrollSettingsHandler) CancelLevyRule(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	tenant := h.settingsTenant(r, scope)
	code, from := chi.URLParam(r, "code"), chi.URLParam(r, "from")
	bases, err := h.svc.CancelLevyRule(r.Context(), tenant, code, from)
	if err != nil {
		writeError(w, http.StatusBadRequest, "cancel_failed", err.Error())
		return
	}
	h.log.Info("audit: levy rule cancelled", zap.String("tenant_id", tenant.String()), zap.String("code", code),
		zap.String("from", from), zap.String("by", scope.UserID.String()))
	writeJSON(w, http.StatusOK, map[string]any{"own": bases})
}

// GetDeductionLimits returns the Employment Act s.19 deduction limits: the tenant's own values
// ("own", fields left out inherit), the platform's ("platform") and those in force ("effective").
func (h *PayrollSettingsHandler) GetDeductionLimits(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	tenant := h.settingsTenant(r, scope)
	own, err := h.svc.DeductionLimitsDocFor(r.Context(), tenant)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read deduction limits")
		return
	}
	platform := payrollsettings.DeductionLimitsDoc{}
	if tenant != h.svc.SystemTenant() {
		if platform, err = h.svc.DeductionLimitsDocFor(r.Context(), h.svc.SystemTenant()); err != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to read deduction limits")
			return
		}
	}
	eff, err := h.svc.DeductionLimitsFor(r.Context(), tenant)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read deduction limits")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"own": own, "platform": platform, "effective": eff})
}

// SetDeductionLimits replaces the tenant's own deduction limits: {"max_share": "2/3",
// "loan_share": "0.5", "by_law": ["helb", "court_order"]}. A field left out inherits.
func (h *PayrollSettingsHandler) SetDeductionLimits(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var doc payrollsettings.DeductionLimitsDoc
	if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	tenant := h.settingsTenant(r, scope)
	saved, err := h.svc.SetDeductionLimits(r.Context(), tenant, doc)
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	h.log.Info("audit: deduction limits set", zap.String("tenant_id", tenant.String()), zap.String("by", scope.UserID.String()))
	eff, err := h.svc.DeductionLimitsFor(r.Context(), tenant)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read deduction limits")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"own": saved, "effective": eff})
}

func (h *PayrollSettingsHandler) ListReliefs(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	rows, err := h.svc.ResolveReliefs(r.Context(), h.settingsTenant(r, scope))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list reliefs")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, rr := range rows {
		out = append(out, reliefView(rr))
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out, "count": len(out)})
}

// ReliefStatus reports whether a relief is active for the tenant. relief_type accepts the UI codes
// (personal_relief, insurance_relief, housing_relief, ...) or a relief title.
func (h *PayrollSettingsHandler) ReliefStatus(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	rtype := r.URL.Query().Get("relief_type")
	rr, err := h.svc.Relief(r.Context(), h.settingsTenant(r, scope), rtype)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch relief")
		return
	}
	if rr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"relief_type": rtype, "is_active": false})
		return
	}
	writeJSON(w, http.StatusOK, reliefView(*rr))
}

type formulaMgmtBody struct {
	Operation     string `json:"operation"`
	ReliefType    string `json:"relief_type"`
	IsActive      bool   `json:"is_active"`
	EffectiveDate string `json:"effective_date"`
}

// FormulaManagement handles relief choices: operation=update_relief switches a relief on or off
// (a small activation record over the platform relief), operation=revert_relief drops the
// tenant's choice so the platform relief applies again.
func (h *PayrollSettingsHandler) FormulaManagement(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b formulaMgmtBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	tenant := h.settingsTenant(r, scope)
	var (
		rr  *payrollsettings.ResolvedRelief
		err error
	)
	switch b.Operation {
	case "update_relief":
		rr, err = h.svc.SetReliefActive(r.Context(), tenant, b.ReliefType, b.IsActive)
	case "revert_relief":
		rr, err = h.svc.RevertRelief(r.Context(), tenant, b.ReliefType)
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported operation")
		return
	}
	if err != nil {
		writeSettingsError(w, err, "update_failed")
		return
	}
	if rr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"relief_type": b.ReliefType, "is_active": false})
		return
	}
	writeJSON(w, http.StatusOK, reliefView(*rr))
}

// SyncTreasuryRates pulls treasury's approved statutory rates and applies newer changes to the
// platform formulas. Platform owner only.
func (h *PayrollSettingsHandler) SyncTreasuryRates(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if scope.Claims == nil || !scope.Claims.IsPlatformOwner {
		writeError(w, http.StatusForbidden, "forbidden", "only the platform owner can sync platform rates")
		return
	}
	if h.rates == nil {
		writeError(w, http.StatusServiceUnavailable, "treasury_unavailable", "treasury is not configured")
		return
	}
	rates, err := h.rates(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "treasury_unavailable", err.Error())
		return
	}
	res, err := h.svc.SyncTreasuryRates(r.Context(), rates)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "sync_failed", err.Error())
		return
	}
	out := make([]map[string]any, 0, len(res))
	for _, x := range res {
		out = append(out, map[string]any{
			"type": x.Type, "category": x.Category, "action": x.Action,
			"effective_from": x.EffectiveFrom.Format("2006-01-02"),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

// ---- General HR settings (per-tenant singleton) ----

func generalHRView(g *ent.GeneralHRSettings) map[string]any {
	return map[string]any{
		"id":                        g.ID,
		"overtime_normal_days":      g.OvertimeNormalDays.String(),
		"overtime_non_working_days": g.OvertimeNonWorkingDays.String(),
		"overtime_holidays":         g.OvertimeHolidays.String(),
		"partial_months":            g.PartialMonths,
		"round_off_currency":        g.RoundOffCurrency,
		"round_off_amount":          g.RoundOffAmount.StringFixed(2),
		"allow_backwards_payroll":   g.AllowBackwardsPayroll,
		"paye_enabled":              g.PayeEnabled,
		"nssf_enabled":              g.NssfEnabled,
		"shif_enabled":              g.ShifEnabled,
		"housing_levy_enabled":      g.HousingLevyEnabled,
		"nita_enabled":              g.NitaEnabled,
		"updated_at":                g.UpdatedAt.Format(time.RFC3339),
	}
}

func (h *PayrollSettingsHandler) GetGeneralHR(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	g, err := h.orm.GeneralHRSettings.Query().
		Where(generalhrsettings.TenantID(scope.TenantID)).Only(r.Context())
	if ent.IsNotFound(err) {
		// No row yet — return the effective defaults (statutory toggles ON) so the UI renders
		// the true behaviour instead of an empty envelope (which read as "everything off").
		// No id: the first save creates the row.
		writeJSON(w, http.StatusOK, map[string]any{
			"paye_enabled":         true,
			"nssf_enabled":         true,
			"shif_enabled":         true,
			"housing_levy_enabled": true,
			"nita_enabled":         true,
			"partial_months":       finalpay.PartMonthCalendar,
		})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch settings")
		return
	}
	writeJSON(w, http.StatusOK, generalHRView(g))
}

type generalHRBody struct {
	PartialMonths         string `json:"partial_months"`
	RoundOffCurrency      string `json:"round_off_currency"`
	RoundOffAmount        string `json:"round_off_amount"`
	AllowBackwardsPayroll *bool  `json:"allow_backwards_payroll"`
	OvertimeNormalDays    string `json:"overtime_normal_days"`
	OvertimeNonWorking    string `json:"overtime_non_working_days"`
	OvertimeHolidays      string `json:"overtime_holidays"`
	PayeEnabled           *bool  `json:"paye_enabled"`
	NssfEnabled           *bool  `json:"nssf_enabled"`
	ShifEnabled           *bool  `json:"shif_enabled"`
	HousingLevyEnabled    *bool  `json:"housing_levy_enabled"`
	NitaEnabled           *bool  `json:"nita_enabled"`
}

func (h *PayrollSettingsHandler) UpsertGeneralHR(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b generalHRBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if b.PartialMonths != "" && !finalpay.ValidPartMonth(b.PartialMonths) {
		writeError(w, http.StatusBadRequest, "bad_request", "partial_months must be prorate_calendar, prorate_working_days or no_proration")
		return
	}
	existing, err := h.orm.GeneralHRSettings.Query().
		Where(generalhrsettings.TenantID(scope.TenantID)).Only(r.Context())
	if ent.IsNotFound(err) {
		c := h.orm.GeneralHRSettings.Create().SetTenantID(scope.TenantID)
		if b.PartialMonths != "" {
			c = c.SetPartialMonths(b.PartialMonths)
		}
		if b.RoundOffCurrency != "" {
			c = c.SetRoundOffCurrency(b.RoundOffCurrency)
		}
		if d, e := parseDecimalDefault(b.RoundOffAmount); e == nil {
			c = c.SetRoundOffAmount(d)
		}
		if d, e := parseDecimalDefault(b.OvertimeNormalDays); e == nil {
			c = c.SetOvertimeNormalDays(d)
		}
		if d, e := parseDecimalDefault(b.OvertimeNonWorking); e == nil {
			c = c.SetOvertimeNonWorkingDays(d)
		}
		if d, e := parseDecimalDefault(b.OvertimeHolidays); e == nil {
			c = c.SetOvertimeHolidays(d)
		}
		if b.AllowBackwardsPayroll != nil {
			c = c.SetAllowBackwardsPayroll(*b.AllowBackwardsPayroll)
		}
		if b.PayeEnabled != nil {
			c = c.SetPayeEnabled(*b.PayeEnabled)
		}
		if b.NssfEnabled != nil {
			c = c.SetNssfEnabled(*b.NssfEnabled)
		}
		if b.ShifEnabled != nil {
			c = c.SetShifEnabled(*b.ShifEnabled)
		}
		if b.HousingLevyEnabled != nil {
			c = c.SetHousingLevyEnabled(*b.HousingLevyEnabled)
		}
		if b.NitaEnabled != nil {
			c = c.SetNitaEnabled(*b.NitaEnabled)
		}
		row, cerr := c.Save(r.Context())
		if cerr != nil {
			writeError(w, http.StatusBadRequest, "create_failed", cerr.Error())
			return
		}
		writeJSON(w, http.StatusOK, generalHRView(row))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch settings")
		return
	}
	u := existing.Update()
	if b.PartialMonths != "" {
		u = u.SetPartialMonths(b.PartialMonths)
	}
	if b.RoundOffCurrency != "" {
		u = u.SetRoundOffCurrency(b.RoundOffCurrency)
	}
	if b.RoundOffAmount != "" {
		if d, e := decimal.NewFromString(b.RoundOffAmount); e == nil {
			u = u.SetRoundOffAmount(d)
		}
	}
	if b.OvertimeNormalDays != "" {
		if d, e := decimal.NewFromString(b.OvertimeNormalDays); e == nil {
			u = u.SetOvertimeNormalDays(d)
		}
	}
	if b.OvertimeNonWorking != "" {
		if d, e := decimal.NewFromString(b.OvertimeNonWorking); e == nil {
			u = u.SetOvertimeNonWorkingDays(d)
		}
	}
	if b.OvertimeHolidays != "" {
		if d, e := decimal.NewFromString(b.OvertimeHolidays); e == nil {
			u = u.SetOvertimeHolidays(d)
		}
	}
	if b.AllowBackwardsPayroll != nil {
		u = u.SetAllowBackwardsPayroll(*b.AllowBackwardsPayroll)
	}
	if b.PayeEnabled != nil {
		u = u.SetPayeEnabled(*b.PayeEnabled)
	}
	if b.NssfEnabled != nil {
		u = u.SetNssfEnabled(*b.NssfEnabled)
	}
	if b.ShifEnabled != nil {
		u = u.SetShifEnabled(*b.ShifEnabled)
	}
	if b.HousingLevyEnabled != nil {
		u = u.SetHousingLevyEnabled(*b.HousingLevyEnabled)
	}
	if b.NitaEnabled != nil {
		u = u.SetNitaEnabled(*b.NitaEnabled)
	}
	row, err := u.Save(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, generalHRView(row))
}
