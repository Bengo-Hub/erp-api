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
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeeloan"
	"github.com/Bengo-Hub/erp-api/internal/ent/loantype"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/ent/recoveryline"
	"github.com/Bengo-Hub/erp-api/internal/modules/loans"
)

// ---- Employee loans ----

// loanUse says how far payroll is with a loan.
type loanUse struct {
	Recovered bool // a posted payroll took an installment
	OnDraft   bool // a payslip that is not posted yet has an installment
}

func (h *PayrollSettingsHandler) loanUses(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]loanUse, error) {
	out := map[uuid.UUID]loanUse{}
	if len(ids) == 0 {
		return out, nil
	}
	lines, err := h.orm.RecoveryLine.Query().Where(recoveryline.TenantID(tenantID),
		recoveryline.RecoverableTypeEQ(recoveryline.RecoverableTypeLoan), recoveryline.RecoverableIDIn(ids...)).
		Select(recoveryline.FieldID, recoveryline.FieldRecoverableID, recoveryline.FieldPayslipID, recoveryline.FieldApplied).All(ctx)
	if err != nil {
		return nil, err
	}
	drafts := map[uuid.UUID][]uuid.UUID{} // payslip -> loans
	slips := []uuid.UUID{}
	for _, l := range lines {
		if l.Applied {
			u := out[l.RecoverableID]
			u.Recovered = true
			out[l.RecoverableID] = u
			continue
		}
		if len(drafts[l.PayslipID]) == 0 {
			slips = append(slips, l.PayslipID)
		}
		drafts[l.PayslipID] = append(drafts[l.PayslipID], l.RecoverableID)
	}
	if len(slips) == 0 {
		return out, nil
	}
	// A deleted payslip keeps its lines, but it recovers nothing.
	open, err := h.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.IDIn(slips...), payslip.DeleteStatus(false)).IDs(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range open {
		for _, loan := range drafts[id] {
			u := out[loan]
			u.OnDraft = true
			out[loan] = u
		}
	}
	return out, nil
}

// loanViews serialises loans with their figures, the name of their type and how far payroll is.
func (h *PayrollSettingsHandler) loanViews(ctx context.Context, tenantID uuid.UUID, rows ...*ent.EmployeeLoan) ([]map[string]any, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	typeIDs := []uuid.UUID{}
	for _, l := range rows {
		ids = append(ids, l.ID)
		if l.LoanTypeID != nil {
			typeIDs = append(typeIDs, *l.LoanTypeID)
		}
	}
	uses, err := h.loanUses(ctx, tenantID, ids...)
	if err != nil {
		return nil, err
	}
	titles := map[uuid.UUID]string{}
	if len(typeIDs) > 0 {
		types, err := h.orm.LoanType.Query().Where(loantype.TenantID(tenantID), loantype.IDIn(typeIDs...)).
			Select(loantype.FieldID, loantype.FieldTitle).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, t := range types {
			titles[t.ID] = t.Title
		}
	}
	out := make([]map[string]any, 0, len(rows))
	for _, l := range rows {
		v := loanView(l, uses[l.ID])
		if l.LoanTypeID != nil {
			v["loan_type"] = titles[*l.LoanTypeID]
		}
		out = append(out, v)
	}
	return out, nil
}

