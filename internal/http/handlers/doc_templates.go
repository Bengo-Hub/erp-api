package handlers

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
)

// DocTemplatesHandler serves the inherited document settings under /business: the officer pay
// policy, the contract and governance templates, and the share-link defaults. Reads need
// business.view; company changes need business.manage; ?scope=platform edits the platform
// default every company inherits and needs the platform owner.
type DocTemplatesHandler struct {
	log *zap.Logger
	svc *doctemplates.Service
	emp *employees.Service
	brd *platformauth.BrandingClient
}

func NewDocTemplatesHandler(log *zap.Logger, svc *doctemplates.Service, emp *employees.Service, branding *platformauth.BrandingClient) *DocTemplatesHandler {
	return &DocTemplatesHandler{log: log.Named("doctemplates"), svc: svc, emp: emp, brd: branding}
}

func (h *DocTemplatesHandler) RegisterRoutes(r chi.Router) {
	r.Route("/business/officer-pay", func(pr chi.Router) {
		pr.Get("/", h.GetOfficerPay)
		pr.Put("/", h.PutOfficerPay)
		pr.Delete("/", h.ResetOfficerPay)
	})
	r.Route("/business/document-sharing", func(sr chi.Router) {
		sr.Get("/", h.GetSharing)
		sr.Put("/", h.PutSharing)
		sr.Delete("/", h.ResetSharing)
	})
	// The SSO role codes that never make a member an employee (customers, students, ...).
	r.Route("/business/staff-roles", func(sr chi.Router) {
		sr.Get("/", h.GetStaffRoles)
		sr.Put("/", h.PutStaffRoles)
		sr.Delete("/", h.ResetStaffRoles)
	})
	r.Route("/business/document-templates", func(tr chi.Router) {
		tr.Get("/", h.ListTemplates)
		tr.Get("/{key}", h.GetTemplate)
		tr.Put("/{key}", h.PutTemplate)
		tr.Delete("/{key}", h.ResetTemplate)
		tr.Get("/{key}/preview", h.PreviewTemplate)
	})
}

func (h *DocTemplatesHandler) renderer() docRenderer {
	return docRenderer{emp: h.emp, tpl: h.svc, branding: h.brd}
}

// settingsTenant resolves whose row a request reads or writes: the platform's with
// ?scope=platform (platform owner only), else the caller's company. ok=false means a 403 was sent.
func (h *DocTemplatesHandler) settingsTenant(w http.ResponseWriter, r *http.Request, scope RequestScope) (uuid.UUID, bool) {
	if r.URL.Query().Get("scope") != "platform" {
		return scope.TenantID, true
	}
	if !isPlatformOwner(scope) || h.svc.SystemTenant() == uuid.Nil {
		writeError(w, http.StatusForbidden, "forbidden", "only the platform owner can change platform defaults")
		return uuid.Nil, false
	}
	return h.svc.SystemTenant(), true
}

// access checks business.view (manage=false) or business.manage (manage=true) and resolves the
// tenant in one step. Each branch passes a constant so the permission audit in cmd/seed can read it.
func (h *DocTemplatesHandler) access(w http.ResponseWriter, r *http.Request, manage bool) (RequestScope, uuid.UUID, bool) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return scope, uuid.Nil, false
	}
	if manage {
		if !requirePermission(w, scope, permBusinessManage) {
			return scope, uuid.Nil, false
		}
	} else if !requirePermission(w, scope, permBusinessView) {
		return scope, uuid.Nil, false
	}
	tenant, ok := h.settingsTenant(w, r, scope)
	return scope, tenant, ok
}

func (h *DocTemplatesHandler) fail(w http.ResponseWriter, err error, what string) {
	if errors.Is(err, doctemplates.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_setting", strings.TrimPrefix(err.Error(), doctemplates.ErrInvalid.Error()+": "))
		return
	}
	if ent.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	h.log.Error(what, zap.Error(err))
	writeError(w, http.StatusInternalServerError, "internal_error", "failed to "+what)
}

func readPatch(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || len(raw) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return nil, false
	}
	return raw, true
}

// GetOfficerPay returns the effective officer pay policy with the source of each field.
func (h *DocTemplatesHandler) GetOfficerPay(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, false)
	if !ok {
		return
	}
	rec, err := h.svc.OfficerPay(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "load the officer pay policy")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// PutOfficerPay saves changed fields of the policy (partial JSON).
