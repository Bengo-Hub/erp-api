package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/exits"
	"github.com/Bengo-Hub/erp-api/internal/modules/staffsync"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/platform/media"
	"github.com/Bengo-Hub/erp-api/internal/platform/treasury"
)

// HRM RBAC permission codes (bare codenames matching auth-api perms).
const (
	permEmployeeView   = "hrm.employee.view"
	permEmployeeManage = "hrm.employee.manage"
)

// EmployeesHandler serves /api/v1/hrm/employees.
type EmployeesHandler struct {
	log      *zap.Logger
	svc      *employees.Service
	treasury *treasury.Client
	media    *media.Store
	branding *platformauth.BrandingClient
	// attendance serves the employee device PIN (employees_device_pin.go).
	attendance *attendance.Service
	// templates resolves contract templates and the officer pay policy (inherited settings).
	templates *doctemplates.Service
	// exits puts a person who left back on staff.
	exits *exits.Service
	// assets reads inventory-api's asset register, subs gates it by plan (employee_assets.go).
	assets assetRegister
	subs   featureChecker
	// staffSync brings outlets and staff logins in (employees_sync_staff.go).
	staffSync *staffsync.Service
}

// WithExits wires the exits module, which reinstates people who left.
func (h *EmployeesHandler) WithExits(x *exits.Service) *EmployeesHandler {
	h.exits = x
	return h
}

// WithTemplates wires the inherited contract templates and officer pay policy.
func (h *EmployeesHandler) WithTemplates(t *doctemplates.Service) *EmployeesHandler {
	h.templates = t
	return h
}

func NewEmployeesHandler(log *zap.Logger, svc *employees.Service) *EmployeesHandler {
	return &EmployeesHandler{log: log.Named("hrm.employees"), svc: svc}
}

// WithTreasury injects the treasury S2S client used to verify employee bank accounts (Paystack).
func (h *EmployeesHandler) WithTreasury(c *treasury.Client) *EmployeesHandler {
	h.treasury = c
	return h
}

// WithMedia wires the media store so HR documents / generated contracts can be stored. Optional.
func (h *EmployeesHandler) WithMedia(m *media.Store) *EmployeesHandler {
	h.media = m
	return h
}

// WithBranding wires the auth-api branding client so contracts render on the tenant letterhead.
func (h *EmployeesHandler) WithBranding(b *platformauth.BrandingClient) *EmployeesHandler {
	h.branding = b
	return h
}

func (h *EmployeesHandler) RegisterRoutes(r chi.Router) {
	r.Route("/hrm/employees", func(er chi.Router) {
		er.Get("/", h.List)
		er.Get("/lookup", h.Lookup) // active staff for other services' pickers (employees_lookup.go)
		er.Post("/", h.Create)
		er.Post("/renumber", h.Renumber)
		er.Get("/next-number", h.NextNumber)
		er.Post("/import", h.Import) // bulk CSV import (handler in employees_import.go)
		er.Post("/sync-staff", h.SyncStaff)
		er.Get("/logins", h.StaffLogins)
		er.Put("/{id}/login", h.LinkLogin)
		er.Get("/{id}", h.Get)
		er.Put("/{id}", h.Update)
		er.Patch("/{id}", h.Update)
		er.Delete("/{id}", h.Delete)
		er.Get("/{id}/assets", h.HeldAssets) // company assets in their name (employee_assets.go)
		er.Get("/me/assets", h.MyAssets)
		er.Put("/{id}/salary", h.UpsertSalary)
		er.Delete("/{id}/salary/scheduled/{month}", h.CancelScheduledSalary)
		er.Put("/{id}/device-pin", h.SetDevicePIN) // biometric user PIN (employees_device_pin.go)
		er.Put("/{id}/bank-accounts/{accountID}/primary", h.SetPrimaryBank)
		// HR documents (upload / list / stream).
		er.Post("/{id}/documents", h.UploadDocument)
		er.Get("/{id}/documents", h.ListDocuments)
		er.Get("/{id}/documents/{docId}/file", h.DownloadDocument)
		// Employment-contract terms (editable, tenant-scoped) + branded PDF.
		er.Get("/{id}/contract/terms", h.GetContractTerms)
		er.Put("/{id}/contract/terms", h.PutContractTerms)
		er.Get("/{id}/contract/pdf", h.ContractPDF)      // ?format=docx for Word
		er.Get("/{id}/contract/download", h.ContractPDF) // ?format=pdf|docx
		er.Post("/{id}/contract/generate", h.GenerateContract)
	})
	// Bank accounts + next-of-kin are managed at top-level /hrm paths (erp-ui passes
	// the employee via emp_id query / employee body field).
	r.Route("/hrm/bank-accounts", func(br chi.Router) {
		br.Get("/", h.ListBankAccounts)
		br.Post("/", h.CreateBankAccount)
		br.Put("/{id}", h.UpdateBankAccount)
		br.Patch("/{id}", h.UpdateBankAccount)
		br.Delete("/{id}", h.DeleteBankAccount)
	})
	r.Route("/hrm/next-of-kin", func(kr chi.Router) {
		kr.Get("/", h.ListNextOfKin)
		kr.Post("/", h.CreateNextOfKin)
		kr.Put("/{id}", h.UpdateNextOfKin)
		kr.Patch("/{id}", h.UpdateNextOfKin)
		kr.Delete("/{id}", h.DeleteNextOfKin)
	})
	// Bank list + account verification (proxied to treasury S2S Paystack) so employee bank
	// accounts are verified before saving — accurate payroll payouts.
	r.Get("/hrm/banks/{country}", h.ListBanks)
	r.Get("/hrm/banks/resolve", h.ResolveBankAccount)
	// Employee ↔ project allocations (consultants on multiple projects, % / fixed split).
	r.Route("/hrm/project-allocations", func(pa chi.Router) {
		pa.Get("/", h.ListAllocations)
		pa.Post("/", h.CreateAllocation)
		pa.Put("/{id}", h.UpdateAllocation)
		pa.Patch("/{id}", h.UpdateAllocation)
		pa.Delete("/{id}", h.DeleteAllocation)
	})
	// Education / employment-history / disciplinary sub-records (employee_records.go).
	h.registerRecordRoutes(r)
}

