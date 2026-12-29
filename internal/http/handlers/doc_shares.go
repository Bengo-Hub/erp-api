package handlers

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/platform/media"
)

// PublicSharePath is where a share link is served (no auth), relative to the API host.
const PublicSharePath = "/api/v1/public/docs/"

// DocSharesHandler creates, lists and revokes share links (authenticated, /hrm/shares) and serves
// them publicly (/api/v1/public/docs/{token}, no auth, link-only access).
type DocSharesHandler struct {
	log   *zap.Logger
	svc   *doctemplates.Service
	emp   *employees.Service
	brd   *platformauth.BrandingClient
	media *media.Store
	// subs gates link creation on the plan feature DocumentSharingFeature (nil: not gated).
	subs featureChecker
}

// DocumentSharingFeature is the subscriptions-api feature code for share links and Word export.
// Templates and contracts themselves are core HR and never plan-gated.
const DocumentSharingFeature = "document_sharing"

// featureChecker is the subscriptions gate (platform/subscriptions.Client.HasFeature, which fails
// open on errors so a pricing-API outage never blocks a paying tenant).
type featureChecker interface {
	HasFeature(ctx context.Context, tenantID uuid.UUID, code string) bool
}

// WithSubscriptions sets the plan gate for share links.
func (h *DocSharesHandler) WithSubscriptions(c featureChecker) *DocSharesHandler {
	h.subs = c
	return h
}

// wordExportGate gates authenticated Word (.docx) downloads of contracts and templates on the same
// plan feature as share links (SetDocumentSharingGate at startup; nil: not gated). PDF stays core.
var wordExportGate featureChecker

// SetDocumentSharingGate sets the plan gate for Word downloads (the subscriptions client).
func SetDocumentSharingGate(c featureChecker) { wordExportGate = c }

// wordExportRefused answers 403 feature_not_in_plan when format is docx and the tenant's plan lacks
// document sharing. It answers true after writing the refusal.
func wordExportRefused(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID, format string) bool {
	if format != doctemplates.FormatDOCX || wordExportGate == nil || wordExportGate.HasFeature(r.Context(), tenantID, DocumentSharingFeature) {
		return false
	}
	writeError(w, http.StatusForbidden, "feature_not_in_plan", "Word downloads are not included in your plan. Download the PDF, or upgrade to export Word documents.")
	return true
}

// sharingAllowed reports whether the tenant's plan includes document sharing.
func (h *DocSharesHandler) sharingAllowed(ctx context.Context, tenantID uuid.UUID) bool {
	return h.subs == nil || h.subs.HasFeature(ctx, tenantID, DocumentSharingFeature)
}

func NewDocSharesHandler(log *zap.Logger, svc *doctemplates.Service, emp *employees.Service, branding *platformauth.BrandingClient, m *media.Store) *DocSharesHandler {
	return &DocSharesHandler{log: log.Named("docshares"), svc: svc, emp: emp, brd: branding, media: m}
}

// RegisterRoutes mounts the authenticated share management routes.
func (h *DocSharesHandler) RegisterRoutes(r chi.Router) {
	r.Route("/hrm/shares", func(sr chi.Router) {
		sr.Get("/", h.List)
		sr.Post("/", h.Create)
		sr.Delete("/{id}", h.Revoke)
	})
}

// RegisterPublicRoutes mounts the unauthenticated share view under /api/v1/public.
func (h *DocSharesHandler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/docs/{token}", h.Public)
}

func (h *DocSharesHandler) renderer() docRenderer {
	return docRenderer{emp: h.emp, tpl: h.svc, branding: h.brd}
}

// shareGuard names the permission family that guards a target type's links: the same family
// that views or manages the document itself.
type shareGuard int

const (
	shareGuardUnknown shareGuard = iota
	shareGuardEmployee
	shareGuardBusiness
)

func shareGuardOf(targetType string) shareGuard {
	switch targetType {
	case doctemplates.TargetContract, doctemplates.TargetEmployeeDocument:
		return shareGuardEmployee
	case doctemplates.TargetDocumentTemplate:
		return shareGuardBusiness
	}
	return shareGuardUnknown
}

// requireSharePermission checks the permission needed to see (manage=false) or to create or
// revoke (manage=true) links of a guard. Each branch passes a constant so the permission audit
// in cmd/seed can read it. An unknown target type has no permission, so only the platform
// owner, a superuser or a service passes, as before.
func requireSharePermission(w http.ResponseWriter, scope RequestScope, g shareGuard, manage bool) bool {
	switch {
	case g == shareGuardEmployee && manage:
		return requirePermission(w, scope, permEmployeeManage)
	case g == shareGuardEmployee:
		return hasPermission(scope, permEmployeeManage) || requirePermission(w, scope, permEmployeePrivate)
	case g == shareGuardBusiness && manage:
		return requirePermission(w, scope, permBusinessManage)
	case g == shareGuardBusiness:
		return requirePermission(w, scope, permBusinessView)
	}
	if c := scope.Claims; c != nil && (c.IsPlatformOwner || c.IsSuperuser() || c.TrustedService()) {
		return true
	}
	writeError(w, http.StatusForbidden, "forbidden", "missing permission for this share target")
	return false
}