func loanView(l *ent.EmployeeLoan, use loanUse) map[string]any {
	b := loans.Of(l)
	v := map[string]any{
		"id":                  l.ID,
		"employee":            l.EmployeeID,
		"employee_id":         l.EmployeeID,
		"principal_amount":    l.PrincipalAmount.StringFixed(2),
		"amount_repaid":       l.AmountRepaid.StringFixed(2),
		"interest_paid":       l.InterestPaid.StringFixed(2),
		"total_repaid":        l.AmountRepaid.Add(l.InterestPaid).StringFixed(2),
		"monthly_installment": l.MonthlyInstallment.StringFixed(2),
		"interest_rate":       l.InterestRate.String(),
		"interest_method":     b.Method,
		"interest_period":     b.Period,
		"no_of_installments":  b.Installments,
		// installments is how many payments the loan takes, which differs from the agreed number when HR
		// chose another monthly installment.
		"installments":      b.Installments,
		"installments_paid": l.NoOfInstallmentsPaid,
		"fringe_benefit":    l.FringeBenefit,
		"is_active":         l.IsActive,
		"balance":           b.Owed().StringFixed(2),
		"status":            loanStatus(l, b),
		// locked: payroll recovered from it, so the amount, the terms and the employee stay.
		"locked":     use.Recovered,
		"on_payslip": use.OnDraft,
		"created_at": l.CreatedAt.Format(time.RFC3339),
	}
	if p, err := b.Terms.PlanWith(l.MonthlyInstallment); err == nil {
		v["installments"] = len(p.Rows)
		v["formula"] = p.Formula
		v["total_interest"] = p.TotalInterest.StringFixed(2)
		v["total_to_repay"] = p.TotalToRepay.StringFixed(2)
		std, serr := b.Terms.Plan()
		v["own_installment"] = serr == nil && !std.Installment.Equal(p.Installment)
	}
	if l.LoanTypeID != nil {
		v["loan_type_id"] = *l.LoanTypeID
	}
	if l.StartDate != nil {
		v["start_date"] = l.StartDate.Format("2006-01-02")
	}
	if l.EndDate != nil {
		v["end_date"] = l.EndDate.Format("2006-01-02")
	}
	return v
}

func loanStatus(l *ent.EmployeeLoan, b loans.Balance) string {
	switch {
	case b.Cleared():
		return "cleared"
	case !l.IsActive:
		return "stopped"
	}
	return "recovering"
}

// writeLoan answers with one loan.
func (h *PayrollSettingsHandler) writeLoan(w http.ResponseWriter, r *http.Request, status int, l *ent.EmployeeLoan) {
	out, err := h.loanViews(r.Context(), l.TenantID, l)
	if err != nil {
		h.log.Error("read loan", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read the loan")
		return
	}
	writeJSON(w, status, out[0])
}

func (h *PayrollSettingsHandler) ListLoans(w http.ResponseWriter, r *http.Request) {
	scope, f, ok := payrollList(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	q := h.orm.EmployeeLoan.Query().
		Where(employeeloan.TenantID(scope.TenantID), f.People.On(scope.TenantID, employeeloan.FieldEmployeeID))
	total, err := q.Clone().Count(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list loans")
		return
	}
	rows, err := q.Order(ent.Desc(employeeloan.FieldCreatedAt), ent.Asc(employeeloan.FieldID)).
		Limit(p.Limit).Offset(p.Offset).All(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list loans")
		return
	}
	out, err := h.loanViews(r.Context(), scope.TenantID, rows...)
	if err != nil {
		h.log.Error("list loans", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list loans")
		return
	}
	writePaginated(w, out, total, p)
}

// loanFromRequest loads the loan of the path.
func (h *PayrollSettingsHandler) loanFromRequest(w http.ResponseWriter, r *http.Request, perm string) (*ent.EmployeeLoan, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, perm) {
		return nil, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return nil, false
	}
	l, err := h.orm.EmployeeLoan.Query().Where(employeeloan.ID(id), employeeloan.TenantID(scope.TenantID)).Only(r.Context())
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "loan not found")
		return nil, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch loan")
		return nil, false
	}
	return l, true
}

func (h *PayrollSettingsHandler) GetLoan(w http.ResponseWriter, r *http.Request) {
	if l, ok := h.loanFromRequest(w, r, permPayrollView); ok {
		h.writeLoan(w, r, http.StatusOK, l)
	}
}

// loanBody is the loan form. A field that is not sent stays as it is.
type loanBody struct {
	Employee        string  `json:"employee"`
	EmployeeID      string  `json:"employee_id"`
	LoanTypeID      *string `json:"loan_type_id"`
	PrincipalAmount *string `json:"principal_amount"`
	// Installments is the agreed number of monthly payments. MonthlyInstallment is only for an amount
	// HR chose; empty takes the one worked out from the terms.
	Installments       *int    `json:"no_of_installments"`
	MonthlyInstallment *string `json:"monthly_installment"`
	InterestRate       *string `json:"interest_rate"`
	InterestMethod     *string `json:"interest_method"`
	InterestPeriod     *string `json:"interest_period"`
	FringeBenefit      *bool   `json:"fringe_benefit"`
	StartDate          *string `json:"start_date"`
	EndDate            *string `json:"end_date"`
	IsActive           *bool   `json:"is_active"`
}