// NextNumber shows the staff number a new employee gets. Nothing is taken until the employee is saved.
func (h *EmployeesHandler) NextNumber(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	number, err := h.svc.NextNumber(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "read the next staff number")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"number": number})
}

// Renumber gives everybody a new staff number, from the first one on.
func (h *EmployeesHandler) Renumber(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	n, err := h.svc.RenumberEmployees(r.Context(), scope.TenantID)
	if err != nil {
		writeServiceError(w, h.log, err, "renumber the staff")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "renumbered": n})
}

// employeeHRFields are the employment details saved to hr_details on create and update. The
// employee form sends department / job_title; API clients may send the *_id names. "" clears.
type employeeHRFields struct {
	Department     *string `json:"department"`
	DepartmentID   *string `json:"department_id"`
	JobTitle       *string `json:"job_title"`
	JobTitleID     *string `json:"job_title_id"`
	ReportsToID    *string `json:"reports_to_id"`
	EmploymentType *string `json:"employment_type"`
	DateJoined     *string `json:"date_joined"`
}

// hrInput validates and converts the HR fields.
func (b employeeHRFields) hrInput() (employees.HRInput, error) {
	var in employees.HRInput
	pick := func(a, b *string) *string {
		if b != nil {
			return b
		}
		return a
	}
	for _, f := range []struct {
		raw  *string
		dst  **uuid.UUID
		name string
	}{
		{pick(b.Department, b.DepartmentID), &in.DepartmentID, "department_id"},
		{pick(b.JobTitle, b.JobTitleID), &in.JobTitleID, "job_title_id"},
		{b.ReportsToID, &in.ReportsToID, "reports_to_id"},
	} {
		if f.raw == nil {
			continue
		}
		id := uuid.Nil
		if s := strings.TrimSpace(*f.raw); s != "" {
			var err error
			if id, err = uuid.Parse(s); err != nil {
				return in, fmt.Errorf("%s must be a UUID or empty", f.name)
			}
		}
		*f.dst = &id
	}
	in.EmploymentType = b.EmploymentType
	if b.DateJoined != nil {
		var d time.Time // the zero time clears the date
		if raw := strings.TrimSpace(*b.DateJoined); raw != "" {
			if len(raw) > 10 {
				raw = raw[:10]
			}
			var err error
			if d, err = time.Parse("2006-01-02", raw); err != nil {
				return in, fmt.Errorf("date_joined must be YYYY-MM-DD")
			}
		}
		in.DateJoined = &d
	}
	return in, nil
}

// employeePayFields are the employee form's starting salary and job group, kept in
// salary_details. A blank basic salary changes nothing; "" clears the job group.
type employeePayFields struct {
	MiddleName  *string `json:"middle_name"` // kept in the employee's metadata; "" clears it
	BasicSalary *string `json:"basic_salary"`
	JobGroup    *string `json:"job_group"`
	JobGroupID  *string `json:"job_group_id"`
}