type shareBody struct {
	TargetType string            `json:"target_type"`
	TargetID   string            `json:"target_id"`
	EmployeeID *uuid.UUID        `json:"employee_id"`
	Params     map[string]string `json:"params"`
	Formats    []string          `json:"formats"`
	ExpiresAt  *time.Time        `json:"expires_at"`
	// ExpiresInDays is an alternative to expires_at; 0 with no_expiry=false uses the default.
	ExpiresInDays int  `json:"expires_in_days"`
	NoExpiry      bool `json:"no_expiry"`
}

type shareView struct {
	*ent.DocumentShare
	Active bool   `json:"active"`
	Path   string `json:"path,omitempty"`
	Token  string `json:"token,omitempty"`
}

func viewShare(s *ent.DocumentShare) shareView {
	return shareView{DocumentShare: s, Active: doctemplates.ShareLive(s, time.Now())}
}

// checkTarget confirms the target belongs to the caller's company.
func (h *DocSharesHandler) checkTarget(ctx context.Context, tenantID uuid.UUID, b *shareBody) error {
	switch b.TargetType {
	case doctemplates.TargetContract:
		id, err := uuid.Parse(b.TargetID)
		if err != nil {
			return errors.New("target_id must be the employee id")
		}
		if _, err := h.emp.Get(ctx, tenantID, id); err != nil {
			return err
		}
		b.EmployeeID = &id
	case doctemplates.TargetEmployeeDocument:
		id, err := uuid.Parse(b.TargetID)
		if err != nil || b.EmployeeID == nil {
			return errors.New("target_id (document id) and employee_id are required")
		}
		if _, err := h.emp.GetDocument(ctx, tenantID, *b.EmployeeID, id); err != nil {
			return err
		}
	case doctemplates.TargetDocumentTemplate:
		if !doctemplates.ValidKey(b.TargetID) {
			return errors.New("unknown template")
		}
		if b.EmployeeID != nil {
			if _, err := h.emp.Get(ctx, tenantID, *b.EmployeeID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Create makes a share link and returns its raw token once.
func (h *DocSharesHandler) Create(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	var b shareBody
	if !decodeJSONLimited(w, r, &b) {
		return
	}
	guard := shareGuardOf(b.TargetType)
	if guard == shareGuardUnknown {
		writeError(w, http.StatusBadRequest, "bad_request", "target_type must be contract, employee_document or document_template")
		return
	}
	if !requireSharePermission(w, scope, guard, true) {
		return
	}
	if !h.sharingAllowed(r.Context(), scope.TenantID) {
		writeError(w, http.StatusForbidden, "feature_not_in_plan", "Share links are not included in your plan. Upgrade to share documents by link.")
		return
	}
	if err := h.checkTarget(r.Context(), scope.TenantID, &b); err != nil {
		if ent.IsNotFound(err) {
			writeError(w, http.StatusNotFound, "not_found", "document not found")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	expires := b.ExpiresAt
	if expires == nil && b.ExpiresInDays > 0 {
		t := time.Now().Add(time.Duration(b.ExpiresInDays) * 24 * time.Hour)
		expires = &t
	}
	in := doctemplates.ShareInput{TargetType: b.TargetType, TargetID: b.TargetID, EmployeeID: b.EmployeeID,
		Params: b.Params, Formats: b.Formats, ExpiresAt: expires, NoExpiry: b.NoExpiry}
	if scope.UserID != uuid.Nil {
		uid := scope.UserID
		in.CreatedBy = &uid
	}
	cs, err := h.svc.CreateShare(r.Context(), scope.TenantID, in)
	if errors.Is(err, doctemplates.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "bad_request", strings.TrimPrefix(err.Error(), doctemplates.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		h.log.Error("create share", zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to create the share link")
		return
	}
	v := viewShare(cs.Share)
	v.Token, v.Path = cs.Token, PublicSharePath+cs.Token
	writeJSON(w, http.StatusCreated, v)
}

// List returns a target's links (?target_type=&target_id=), revoked and expired included.
func (h *DocSharesHandler) List(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	tt, tid := r.URL.Query().Get("target_type"), r.URL.Query().Get("target_id")
	guard := shareGuardOf(tt)
	if guard == shareGuardUnknown || tid == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "target_type and target_id are required")
		return
	}
	if !requireSharePermission(w, scope, guard, false) {
		return
	}
	rows, err := h.svc.ListShares(r.Context(), scope.TenantID, tt, tid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list share links")
		return
	}
	out := make([]shareView, 0, len(rows))
	for _, s := range rows {
		out = append(out, viewShare(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": out})
}

// Revoke stops a link from working.
func (h *DocSharesHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	scope, ok := scopeFromRequest(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	row, err := h.svc.GetShare(r.Context(), scope.TenantID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "share link not found")
		return
	}
	if !requireSharePermission(w, scope, shareGuardOf(row.TargetType), true) {
		return
	}
	row, err = h.svc.RevokeShare(r.Context(), scope.TenantID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to revoke the share link")
		return
	}
	writeJSON(w, http.StatusOK, viewShare(row))
}

// publicHeaders keep a shared document out of search engines, caches and referrers, and stop
// any script in an authored body from running.
func publicHeaders(w http.ResponseWriter) {
	hd := w.Header()
	hd.Set("X-Robots-Tag", "noindex, nofollow")
	hd.Set("Cache-Control", "private, no-store")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src https: data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
}

func publicNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("This link is not valid. Ask the sender for a new one.\n"))
}

// Public serves a share link: GET /api/v1/public/docs/{token} renders the HTML view;
// ?format=pdf or ?format=docx downloads. Unknown, revoked and expired links all answer the same
// 404. An uploaded document streams its original file.
func (h *DocSharesHandler) Public(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	token := chi.URLParam(r, "token")
	share, err := h.svc.ResolveShare(r.Context(), token)
	if err != nil {
		publicNotFound(w)
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" {
		format = doctemplates.FormatHTML
	}
	download := r.URL.Query().Get("download") == "true"
	ctx := r.Context()
	tenant := share.TenantID

	if share.TargetType == doctemplates.TargetEmployeeDocument {
		if !h.serveUpload(w, r, share, download) {
			publicNotFound(w)
			return
		}
		h.countAccess(share.ID)
		return
	}
	if !doctemplates.ShareAllows(share, format) {
		publicNotFound(w)
		return
	}

	var body string
	var in employees.ContractTermsInput
	switch share.TargetType {
	case doctemplates.TargetContract:
		id, perr := uuid.Parse(share.TargetID)
		if perr != nil {
			publicNotFound(w)
			return
		}
		emp, gerr := h.emp.Get(ctx, tenant, id)
		if gerr != nil {
			publicNotFound(w)
			return
		}
		body, in, _, err = h.renderer().contract(ctx, tenant, emp, share.Params["type"], share.Params["role"])
	case doctemplates.TargetDocumentTemplate:
		body, in, err = h.renderer().template(ctx, tenant, share.TargetID, share.EmployeeID, share.Params["role"])
	default:
		publicNotFound(w)
		return
	}
	if err != nil {
		h.log.Warn("public share render", zap.String("share", share.ID.String()), zap.Error(err))
		publicNotFound(w)
		return
	}

	h.countAccess(share.ID)
	if format == doctemplates.FormatHTML {
		var links [][2]string
		base := PublicSharePath + token
		if doctemplates.ShareAllows(share, doctemplates.FormatPDF) {
			links = append(links, [2]string{"Download PDF", base + "?format=pdf&download=true"})
		}
		if doctemplates.ShareAllows(share, doctemplates.FormatDOCX) {
			links = append(links, [2]string{"Download Word", base + "?format=docx"})
		}
		page := documentPage(in, body, links)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(page))
		return
	}
	file, mime, err := exportDocument(format, in, body)
	if err != nil {
		h.log.Error("public share export", zap.String("format", format), zap.Error(err))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to generate the document")
		return
	}
	// A Word file always downloads; a PDF previews in the browser unless download=true.
	sendDocument(w, file, mime, safeFilename(in.DocumentTitle(), format), format == doctemplates.FormatPDF && !download)
}

// serveUpload streams an uploaded employee document through the private media store, after the
// token check, so the file never needs a public storage URL.
func (h *DocSharesHandler) serveUpload(w http.ResponseWriter, r *http.Request, share *ent.DocumentShare, download bool) bool {
	if share.EmployeeID == nil || h.media == nil || !h.media.Enabled() {
		return false
	}
	docID, err := uuid.Parse(share.TargetID)
	if err != nil {
		return false
	}
	doc, err := h.emp.GetDocument(r.Context(), share.TenantID, *share.EmployeeID, docID)
	if err != nil || doc.FileURL == nil || *doc.FileURL == "" {
		return false
	}
	data, mime, err := h.media.Get(r.Context(), *doc.FileURL)
	if err != nil {
		return false
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	ext := strings.TrimPrefix(filepath.Ext(*doc.FileURL), ".")
	if ext == "" {
		ext = "bin"
	}
	inline := !download && (mime == "application/pdf" || strings.HasPrefix(mime, "image/"))
	sendDocument(w, data, mime, safeFilename(doc.Title, strings.ToLower(ext)), inline)
	return true
}

// countAccess records a view without holding up the response.
func (h *DocSharesHandler) countAccess(id uuid.UUID) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.svc.RecordAccess(ctx, id); err != nil {
			h.log.Warn("share access count", zap.Error(err))
		}
	}()
}