func (h *DocTemplatesHandler) PutOfficerPay(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	raw, ok := readPatch(w, r)
	if !ok {
		return
	}
	rec, err := h.svc.SaveOfficerPay(r.Context(), tenant, raw)
	if err != nil {
		h.fail(w, err, "save the officer pay policy")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// ResetOfficerPay drops the company's (or the platform's) stored policy.
func (h *DocTemplatesHandler) ResetOfficerPay(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	rec, err := h.svc.ResetOfficerPay(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "reset the officer pay policy")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// GetStaffRoles returns the effective staff role policy with the source of each field.
func (h *DocTemplatesHandler) GetStaffRoles(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, false)
	if !ok {
		return
	}
	rec, err := h.svc.StaffRoles(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "load the staff role policy")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// PutStaffRoles saves the policy ({"non_staff_roles": [...]}, the whole list).
func (h *DocTemplatesHandler) PutStaffRoles(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	raw, ok := readPatch(w, r)
	if !ok {
		return
	}
	rec, err := h.svc.SaveStaffRoles(r.Context(), tenant, raw)
	if err != nil {
		h.fail(w, err, "save the staff role policy")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// ResetStaffRoles drops the company's (or the platform's) stored policy.
func (h *DocTemplatesHandler) ResetStaffRoles(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	rec, err := h.svc.ResetStaffRoles(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "reset the staff role policy")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// GetSharing returns the effective share-link defaults.
func (h *DocTemplatesHandler) GetSharing(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, false)
	if !ok {
		return
	}
	rec, err := h.svc.Sharing(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "load the sharing settings")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// PutSharing saves changed share-link defaults.
func (h *DocTemplatesHandler) PutSharing(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	raw, ok := readPatch(w, r)
	if !ok {
		return
	}
	rec, err := h.svc.SaveSharing(r.Context(), tenant, raw)
	if err != nil {
		h.fail(w, err, "save the sharing settings")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// ResetSharing drops the stored share-link defaults.
func (h *DocTemplatesHandler) ResetSharing(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	rec, err := h.svc.ResetSharing(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "reset the sharing settings")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func templateKey(r *http.Request) string {
	k := chi.URLParam(r, "key")
	if dec, err := url.PathUnescape(k); err == nil {
		return dec
	}
	return k
}

// ListTemplates lists every template with its source, plus the placeholders a template may use.
func (h *DocTemplatesHandler) ListTemplates(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, false)
	if !ok {
		return
	}
	rows, err := h.svc.ListTemplates(r.Context(), tenant)
	if err != nil {
		h.fail(w, err, "list templates")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": rows, "placeholders": employees.Placeholders()})
}

// GetTemplate returns one effective template.
func (h *DocTemplatesHandler) GetTemplate(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, false)
	if !ok {
		return
	}
	v, err := h.svc.EffectiveTemplate(r.Context(), tenant, templateKey(r))
	if err != nil {
		h.fail(w, err, "load the template")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// PutTemplate customises a template for the company (or the platform with ?scope=platform).
func (h *DocTemplatesHandler) PutTemplate(w http.ResponseWriter, r *http.Request) {
	scope, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	var body struct {
		Title    string `json:"title"`
		BodyHTML string `json:"body_html"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return
	}
	by := scope.UserID.String()
	if scope.Claims != nil && scope.Claims.Email != "" {
		by = scope.Claims.Email
	}
	v, err := h.svc.SaveTemplate(r.Context(), tenant, templateKey(r), body.Title, body.BodyHTML, by)
	if err != nil {
		h.fail(w, err, "save the template")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// ResetTemplate deletes the company's (or platform's) customised template.
func (h *DocTemplatesHandler) ResetTemplate(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := h.access(w, r, true)
	if !ok {
		return
	}
	v, err := h.svc.ResetTemplate(r.Context(), tenant, templateKey(r))
	if err != nil {
		h.fail(w, err, "reset the template")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// PreviewTemplate renders a template for the company, for one employee with ?employee_id=, as
// JSON HTML (default) or a ?format=pdf|docx download.
func (h *DocTemplatesHandler) PreviewTemplate(w http.ResponseWriter, r *http.Request) {
	scope, tenant, ok := h.access(w, r, false)
	if !ok {
		return
	}
	var empID *uuid.UUID
	if s := r.URL.Query().Get("employee_id"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid employee_id")
			return
		}
		if !hasPermission(scope, permEmployeeManage) && !requirePermission(w, scope, permEmployeePrivate) {
			return
		}
		empID = &id
		tenant = scope.TenantID // an employee preview always reads the caller's own staff
	}
	key := templateKey(r)
	body, in, err := h.renderer().template(r.Context(), tenant, key, empID, r.URL.Query().Get("role"))
	if err != nil {
		h.fail(w, err, "render the template")
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" || format == doctemplates.FormatHTML {
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "title": in.DocumentTitle(), "html": body})
		return
	}
	if wordExportRefused(w, r, scope.TenantID, format) {
		return
	}
	file, mime, err := exportDocument(format, in, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "format must be html, pdf or docx")
		return
	}
	streamDownload(w, file, mime, safeFilename(in.DocumentTitle(), format))
}