func (b employeePayFields) salaryInput() (employees.SalaryInput, error) {
	var in employees.SalaryInput
	if b.BasicSalary != nil && strings.TrimSpace(*b.BasicSalary) != "" {
		d, err := decimal.NewFromString(strings.TrimSpace(*b.BasicSalary))
		if err != nil {
			return in, fmt.Errorf("basic_salary must be a number")
		}
		in.Monthly = &d
	}
	raw := b.JobGroup
	if b.JobGroupID != nil {
		raw = b.JobGroupID
	}
	if raw != nil {
		id := uuid.Nil
		if s := strings.TrimSpace(*raw); s != "" {
			var err error
			if id, err = uuid.Parse(s); err != nil {
				return in, fmt.Errorf("job_group must be a UUID or empty")
			}
		}
		in.JobGroupID = &id
	}
	return in, nil
}

type updateEmployeeBody struct {
	employeeHRFields
	employeePayFields
	// KraPin is the employee form's name for pin_no.
	KraPin *string `json:"kra_pin"`
	// PhoneNumber is kept in contact_details; "" clears it.
	PhoneNumber       *string `json:"phone_number"`
	FirstName         *string `json:"first_name"`
	LastName          *string `json:"last_name"`
	Email             *string `json:"email"`
	Gender            *string `json:"gender"`
	NationalID        *string `json:"national_id"`
	PinNo             *string `json:"pin_no"`
	ShifOrNhifNumber  *string `json:"shif_or_nhif_number"`
	NssfNo            *string `json:"nssf_no"`
	ResidentialStatus *string `json:"residential_status"`
	// DateOfBirth is YYYY-MM-DD; "" clears it.
	DateOfBirth    *string `json:"date_of_birth"`
	EmployeeNumber *string `json:"employee_number"`
	Terminated     *bool   `json:"terminated"`
	IsDirector     *bool   `json:"is_director"`
	IsShareholder  *bool   `json:"is_shareholder"`
	// WorkShiftID is the standard work shift (weekly working hours); "" clears it.
	WorkShiftID *string `json:"work_shift_id"`
	// AttendanceMode is "site" (clocks in at work, the default), "field" (anywhere) or "none"
	// (hours are not followed).
	AttendanceMode *string `json:"attendance_mode"`
	// WorksAsStaff puts a director or shareholder under the staff rules (attendance, leave).
	WorksAsStaff *bool `json:"works_as_staff"`
	// PaidThroughPayroll puts a director or shareholder on the payroll run ("yes") or keeps them off
	// it ("no"); "" lets their salary and the staff mark decide.
	PaidThroughPayroll *string `json:"paid_through_payroll"`
}

