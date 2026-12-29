package handlers

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/platform/lookups"
)

// fixedAssetsFeature is the subscriptions-api feature code of inventory's asset register.
const fixedAssetsFeature = "fixed_assets"

// assetRegister reads who holds which asset from inventory-api (platform/lookups.Client).
type assetRegister interface {
	HeldAssets(ctx context.Context, tenantID, employeeID uuid.UUID) ([]lookups.HeldAsset, error)
}

// WithAssets wires inventory's asset register and the plan gate for it.
func (h *EmployeesHandler) WithAssets(reg assetRegister, subs featureChecker) *EmployeesHandler {
	h.assets, h.subs = reg, subs
	return h
}

// HeldAssets lists the company assets in an employee's name (GET /hrm/employees/{id}/assets). HR, the
// employee and whoever clears the employee's exit may see it. available is false when the plan has
// no asset register, so a screen can leave the card out.
func (h *EmployeesHandler) HeldAssets(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	allowed := hasPermission(scope, permEmployeeView) || hasPermission(scope, permExitView) || h.clearsExitOf(r, scope, id)
	if !mayOpenRecordOf(w, r, scope, allowed, id) {
		return
	}
	h.writeHeldAssets(w, r, scope, id)
}

// MyAssets lists what the caller holds (GET /hrm/employees/me/assets).
func (h *EmployeesHandler) MyAssets(w http.ResponseWriter, r *http.Request) {
	if scope, id, ok := selfEmployee(w, r); ok {
		h.writeHeldAssets(w, r, scope, id)
	}
}

func (h *EmployeesHandler) writeHeldAssets(w http.ResponseWriter, r *http.Request, scope RequestScope, id uuid.UUID) {
	if h.assets == nil || (h.subs != nil && !h.subs.HasFeature(r.Context(), scope.TenantID, fixedAssetsFeature)) {
		writeJSON(w, http.StatusOK, map[string]any{"data": []lookups.HeldAsset{}, "available": false})
		return
	}
	rows, err := h.assets.HeldAssets(r.Context(), scope.TenantID, id)
	if err != nil {
		h.log.Warn("held assets", zap.String("employee_id", id.String()), zap.Error(err))
		writeError(w, http.StatusBadGateway, "assets_unavailable", "the asset register did not answer, try again in a moment")
		return
	}
	if !hasPermission(scope, permExitManage) {
		for i := range rows {
			rows[i].CurrentValue = nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows, "available": true})
}

// clearsExitOf reports whether the caller has an open clearance point on the employee's exit.
func (h *EmployeesHandler) clearsExitOf(r *http.Request, scope RequestScope, employeeID uuid.UUID) bool {
	if h.exits == nil || resolveSelfEmployee == nil || scope.Claims == nil {
		return false
	}
	self, ok := resolveSelfEmployee(r.Context(), scope.TenantID, scope.Claims.Subject)
	if !ok {
		return false
	}
	clears, err := h.exits.Clears(r.Context(), scope.TenantID, self, employeeID)
	if err != nil {
		h.log.Warn("clearance check", zap.Error(err))
	}
	return clears
}