// onlySwitches reports whether the body does nothing but stop or start the recovery.
func (b loanBody) onlySwitches() bool {
	b.IsActive = nil
	return b == loanBody{}
}

// loanDraft is a loan as it should become.
type loanDraft struct {
	employeeID  uuid.UUID
	loanTypeID  *uuid.UUID
	terms       loans.Terms
	installment decimal.Decimal // chosen by HR; zero takes the plan's
	fringe      bool
	start, end  *time.Time
	active      bool
}

func draftOf(l *ent.EmployeeLoan) loanDraft {
	b := loans.Of(l)
	return loanDraft{employeeID: l.EmployeeID, loanTypeID: l.LoanTypeID, terms: b.Terms, installment: l.MonthlyInstallment,
		fringe: l.FringeBenefit, start: l.StartDate, end: l.EndDate, active: l.IsActive}
}

// startWith takes over the usual terms of a loan type.
func (d *loanDraft) startWith(t *ent.LoanType) {
	d.loanTypeID, d.fringe = &t.ID, t.FringeBenefit
	d.terms.Rate, d.terms.Method, d.terms.Period, d.terms.Installments = t.InterestRate, t.InterestMethod, t.InterestPeriod, t.Installments
}

// loanDay reads a date field; empty clears it.
func loanDay(s, what string) (*time.Time, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	t, err := parseDate(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("%s is not a date", what)
	}
	return &t, nil
}

// take puts the sent fields over the loan.
func (d *loanDraft) take(b loanBody) error {
	raw := b.EmployeeID
	if raw == "" {
		raw = b.Employee
	}
	if raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return errors.New("the employee is not valid")
		}
		d.employeeID = id
	}
	before := d.terms.Normalise()
	number := func(s *string, dst *decimal.Decimal, what string) error {
		if s == nil {
			return nil
		}
		v := decimal.Zero
		if t := strings.TrimSpace(*s); t != "" {
			var err error
			if v, err = decimal.NewFromString(t); err != nil || v.IsNegative() {
				return fmt.Errorf("%s must be a number, zero or more", what)
			}
		}
		*dst = v
		return nil
	}
	if err := number(b.PrincipalAmount, &d.terms.Principal, "the loan amount"); err != nil {
		return err
	}
	if err := number(b.InterestRate, &d.terms.Rate, "the interest rate"); err != nil {
		return err
	}
	if b.InterestMethod != nil {
		d.terms.Method = *b.InterestMethod
		if m := strings.TrimSpace(*b.InterestMethod); m == "" || strings.EqualFold(m, loans.MethodNone) {
			d.terms.Rate = decimal.Zero
		}
	}
	if b.InterestPeriod != nil {
		d.terms.Period = *b.InterestPeriod
	}
	if b.Installments != nil {
		d.terms.Installments = *b.Installments
	}
	if b.MonthlyInstallment != nil {
		if err := number(b.MonthlyInstallment, &d.installment, "the monthly installment"); err != nil {
			return err
		}
	} else if !sameTerms(before, d.terms.Normalise()) {
		d.installment = decimal.Zero // other terms, so the installment is worked out again
	}
	if b.FringeBenefit != nil {
		d.fringe = *b.FringeBenefit
	}
	var err error
	if b.StartDate != nil {
		if d.start, err = loanDay(*b.StartDate, "the start date"); err != nil {
			return err
		}
	}
	if b.EndDate != nil {
		if d.end, err = loanDay(*b.EndDate, "the end date"); err != nil {
			return err
		}
	}
	if b.IsActive != nil {
		d.active = *b.IsActive
	}
	return nil
}