// Update edits a tenant-scoped employee (PUT/PATCH /hrm/employees/{id}).
func (h *EmployeesHandler) Update(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var body updateEmployeeBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	var workShiftID *uuid.UUID
	if body.WorkShiftID != nil {
		shift := uuid.Nil
		if raw := strings.TrimSpace(*body.WorkShiftID); raw != "" {
			if shift, err = uuid.Parse(raw); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "work_shift_id must be a UUID or empty")
				return
			}
		}
		workShiftID = &shift
	}
	hr, err := body.hrInput()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pay, err := body.salaryInput()
	if err == nil {
		err = h.svc.CheckSalary(r.Context(), scope.TenantID, pay)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.PinNo == nil {
		body.PinNo = body.KraPin
	}
	var dob *time.Time
	if body.DateOfBirth != nil {
		d := time.Time{}
		if raw := strings.TrimSpace(*body.DateOfBirth); raw != "" {
			if d, err = parseDate(raw); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "date_of_birth must be YYYY-MM-DD")
				return
			}
		}
		dob = &d
	}
	// Back on staff: the exit is called off and the contracts it ended run again.
	if body.Terminated != nil && !*body.Terminated && h.exits != nil {
		if err := h.exits.Reinstate(r.Context(), scope.TenantID, id); err != nil {
			writeServiceError(w, h.log, err, "reinstate the employee")
			return
		}
	}
	row, err := h.svc.Update(r.Context(), scope.TenantID, id, employees.UpdateInput{
		DateOfBirth:        dob,
		MiddleName:         body.MiddleName,
		AttendanceMode:     body.AttendanceMode,
		WorksAsStaff:       body.WorksAsStaff,
		PaidThroughPayroll: body.PaidThroughPayroll,
		WorkShiftID:        workShiftID,
		FirstName:          body.FirstName,
		LastName:           body.LastName,
		Email:              body.Email,
		Gender:             body.Gender,
		NationalID:         body.NationalID,
		PinNo:              body.PinNo,
		ShifOrNhifNumber:   body.ShifOrNhifNumber,
		NssfNo:             body.NssfNo,
		ResidentialStatus:  body.ResidentialStatus,
		EmployeeNumber:     body.EmployeeNumber,
		Terminated:         body.Terminated,
		IsDirector:         body.IsDirector,
		IsShareholder:      body.IsShareholder,
	})
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "employee not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", clientMessage(err))
		return
	}
	if err := h.svc.UpsertHR(r.Context(), scope.TenantID, id, hr); err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	if body.PhoneNumber != nil {
		if err := h.svc.SetPhone(r.Context(), scope.TenantID, id, *body.PhoneNumber); err != nil {
			writeError(w, http.StatusBadRequest, "update_failed", err.Error())
			return
		}
	}
	if !pay.Empty() {
		if _, err := h.svc.UpsertSalary(r.Context(), scope.TenantID, id, pay); err != nil {
			writeError(w, http.StatusBadRequest, "update_failed", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, row)
}

// empIDFromRequest resolves the target employee id from the emp_id/employee query
// param or the employee/employee_id body field (already-decoded value).
func empIDParam(r *http.Request) *uuid.UUID {
	for _, k := range []string{"emp_id", "employee_id", "employee"} {
		if id := optionalUUIDParam(r, k); id != nil {
			return id
		}
	}
	return nil
}

// ---- Bank accounts ----

func bankAccountView(a *ent.EmployeeBankAccount) map[string]any {
	return map[string]any{
		"id":             a.ID,
		"employee":       a.EmployeeID,
		"employee_id":    a.EmployeeID,
		"bank_name":      a.BankName,
		"bank_code":      a.BankCode,
		"branch_name":    a.BranchName,
		"branch_code":    a.BranchCode,
		"account_name":   a.AccountName,
		"account_number": a.AccountNumber,
		"is_primary":     a.IsPrimary,
	}
}

func (h *EmployeesHandler) ListBankAccounts(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	empID, ok := recordsOf(w, r, scope, seesPrivateRecords(scope))
	if !ok {
		return
	}
	rows, err := h.svc.ListBankAccounts(r.Context(), scope.TenantID, empID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list bank accounts")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		out = append(out, bankAccountView(a))
	}
	writePagedSlice(w, out, pagination.Parse(r))
}

type bankAccountBody struct {
	Employee      string `json:"employee"`
	EmployeeID    string `json:"employee_id"`
	BankName      string `json:"bank_name"`
	BankCode      string `json:"bank_code"`
	BranchName    string `json:"branch_name"`
	BranchCode    string `json:"branch_code"`
	AccountName   string `json:"account_name"`
	AccountNumber string `json:"account_number"`
	IsPrimary     bool   `json:"is_primary"`
}

func (h *EmployeesHandler) CreateBankAccount(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	var b bankAccountBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	empStr := b.EmployeeID
	if empStr == "" {
		empStr = b.Employee
	}
	empID, err := uuid.Parse(empStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "employee is required")
		return
	}
	row, err := h.svc.CreateBankAccount(r.Context(), scope.TenantID, employees.BankAccountInput{
		EmployeeID: empID, BankName: b.BankName, BankCode: b.BankCode, BranchName: b.BranchName, BranchCode: b.BranchCode,
		AccountName: b.AccountName, AccountNumber: b.AccountNumber, IsPrimary: b.IsPrimary,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, bankAccountView(row))
}

func (h *EmployeesHandler) UpdateBankAccount(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var b bankAccountBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	row, err := h.svc.UpdateBankAccount(r.Context(), scope.TenantID, id, employees.BankAccountInput{
		BankName: b.BankName, BankCode: b.BankCode, BranchName: b.BranchName, BranchCode: b.BranchCode,
		AccountName: b.AccountName, AccountNumber: b.AccountNumber, IsPrimary: b.IsPrimary,
	})
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "bank account not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, bankAccountView(row))
}

func (h *EmployeesHandler) DeleteBankAccount(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteBankAccount(r.Context(), scope.TenantID, id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Next of kin ----

func kinView(k *ent.NextOfKin) map[string]any {
	v := map[string]any{
		"id":          k.ID,
		"employee":    k.EmployeeID,
		"employee_id": k.EmployeeID,
		"name":        k.FullName,
		"full_name":   k.FullName,
	}
	if k.Relationship != nil {
		v["relationship"] = *k.Relationship
	}
	if k.Phone != nil {
		v["phone_number"] = *k.Phone
		v["phone"] = *k.Phone
	}
	if k.Email != nil {
		v["email"] = *k.Email
	}
	if k.Address != nil {
		v["address"] = *k.Address
	}
	return v
}

func (h *EmployeesHandler) ListNextOfKin(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	empID, ok := recordsOf(w, r, scope, seesPrivateRecords(scope))
	if !ok {
		return
	}
	rows, err := h.svc.ListNextOfKin(r.Context(), scope.TenantID, empID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list next of kin")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, k := range rows {
		out = append(out, kinView(k))
	}
	writePagedSlice(w, out, pagination.Parse(r))
}

type kinBody struct {
	Employee     string `json:"employee"`
	EmployeeID   string `json:"employee_id"`
	Name         string `json:"name"`
	FullName     string `json:"full_name"`
	Relationship string `json:"relationship"`
	PhoneNumber  string `json:"phone_number"`
	Phone        string `json:"phone"`
	Email        string `json:"email"`
	Address      string `json:"address"`
}

func (b kinBody) name() string {
	if b.Name != "" {
		return b.Name
	}
	return b.FullName
}

func (b kinBody) phone() string {
	if b.PhoneNumber != "" {
		return b.PhoneNumber
	}
	return b.Phone
}

func (h *EmployeesHandler) CreateNextOfKin(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	var b kinBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	empStr := b.EmployeeID
	if empStr == "" {
		empStr = b.Employee
	}
	empID, err := uuid.Parse(empStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "employee is required")
		return
	}
	row, err := h.svc.CreateNextOfKin(r.Context(), scope.TenantID, employees.NextOfKinInput{
		EmployeeID: empID, FullName: b.name(), Relationship: b.Relationship,
		Phone: b.phone(), Email: b.Email, Address: b.Address,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, kinView(row))
}

func (h *EmployeesHandler) UpdateNextOfKin(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var b kinBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	row, err := h.svc.UpdateNextOfKin(r.Context(), scope.TenantID, id, employees.NextOfKinInput{
		FullName: b.name(), Relationship: b.Relationship,
		Phone: b.phone(), Email: b.Email, Address: b.Address,
	})
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "next of kin not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, kinView(row))
}

func (h *EmployeesHandler) DeleteNextOfKin(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.DeleteNextOfKin(r.Context(), scope.TenantID, id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *EmployeesHandler) List(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if !requirePermission(w, scope, permEmployeeView) {
		return
	}
	p := pagination.Parse(r)
	rows, total, err := h.svc.List(r.Context(), employees.ListParams{
		TenantID: scope.TenantID,
		People:   peopleFilter(r, scope),
		Limit:    p.Limit,
		Offset:   p.Offset,
	})
	if err != nil {
		h.log.Error("list employees", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list employees")
		return
	}
	views, err := h.svc.Enrich(r.Context(), scope.TenantID, rows)
	if err != nil {
		h.log.Error("enrich employees", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to enrich employees")
		return
	}
	writePaginated(w, views, total, p)
}

func (h *EmployeesHandler) Get(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if !mayOpenRecordOf(w, r, scope, hasPermission(scope, permEmployeeView), id) {
		return
	}
	row, err := h.svc.Get(r.Context(), scope.TenantID, id)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "employee not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch employee")
		return
	}
	views, err := h.svc.Enrich(r.Context(), scope.TenantID, []*ent.Employee{row})
	if err != nil || len(views) == 0 {
		writeJSON(w, http.StatusOK, row)
		return
	}
	if hasPermission(scope, permEmployeeManage) || hasPermission(scope, permPayrollView) || isOwnEmployee(r, scope, id) {
		if views[0].Salary, err = h.svc.Salary(r.Context(), scope.TenantID, id); err != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to load the salary")
			return
		}
	}
	writeJSON(w, http.StatusOK, views[0])
}

type createEmployeeBody struct {
	employeeHRFields
	employeePayFields
	KraPin            string `json:"kra_pin"`
	PhoneNumber       string `json:"phone_number"` // kept in contact_details
	OutletID          string `json:"outlet_id"`
	UserID            string `json:"user_id"`
	EmployeeNumber    string `json:"employee_number"`
	FirstName         string `json:"first_name"`
	LastName          string `json:"last_name"`
	Email             string `json:"email"`
	Gender            string `json:"gender"`
	NationalID        string `json:"national_id"`
	PinNo             string `json:"pin_no"`
	ShifOrNhifNumber  string `json:"shif_or_nhif_number"`
	NssfNo            string `json:"nssf_no"`
	ResidentialStatus string `json:"residential_status"`
	IsDirector        bool   `json:"is_director"`
	IsShareholder     bool   `json:"is_shareholder"`
	DateOfBirth       string `json:"date_of_birth"` // YYYY-MM-DD, optional
}

func (h *EmployeesHandler) Create(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	var body createEmployeeBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	hr, err := body.hrInput()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pay, err := body.salaryInput()
	if err == nil {
		if pay.JobGroupID != nil && *pay.JobGroupID == uuid.Nil {
			pay.JobGroupID = nil // nothing to clear on a new employee
		}
		err = h.svc.CheckSalary(r.Context(), scope.TenantID, pay)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.PinNo == "" {
		body.PinNo = body.KraPin
	}
	in := employees.CreateInput{
		EmployeeNumber:    body.EmployeeNumber,
		FirstName:         body.FirstName,
		LastName:          body.LastName,
		Email:             body.Email,
		Gender:            body.Gender,
		NationalID:        body.NationalID,
		PinNo:             body.PinNo,
		ShifOrNhifNumber:  body.ShifOrNhifNumber,
		NssfNo:            body.NssfNo,
		ResidentialStatus: body.ResidentialStatus,
		IsDirector:        body.IsDirector,
		IsShareholder:     body.IsShareholder,
	}
	if body.MiddleName != nil {
		in.MiddleName = *body.MiddleName
	}
	if raw := strings.TrimSpace(body.DateOfBirth); raw != "" {
		d, err := parseDate(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "date_of_birth must be YYYY-MM-DD")
			return
		}
		in.DateOfBirth = &d
	}
	// Restricted users default the new employee to their own outlet.
	if body.OutletID != "" {
		if oid, err := uuid.Parse(body.OutletID); err == nil {
			in.OutletID = &oid
		}
	} else if scope.OutletID != uuid.Nil {
		oid := scope.OutletID
		in.OutletID = &oid
	}
	if body.UserID != "" {
		if uid, err := uuid.Parse(body.UserID); err == nil {
			in.UserID = &uid
		}
	}
	row, err := h.svc.Create(r.Context(), scope.TenantID, in)
	if errors.Is(err, employees.ErrNameRequired) {
		writeError(w, http.StatusBadRequest, "validation_failed", "first_name and last_name are required")
		return
	}
	if err != nil {
		h.log.Warn("create employee", zap.Error(err))
		writeError(w, http.StatusBadRequest, "create_failed", clientMessage(err))
		return
	}
	if err := h.svc.UpsertHR(r.Context(), scope.TenantID, row.ID, hr); err != nil {
		// The person exists; report the HR detail problem without losing the new record.
		writeJSON(w, http.StatusCreated, map[string]any{"employee": row, "warning": err.Error()})
		return
	}
	if err := h.svc.SetPhone(r.Context(), scope.TenantID, row.ID, body.PhoneNumber); err != nil {
		writeJSON(w, http.StatusCreated, map[string]any{"employee": row, "warning": err.Error()})
		return
	}
	if !pay.Empty() {
		if _, err := h.svc.UpsertSalary(r.Context(), scope.TenantID, row.ID, pay); err != nil {
			writeJSON(w, http.StatusCreated, map[string]any{"employee": row, "warning": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusCreated, row)
}

func (h *EmployeesHandler) Delete(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := h.svc.SoftDelete(r.Context(), scope.TenantID, id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type upsertSalaryBody struct {
	MonthlySalary string `json:"monthly_salary"`
	// Every other field is optional: an omitted one keeps its stored value.
	PayMode   *string `json:"pay_mode"` // pay frequency
	IncomeTax *string `json:"income_tax"`
	Currency  *string `json:"currency"`
	// KRA relief amounts (decimal strings; "" is zero). The engine applies the statutory caps.
	InsurancePremium    *string `json:"insurance_premium"`
	PensionContribution *string `json:"pension_contribution"`
	MortgageInterest    *string `json:"mortgage_interest"`
	DisabilityExempt    *bool   `json:"disability_exempt"`
	// Preferred net-pay disbursement channel.
	PreferredPayoutMethod *string `json:"preferred_payout_method"`
	PayoutPhone           *string `json:"payout_phone"`
	// EffectiveFrom ("2026-12" or a date in that month) schedules the change from that month;
	// omitted changes the salary in force now.
	EffectiveFrom *string `json:"effective_from"`
}

// parseEffectiveMonth reads "2026-12" or "2026-12-15" as the first day of that month.
func parseEffectiveMonth(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), nil
		}
	}
	return time.Time{}, fmt.Errorf("effective_from must be a month like 2026-12")
}

func (b upsertSalaryBody) toInput() (employees.SalaryInput, error) {
	in := employees.SalaryInput{
		PayMode: b.PayMode, IncomeTax: b.IncomeTax, Currency: b.Currency, DisabilityExempt: b.DisabilityExempt,
		PreferredPayoutMethod: b.PreferredPayoutMethod, PayoutPhone: b.PayoutPhone,
	}
	if b.EffectiveFrom != nil && strings.TrimSpace(*b.EffectiveFrom) != "" {
		m, err := parseEffectiveMonth(*b.EffectiveFrom)
		if err != nil {
			return in, err
		}
		in.EffectiveFrom = &m
	}
	monthly, err := decimal.NewFromString(b.MonthlySalary)
	if err != nil {
		return in, fmt.Errorf("invalid monthly_salary (must be a decimal string)")
	}
	in.Monthly = &monthly
	for _, f := range []struct {
		raw  *string
		dst  **decimal.Decimal
		name string
	}{
		{b.InsurancePremium, &in.InsurancePremium, "insurance_premium"},
		{b.PensionContribution, &in.PensionContribution, "pension_contribution"},
		{b.MortgageInterest, &in.MortgageInterest, "mortgage_interest"},
	} {
		if f.raw == nil {
			continue
		}
		v := decimal.Zero
		if s := strings.TrimSpace(*f.raw); s != "" {
			if v, err = decimal.NewFromString(s); err != nil {
				return in, fmt.Errorf("%s must be a number", f.name)
			}
		}
		*f.dst = &v
	}
	return in, nil
}

func (h *EmployeesHandler) UpsertSalary(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var body upsertSalaryBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	in, err := body.toInput()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	row, err := h.svc.UpsertSalary(r.Context(), scope.TenantID, id, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, "salary_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}

// CancelScheduledSalary removes a salary change set for a later month ({month} like 2027-01). The
// salary in force and earlier ones are history and cannot be removed.
func (h *EmployeesHandler) CancelScheduledSalary(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permPayrollManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	month, err := parseEffectiveMonth(chi.URLParam(r, "month"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := h.svc.CancelScheduledSalary(r.Context(), scope.TenantID, id, month); err != nil {
		writeError(w, http.StatusBadRequest, "cancel_failed", err.Error())
		return
	}
	h.log.Info("audit: scheduled salary cancelled", zap.String("tenant_id", scope.TenantID.String()),
		zap.String("employee_id", id.String()), zap.String("month", month.Format("2006-01")), zap.String("by", scope.UserID.String()))
	w.WriteHeader(http.StatusNoContent)
}

func (h *EmployeesHandler) SetPrimaryBank(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	accountID, err := uuid.Parse(chi.URLParam(r, "accountID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid account id")
		return
	}
	if err := h.svc.SetPrimaryBankAccount(r.Context(), scope.TenantID, id, accountID); err != nil {
		writeError(w, http.StatusBadRequest, "primary_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- Employee HR documents ----

func (h *EmployeesHandler) documentView(d *ent.EmployeeDocument) map[string]any {
	v := map[string]any{
		"id":          d.ID,
		"employee":    d.EmployeeID,
		"employee_id": d.EmployeeID,
		"title":       d.Title,
		"created_at":  d.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
	if d.DocumentType != nil {
		v["document_type"] = *d.DocumentType
	}
	if d.FileURL != nil {
		v["file_url"] = *d.FileURL
		if h.media.Enabled() {
			v["file_download_url"] = h.media.URL(*d.FileURL)
		}
	}
	return v
}

// UploadDocument stores a multipart HR document (file + title + document_type) in the per-tenant
// media store and records the EmployeeDocument row.
func (h *EmployeesHandler) UploadDocument(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	if !h.media.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "media_unavailable", "media storage not configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if err := r.ParseMultipartForm(10 << 20); err != nil { // 10 MiB cap
		writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart form")
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "title is required")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "missing 'file' field")
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "failed to read file")
		return
	}
	rel, err := h.media.SaveEmployeeDocument(r.Context(), scope.TenantID, id, header.Filename, data)
	if err != nil {
		writeError(w, http.StatusBadRequest, "upload_failed", err.Error())
		return
	}
	row, err := h.svc.CreateDocument(r.Context(), scope.TenantID, employees.DocumentInput{
		EmployeeID:   id,
		Title:        title,
		DocumentType: strings.TrimSpace(r.FormValue("document_type")),
		FileURL:      rel,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, h.documentView(row))
}

// ListDocuments lists a tenant-scoped employee's HR documents.
func (h *EmployeesHandler) ListDocuments(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if !mayOpenRecordOf(w, r, scope, seesPrivateRecords(scope), id) {
		return
	}
	rows, err := h.svc.ListDocuments(r.Context(), scope.TenantID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list documents")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, d := range rows {
		out = append(out, h.documentView(d))
	}
	writePagedSlice(w, out, pagination.Parse(r))
}

// DownloadDocument streams the stored bytes of an employee document (Content-Type by extension).
func (h *EmployeesHandler) DownloadDocument(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	if !h.media.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "media_unavailable", "media storage not configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if !mayOpenRecordOf(w, r, scope, seesPrivateRecords(scope), id) {
		return
	}
	docID, err := uuid.Parse(chi.URLParam(r, "docId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid document id")
		return
	}
	doc, err := h.svc.GetDocument(r.Context(), scope.TenantID, id, docID)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "document not found")
		return
	}
	if err != nil || doc.FileURL == nil || *doc.FileURL == "" {
		writeError(w, http.StatusNotFound, "not_found", "document file not found")
		return
	}
	body, mimeType, err := h.media.Get(r.Context(), *doc.FileURL)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "document file not found")
		return
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	streamDownload(w, body, mimeType, filepath.Base(*doc.FileURL))
}

// ---- Employment contract terms ----

// renderer renders contracts with the company's templates, pay policy and letterhead.
func (h *EmployeesHandler) renderer() docRenderer {
	return docRenderer{emp: h.svc, tpl: h.templates, branding: h.branding}
}

// GetContractTerms returns the employee's contract terms: the stored terms_html if set, else the
// company, platform or built-in template of the type rendered for this employee.
func (h *EmployeesHandler) GetContractTerms(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if !mayOpenRecordOf(w, r, scope, seesPrivateRecords(scope), id) {
		return
	}
	emp, err := h.svc.Get(r.Context(), scope.TenantID, id)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "employee not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to fetch employee")
		return
	}
	termsHTML, in, source, err := h.renderer().contract(r.Context(), scope.TenantID, emp, r.URL.Query().Get("type"), r.URL.Query().Get("role"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to resolve terms")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"terms_html": termsHTML, "employment_type": in.EmploymentType, "source": source})
}

type contractTermsBody struct {
	TermsHTML string `json:"terms_html"`
}

// PutContractTerms saves edited HTML onto the employee's Contract (creating one if none).
func (h *EmployeesHandler) PutContractTerms(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var body contractTermsBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.TermsHTML) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "terms_html is required")
		return
	}
	c, err := h.svc.SaveContractTerms(r.Context(), scope.TenantID, id, body.TermsHTML)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": c.ID, "employee_id": c.EmployeeID, "terms_html": c.TermsHTML})
}

// ContractPDF renders the (stored or default) terms into a branded PDF and streams it; with
// ?format=docx it streams a Word document instead.
func (h *EmployeesHandler) ContractPDF(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	if !mayOpenRecordOf(w, r, scope, seesPrivateRecords(scope), id) {
		return
	}
	format := doctemplates.FormatPDF
	if r.URL.Query().Get("format") == doctemplates.FormatDOCX {
		format = doctemplates.FormatDOCX
	}
	if wordExportRefused(w, r, scope.TenantID, format) {
		return
	}
	body, mime, filename, err := h.contractFile(scope, id, r.URL.Query().Get("type"), r.URL.Query().Get("role"), format)
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "employee not found")
		return
	}
	if err != nil {
		h.log.Error("contract export", zap.String("format", format), zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to generate contract")
		return
	}
	streamDownload(w, body, mime, filename)
}

// contractPDFBytes resolves the employee + terms and renders the branded contract PDF bytes.
func (h *EmployeesHandler) contractPDFBytes(scope RequestScope, id uuid.UUID, typeParam, jobTitle string) ([]byte, string, error) {
	body, _, filename, err := h.contractFile(scope, id, typeParam, jobTitle, doctemplates.FormatPDF)
	return body, filename, err
}

// contractFile renders the employee's contract as a PDF or Word file.
func (h *EmployeesHandler) contractFile(scope RequestScope, id uuid.UUID, typeParam, jobTitle, format string) ([]byte, string, string, error) {
	emp, err := h.svc.Get(scope.Ctx, scope.TenantID, id)
	if err != nil {
		return nil, "", "", err
	}
	termsHTML, in, _, err := h.renderer().contract(scope.Ctx, scope.TenantID, emp, typeParam, jobTitle)
	if err != nil {
		return nil, "", "", err
	}
	body, mime, err := exportDocument(format, in, termsHTML)
	if err != nil {
		return nil, "", "", err
	}
	return body, mime, "employment-contract-" + emp.ID.String()[:8] + "." + format, nil
}

// GenerateContract renders the branded PDF and stores it as an EmployeeDocument.
func (h *EmployeesHandler) GenerateContract(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !requirePermission(w, scope, permEmployeeManage) {
		return
	}
	if !h.media.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "media_unavailable", "media storage not configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	body, filename, err := h.contractPDFBytes(scope, id, r.URL.Query().Get("type"), r.URL.Query().Get("role"))
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "employee not found")
		return
	}
	if err != nil {
		h.log.Error("contract generate", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to generate contract")
		return
	}
	rel, err := h.media.SaveEmployeeDocument(r.Context(), scope.TenantID, id, filename, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_failed", err.Error())
		return
	}
	row, err := h.svc.CreateDocument(r.Context(), scope.TenantID, employees.DocumentInput{
		EmployeeID:   id,
		Title:        "Employment Terms & Contract",
		DocumentType: "employment_contract",
		FileURL:      rel,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, h.documentView(row))
}
