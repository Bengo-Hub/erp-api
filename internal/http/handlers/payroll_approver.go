package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
)

// approverView adds whether a notice can reach the person.
type approverView struct {
	payroll.Approver
	HasEmail bool `json:"has_email"`
	HasPhone bool `json:"has_phone"` // for the WhatsApp copy
}

func (h *PayrollHandler) writeApprover(w http.ResponseWriter, r *http.Request, scope RequestScope) {
	a, err := h.svc.GetApprover(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "read the payroll approver")
		return
	}
	out := approverView{Approver: a}
	if a.EmployeeID != nil && h.people != nil {
		c := h.people.Contact(r.Context(), scope.TenantID, a.EmployeeID.String())
		out.HasEmail, out.HasPhone = c.Email != "", c.Phone != ""
	}
	writeJSON(w, http.StatusOK, out)
}

// PayrollApprover shows who approves the company's payroll.
func (h *PayrollHandler) PayrollApprover(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollView) {
		return
	}
	h.writeApprover(w, r, scope)
}

// SetPayrollApprover names the person who approves the company's payroll. An empty employee_id goes
// back to everybody who manages payroll. It is on every plan, unlike the builder of longer chains.
func (h *PayrollHandler) SetPayrollApprover(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permApprovalManage) {
		return
	}
	var body struct {
		EmployeeID string `json:"employee_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	var id *uuid.UUID
	if body.EmployeeID != "" {
		v, err := uuid.Parse(body.EmployeeID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid employee_id")
			return
		}
		id = &v
	}
	if err := h.svc.SetApprover(r.Context(), scope.TenantID, id); err != nil {
		writeServiceError(w, h.log, err, "save the payroll approver")
		return
	}
	h.writeApprover(w, r, scope)
}
