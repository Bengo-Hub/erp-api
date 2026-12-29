package handlers

import (
	"net/http"
	"strconv"
	"strings"

	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

// Lookup lists active employees for a picker in another service (GET /hrm/employees/lookup?q=&limit=):
// id, staff number, name and email only. Other services call it S2S with X-API-Key and
// X-Tenant-ID (maskani-api's staff picker for work orders); a signed-in user sees their own tenant,
// and without employee view only the names of colleagues that match at least two letters. The
// calling service decides whether the tenant's plan includes ERP before it calls.
func (h *EmployeesHandler) Lookup(w http.ResponseWriter, r *http.Request) {
	claims, ok := authclient.ClaimsFromContext(r.Context())
	if !ok || claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing claims")
		return
	}
	var tenantID uuid.UUID
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	namesOnly := false
	if claims.TrustedService() {
		if tenantID, ok = resolveTenant(w, r); !ok {
			return
		}
	} else {
		scope, ok := scopeFromRequest(w, r)
		if !ok {
			return
		}
		tenantID = scope.TenantID
		if !hasPermission(scope, permEmployeeView) {
			if _, _, ok := selfEmployee(w, r); !ok {
				return
			}
			if namesOnly = true; len([]rune(q)) < 2 {
				writeJSON(w, http.StatusOK, map[string]any{"data": []employees.LookupRow{}})
				return
			}
			limit = 10
		}
	}
	rows, err := h.svc.Lookup(r.Context(), tenantID, q, limit)
	if err != nil {
		h.log.Error("lookup employees", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to look up employees")
		return
	}
	if namesOnly {
		for i := range rows {
			rows[i].Email, rows[i].EmployeeNumber = "", ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}