func sameTerms(a, b loans.Terms) bool {
	return a.Principal.Equal(b.Principal) && a.Rate.Equal(b.Rate) && a.Method == b.Method && a.Period == b.Period && a.Installments == b.Installments
}

// plan refuses a loan with something missing and works out its repayment.
func (d *loanDraft) plan() (loans.Plan, error) {
	switch {
	case d.employeeID == uuid.Nil:
		return loans.Plan{}, errors.New("choose the employee")
	case d.loanTypeID == nil:
		return loans.Plan{}, errors.New("choose the loan type")
	case !d.terms.Principal.IsPositive():
		return loans.Plan{}, errors.New("enter the loan amount")
	case d.start == nil:
		return loans.Plan{}, errors.New("enter the date from which the loan is recovered")
	case d.end != nil && d.end.Before(*d.start):
		return loans.Plan{}, errors.New("the end date is before the start date")
	}
	if d.terms.Installments <= 0 {
		if !d.installment.IsPositive() {
			return loans.Plan{}, errors.New("enter the number of monthly installments")
		}
		d.terms.Installments = int(d.terms.Principal.Div(d.installment).Ceil().IntPart())
	}
	d.terms = d.terms.Normalise()
	return d.terms.PlanWith(d.installment)
}

// loanTypeOf finds one of the company's loan types. A new loan needs one that is switched on.
func (h *PayrollSettingsHandler) loanTypeOf(ctx context.Context, tenantID uuid.UUID, raw string, current *uuid.UUID) (*ent.LoanType, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("choose the loan type")
	}
	t, err := h.orm.LoanType.Query().Where(loantype.ID(id), loantype.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, errors.New("loan type not found")
	}
	if !t.IsActive && (current == nil || *current != t.ID) {
		return nil, fmt.Errorf("the loan type %s is switched off", t.Title)
	}
	return t, nil
}

func (h *PayrollSettingsHandler) hasEmployee(ctx context.Context, tenantID, id uuid.UUID) bool {
	ok, err := h.orm.Employee.Query().Where(employee.ID(id), employee.TenantID(tenantID)).Exist(ctx)
	return err == nil && ok
}

