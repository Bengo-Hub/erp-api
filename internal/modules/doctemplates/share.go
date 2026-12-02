package doctemplates

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/documentshare"
)

// Share target types.
const (
	TargetContract         = "contract"
	TargetEmployeeDocument = "employee_document"
	TargetDocumentTemplate = "document_template"
)

// Share formats.
const (
	FormatHTML = "html"
	FormatPDF  = "pdf"
	FormatDOCX = "docx"
)

// ErrShareNotFound covers an unknown, revoked and expired link alike, so a caller cannot tell
// which.
var ErrShareNotFound = errors.New("share link not found")

// ShareInput describes a new share link.
type ShareInput struct {
	TargetType string
	TargetID   string
	EmployeeID *uuid.UUID
	Params     map[string]string
	Formats    []string
	// ExpiresAt nil uses the company's default expiry (inherited setting); NoExpiry overrides it.
	ExpiresAt *time.Time
	NoExpiry  bool
	CreatedBy *uuid.UUID
}

// CreatedShare is a new link with its raw token, which is never stored or shown again.
type CreatedShare struct {
	Share *ent.DocumentShare `json:"share"`
	Token string             `json:"token"`
}

// validFormats returns the allowed formats for a target, defaulting to every format it supports.
// An uploaded document is served as its original file only.
func validFormats(target string, in []string) ([]string, error) {
	if target == TargetEmployeeDocument {
		return []string{"file"}, nil
	}
	all := []string{FormatHTML, FormatPDF, FormatDOCX}
	if len(in) == 0 {
		return all, nil
	}
	var out []string
	for _, f := range in {
		if !slices.Contains(all, f) {
			return nil, fmt.Errorf("%w: unknown format %q", ErrInvalid, f)
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, nil
}

// HashToken is the stored form of a share token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newToken returns 32 random bytes, base64url without padding (43 characters).
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateShare stores a new link for one document of the tenant and returns its raw token.
func (s *Service) CreateShare(ctx context.Context, tenantID uuid.UUID, in ShareInput) (*CreatedShare, error) {
	switch in.TargetType {
	case TargetContract, TargetEmployeeDocument, TargetDocumentTemplate:
	default:
		return nil, fmt.Errorf("%w: unknown target_type %q", ErrInvalid, in.TargetType)
	}
	if in.TargetID == "" {
		return nil, fmt.Errorf("%w: target_id is required", ErrInvalid)
	}
	formats, err := validFormats(in.TargetType, in.Formats)
	if err != nil {
		return nil, err
	}
	expires := in.ExpiresAt
	if expires != nil && !expires.After(time.Now()) {
		return nil, fmt.Errorf("%w: expires_at must be in the future", ErrInvalid)
	}
	if expires == nil && !in.NoExpiry {
		if set, err := s.Sharing(ctx, tenantID); err == nil && set.Value.DefaultExpiryDays > 0 {
			t := time.Now().Add(time.Duration(set.Value.DefaultExpiryDays) * 24 * time.Hour)
			expires = &t
		}
	}
	token, err := newToken()
	if err != nil {
		return nil, fmt.Errorf("share token: %w", err)
	}
	c := s.orm.DocumentShare.Create().
		SetTenantID(tenantID).SetTargetType(in.TargetType).SetTargetID(in.TargetID).
		SetTokenHash(HashToken(token)).SetAllowedFormats(formats).
		SetNillableEmployeeID(in.EmployeeID).SetNillableExpiresAt(expires).SetNillableCreatedBy(in.CreatedBy)
	if len(in.Params) > 0 {
		c.SetParams(in.Params)
	}
	row, err := c.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("create share: %w", err)
	}
	return &CreatedShare{Share: row, Token: token}, nil
}

// ListShares lists a target's links, newest first, including revoked and expired ones.
func (s *Service) ListShares(ctx context.Context, tenantID uuid.UUID, targetType, targetID string) ([]*ent.DocumentShare, error) {
	return s.orm.DocumentShare.Query().
		Where(documentshare.TenantID(tenantID), documentshare.TargetType(targetType), documentshare.TargetID(targetID)).
		Order(ent.Desc(documentshare.FieldCreatedAt)).All(ctx)
}

// GetShare returns one of the tenant's links.
func (s *Service) GetShare(ctx context.Context, tenantID, id uuid.UUID) (*ent.DocumentShare, error) {
	return s.orm.DocumentShare.Query().Where(documentshare.ID(id), documentshare.TenantID(tenantID)).Only(ctx)
}

// RevokeShare stops a link from working. Revoking twice is not an error.
func (s *Service) RevokeShare(ctx context.Context, tenantID, id uuid.UUID) (*ent.DocumentShare, error) {
	row, err := s.orm.DocumentShare.Query().Where(documentshare.ID(id), documentshare.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	if row.RevokedAt != nil {
		return row, nil
	}
	return row.Update().SetRevokedAt(time.Now()).Save(ctx)
}

// ResolveShare finds the live link of a raw token. Unknown, revoked and expired tokens all return
// ErrShareNotFound.
func (s *Service) ResolveShare(ctx context.Context, token string) (*ent.DocumentShare, error) {
	if len(token) < 32 || len(token) > 128 {
		return nil, ErrShareNotFound
	}
	h := HashToken(token)
	row, err := s.orm.DocumentShare.Query().Where(documentshare.TokenHash(h)).Only(ctx)
	if err != nil {
		return nil, ErrShareNotFound
	}
	if subtle.ConstantTimeCompare([]byte(row.TokenHash), []byte(h)) != 1 {
		return nil, ErrShareNotFound
	}
	if !ShareLive(row, time.Now()) {
		return nil, ErrShareNotFound
	}
	return row, nil
}

// ShareLive reports whether a link still works at now.
func ShareLive(row *ent.DocumentShare, now time.Time) bool {
	if row.RevokedAt != nil {
		return false
	}
	return row.ExpiresAt == nil || now.Before(*row.ExpiresAt)
}

// ShareAllows reports whether a link may serve a format.
func ShareAllows(row *ent.DocumentShare, format string) bool {
	return slices.Contains(row.AllowedFormats, format)
}

// RecordAccess counts one view of a link. Callers run it off the request path.
func (s *Service) RecordAccess(ctx context.Context, id uuid.UUID) error {
	return s.orm.DocumentShare.UpdateOneID(id).AddAccessCount(1).SetLastAccessedAt(time.Now()).Exec(ctx)
}
