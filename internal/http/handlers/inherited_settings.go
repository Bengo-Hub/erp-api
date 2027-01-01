package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/modules/checklists"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
)

// inheritedSetting serves one setting a company inherits from the platform until it changes it:
// GET reads it with the source of each field, PUT saves changed fields and DELETE goes back to the
// platform's values. ?scope=platform edits the platform's own values (platform owner only).
type inheritedSetting[T any] struct {
	log    *zap.Logger
	what   string // names the setting in messages: "the exit checklist"
	system uuid.UUID
	view   func(http.ResponseWriter, RequestScope) bool
	manage func(http.ResponseWriter, RequestScope) bool
	load   func(context.Context, uuid.UUID) (inherited.Record[T], error)
	save   func(context.Context, uuid.UUID, []byte) (inherited.Record[T], error)
	reset  func(context.Context, uuid.UUID) (inherited.Record[T], error)
}

func (s inheritedSetting[T]) register(r chi.Router, path string) {
	r.Get(path, func(w http.ResponseWriter, r *http.Request) {
		if tenant, ok := s.tenant(w, r, s.view); ok {
			rec, err := s.load(r.Context(), tenant)
			s.answer(w, rec, err, "load ")
		}
	})
	r.Put(path, func(w http.ResponseWriter, r *http.Request) {
		tenant, ok := s.tenant(w, r, s.manage)
		if !ok {
			return
		}
		if patch, ok := readPatch(w, r); ok {
			rec, err := s.save(r.Context(), tenant, patch)
			s.answer(w, rec, err, "save ")
		}
	})
	r.Delete(path, func(w http.ResponseWriter, r *http.Request) {
		if tenant, ok := s.tenant(w, r, s.manage); ok {
			rec, err := s.reset(r.Context(), tenant)
			s.answer(w, rec, err, "reset ")
		}
	})
}

// tenant checks the permission and says whose row the request is about.
func (s inheritedSetting[T]) tenant(w http.ResponseWriter, r *http.Request, allowed func(http.ResponseWriter, RequestScope) bool) (uuid.UUID, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok || !allowed(w, scope) {
		return uuid.Nil, false
	}
	if r.URL.Query().Get("scope") != "platform" {
		return scope.TenantID, true
	}
	if !isPlatformOwner(scope) || s.system == uuid.Nil {
		writeError(w, http.StatusForbidden, "forbidden", "only the platform owner can change platform defaults")
		return uuid.Nil, false
	}
	return s.system, true
}

func (s inheritedSetting[T]) answer(w http.ResponseWriter, rec inherited.Record[T], err error, verb string) {
	if errors.Is(err, inherited.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_setting", strings.TrimPrefix(err.Error(), inherited.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeServiceError(w, s.log, err, verb+s.what)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// registerPayRules mounts the pay rules a company inherits under the payroll settings: the rates of a
// leaver's final pay and how attendance changes the monthly pay.
func registerPayRules(r chi.Router, log *zap.Logger, svc *payrollsettings.Service) {
	view := func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permPayrollView) }
	manage := func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permPayrollManage) }
	inheritedSetting[finalpay.Settings]{log: log, what: "the final pay rates", system: svc.SystemTenant(), view: view, manage: manage,
		load: svc.FinalPay, save: svc.SaveFinalPay, reset: svc.ResetFinalPay}.register(r, "/final-pay")
	inheritedSetting[payrollsettings.AttendancePay]{log: log, what: "pay by attendance", system: svc.SystemTenant(), view: view, manage: manage,
		load: svc.AttendancePay, save: svc.SaveAttendancePay, reset: svc.ResetAttendancePay}.register(r, "/attendance-pay")
	inheritedSetting[payrollsettings.PayEmails]{log: log, what: "the e-mails about pay", system: svc.SystemTenant(), view: view, manage: manage,
		load: svc.PayEmails, save: svc.SavePayEmails, reset: svc.ResetPayEmails}.register(r, "/pay-emails")
	inheritedSetting[payrollsettings.TaxCards]{log: log, what: "the yearly tax cards", system: svc.SystemTenant(), view: view, manage: manage,
		load: svc.TaxCards, save: svc.SaveTaxCards, reset: svc.ResetTaxCards}.register(r, "/tax-cards")
}

// ChecklistsHandler serves /api/v1/hrm/checklists: the lists for joiners and leavers.
type ChecklistsHandler struct {
	log *zap.Logger
	svc *checklists.Service
}

func NewChecklistsHandler(log *zap.Logger, svc *checklists.Service) *ChecklistsHandler {
	return &ChecklistsHandler{log: log.Named("hrm.checklists"), svc: svc}
}

func (h *ChecklistsHandler) RegisterRoutes(r chi.Router) {
	inheritedSetting[checklists.Onboarding]{log: h.log, what: "the onboarding checklist", system: h.svc.SystemTenant(),
		view: func(w http.ResponseWriter, s RequestScope) bool {
			return requirePermission(w, s, permRecruitmentView)
		},
		manage: func(w http.ResponseWriter, s RequestScope) bool {
			return requirePermission(w, s, permRecruitmentManage)
		},
		load: h.svc.Onboarding, save: h.svc.SaveOnboarding, reset: h.svc.ResetOnboarding}.register(r, "/hrm/checklists/onboarding")
	inheritedSetting[checklists.Exit]{log: h.log, what: "the exit checklist", system: h.svc.SystemTenant(),
		view:   func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permExitView) },
		manage: func(w http.ResponseWriter, s RequestScope) bool { return requirePermission(w, s, permExitManage) },
		load:   h.svc.Exit, save: h.svc.SaveExit, reset: h.svc.ResetExit}.register(r, "/hrm/checklists/exit")
}