func (h *PayrollSettingsHandler) CreateLoan(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	var b loanBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	d := loanDraft{active: true, fringe: true}
	if b.LoanTypeID != nil && *b.LoanTypeID != "" {
		t, err := h.loanTypeOf(r.Context(), scope.TenantID, *b.LoanTypeID, nil)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		d.startWith(t)
	}
	if err := d.take(b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := d.plan()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if !h.hasEmployee(r.Context(), scope.TenantID, d.employeeID) {
		writeError(w, http.StatusBadRequest, "bad_request", "employee not found")
		return
	}
	row, err := h.orm.EmployeeLoan.Create().SetTenantID(scope.TenantID).SetEmployeeID(d.employeeID).
		SetNillableLoanTypeID(d.loanTypeID).SetPrincipalAmount(d.terms.Principal).SetMonthlyInstallment(p.Installment).
		SetInterestRate(d.terms.Rate).SetInterestFormula(d.terms.Method).SetInterestPeriod(d.terms.Period).
		SetTotalInterest(p.TotalInterest).SetInstallments(d.terms.Installments).SetFringeBenefit(d.fringe).
		SetIsActive(d.active).SetNillableStartDate(d.start).SetNillableEndDate(d.end).Save(r.Context())
	if err != nil {
		h.log.Error("create loan", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to save the loan")
		return
	}
	h.writeLoan(w, r, http.StatusCreated, row)
}

// UpdateLoan corrects a loan. Until payroll has recovered from it everything can change, the employee
// included. Afterwards the amount, the terms and the employee stay, because the books already carry
// them; the installment, the loan type and stopping or starting the recovery stay open.
func (h *PayrollSettingsHandler) UpdateLoan(w http.ResponseWriter, r *http.Request) {
	l, ok := h.loanFromRequest(w, r, permPayrollManage)
	if !ok {
		return
	}
	var b loanBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if b.onlySwitches() {
		if b.IsActive != nil {
			row, err := l.Update().SetIsActive(*b.IsActive).Save(r.Context())
			if err != nil {
				h.log.Error("switch loan", zap.Error(err))
				writeError(w, http.StatusInternalServerError, "internal_error", "failed to save the loan")
				return
			}
			l = row
		}
		h.writeLoan(w, r, http.StatusOK, l)
		return
	}
	was := draftOf(l)
	d := was
	if b.LoanTypeID != nil {
		t, err := h.loanTypeOf(r.Context(), l.TenantID, *b.LoanTypeID, l.LoanTypeID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		d.loanTypeID = &t.ID
	}
	if err := d.take(b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := d.plan()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	uses, err := h.loanUses(r.Context(), l.TenantID, l.ID)
	if err != nil {
		h.log.Error("loan recoveries", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to check loan recoveries")
		return
	}
	moved := d.employeeID != was.employeeID
	switch use := uses[l.ID]; {
	case use.Recovered && (moved || !sameTerms(was.terms.Normalise(), d.terms) || !sameDay(was.start, d.start)):
		writeError(w, http.StatusConflict, "loan_locked", "payroll has already recovered from this loan, so its employee, amount, interest, months and start date stay. You can change the monthly installment and the loan type, or stop the loan and issue a new one for what is left")
		return
	case use.OnDraft && moved:
		writeError(w, http.StatusConflict, "loan_on_payslip", "this loan is on a payslip that is not approved yet. Stop the loan and process that payroll again, then give it to the right employee")
		return
	}
	if moved && !h.hasEmployee(r.Context(), l.TenantID, d.employeeID) {
		writeError(w, http.StatusBadRequest, "bad_request", "employee not found")
		return
	}
	u := l.Update().SetEmployeeID(d.employeeID).SetNillableLoanTypeID(d.loanTypeID).
		SetPrincipalAmount(d.terms.Principal).SetMonthlyInstallment(p.Installment).
		SetInterestRate(d.terms.Rate).SetInterestFormula(d.terms.Method).SetInterestPeriod(d.terms.Period).
		SetTotalInterest(p.TotalInterest).SetInstallments(d.terms.Installments).SetFringeBenefit(d.fringe).
		SetIsActive(d.active).SetNillableStartDate(d.start)
	if d.end != nil {
		u = u.SetEndDate(*d.end)
	} else {
		u = u.ClearEndDate()
	}
	row, err := u.Save(r.Context())
	if err != nil {
		h.log.Error("update loan", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to save the loan")
		return
	}
	h.writeLoan(w, r, http.StatusOK, row)
}

func sameDay(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Format("2006-01-02") == b.Format("2006-01-02")
}

// DeleteLoan removes a loan that was issued by mistake. One with recoveries keeps its history.
func (h *PayrollSettingsHandler) DeleteLoan(w http.ResponseWriter, r *http.Request) {
	l, ok := h.loanFromRequest(w, r, permPayrollManage)
	if !ok {
		return
	}
	uses, err := h.loanUses(r.Context(), l.TenantID, l.ID)
	if err != nil {
		h.log.Error("loan recoveries", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to check loan recoveries")
		return
	}
	switch use := uses[l.ID]; {
	case use.Recovered:
		writeError(w, http.StatusConflict, "loan_in_use", "payroll has already recovered from this loan. Stop it instead, so its history stays")
		return
	case use.OnDraft:
		writeError(w, http.StatusConflict, "loan_on_payslip", "this loan is on a payslip that is not approved yet. Stop the loan and process that payroll again, then it can be removed")
		return
	}
	if err := h.orm.EmployeeLoan.DeleteOne(l).Exec(r.Context()); err != nil {
		h.log.Error("delete loan", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to remove the loan")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// LoanSchedule works out a loan before it is saved, for the form: the installment, the interest, the
// formula in words and every month (POST /loans/schedule with the terms of loanBody).
func (h *PayrollSettingsHandler) LoanSchedule(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	var b loanBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	var d loanDraft
	if err := d.take(b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := d.terms.PlanWith(d.installment)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p)
}
