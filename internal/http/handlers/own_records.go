package handlers

import (
	"net/http"

	"github.com/google/uuid"
)

// permEmployeePrivate opens the private part of a staff file: bank accounts, next of kin, education,
// earlier jobs, discipline, documents and contracts. hrm.employee.manage opens it too.
const permEmployeePrivate = "hrm.employee.view_private"

// seesPrivateRecords reports whether the caller may open the private part of anybody's staff file.
func seesPrivateRecords(scope RequestScope) bool {
	return hasPermission(scope, permEmployeePrivate) || hasPermission(scope, permEmployeeManage)
}

// recordsOf decides whose records a list shows. A caller who may see everyone gets the employee they
// ask for (nil is everyone) or their own with ?mine=true. Anybody else gets their own records only,
// and a request for another person's is refused.
func recordsOf(w http.ResponseWriter, r *http.Request, scope RequestScope, everyone bool) (*uuid.UUID, bool) {
	if r.URL.Query().Get("mine") == "true" {
		return selfOrParamEmployeeID(r, scope), true // no employee record: an empty list
	}
	asked := empIDParam(r)
	if everyone {
		return asked, true
	}
	_, own, ok := selfEmployee(w, r)
	if !ok {
		return nil, false
	}
	if asked != nil && *asked != own {
		writeError(w, http.StatusForbidden, "forbidden", "you can only see your own records")
		return nil, false
	}
	return &own, true
}

// mayOpenRecordOf lets a caller open one record: any with the permission, else their own. Somebody
// else's record answers 404, so the caller does not learn that it exists.
func mayOpenRecordOf(w http.ResponseWriter, r *http.Request, scope RequestScope, everyone bool, employeeID uuid.UUID) bool {
	if everyone || isOwnEmployee(r, scope, employeeID) {
		return true
	}
	writeError(w, http.StatusNotFound, "not_found", "record not found")
	return false
}
