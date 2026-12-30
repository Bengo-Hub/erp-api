package handlers

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/people"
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

// peopleOf is recordsOf with the people filters of the list: search, outlet, department and so on.
// They pick among other people's records only; a person's own are never filtered away.
func peopleOf(w http.ResponseWriter, r *http.Request, scope RequestScope, everyone bool) (people.Filter, bool) {
	id, ok := recordsOf(w, r, scope, everyone)
	if !ok {
		return people.Filter{}, false
	}
	if !everyone || r.URL.Query().Get("mine") == "true" {
		return people.Only(id), true
	}
	return peopleFilter(r, scope), true
}

// peopleFilter reads the people filters every staff list takes. The outlet the caller works in, or
// has picked at the top of the page, goes before the outlet_id of the list.
func peopleFilter(r *http.Request, scope RequestScope) people.Filter {
	q := r.URL.Query()
	first := func(keys ...string) *uuid.UUID {
		for _, k := range keys {
			if id := optionalUUIDParam(r, k); id != nil {
				return id
			}
		}
		return nil
	}
	f := people.Filter{
		EmployeeID:     empIDParam(r),
		Search:         q.Get("search"),
		OutletID:       first("outlet_id", "outlet"),
		DepartmentID:   first("department_id", "department"),
		JobTitleID:     first("job_title_id", "job_title"),
		EmploymentType: q.Get("employment_type"),
		Status:         q.Get("employment_status"),
	}
	if scope.OutletID != uuid.Nil {
		outlet := scope.OutletID
		f.OutletID = &outlet
	}
	return f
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
