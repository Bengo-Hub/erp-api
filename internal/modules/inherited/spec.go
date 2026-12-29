package inherited

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/httpware/settings"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/appsetting"
)

// ErrInvalid wraps a validation failure of a setting (the handlers answer 400).
var ErrInvalid = settings.ErrInvalid

// Record is a single-record setting resolved for a company.
type Record[T any] = settings.Record[T]

// Spec describes one single-record setting (one JSON object per kind, such as the officer pay
// policy). The layering is the shared httpware/settings; here the rows are app_settings, and the
// platform's row belongs to the platform tenant instead of having no tenant.
type Spec[T any] settings.Spec[T]

// Effective resolves the setting for a company: code default, then platform row, then company row.
// system uuid.Nil means no platform tenant, so code defaults and the company row only.
func (sp Spec[T]) Effective(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID) (Record[T], error) {
	return settings.Spec[T](sp).Effective(ctx, appSettings{c, system}, owner(system, tenantID))
}

// Save applies a partial JSON patch and stores only the fields that differ from what the company
// would otherwise inherit (the code default for the platform).
func (sp Spec[T]) Save(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID, patch []byte) (Record[T], error) {
	return settings.Spec[T](sp).Customise(ctx, appSettings{c, system}, owner(system, tenantID), patch)
}

// Reset drops the company's own row, so it inherits the platform's values again.
func (sp Spec[T]) Reset(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID) (Record[T], error) {
	return settings.Spec[T](sp).Reset(ctx, appSettings{c, system}, owner(system, tenantID))
}

// owner marks the platform tenant as the platform. An empty tenant id stays empty, also without a
// platform tenant, and the shared package refuses to change anything for it.
func owner(system, tenantID uuid.UUID) uuid.UUID {
	if tenantID == system && system != uuid.Nil {
		return settings.Platform
	}
	return tenantID
}

// appSettings is the settings.Store over the app_settings table.
type appSettings struct {
	c      *ent.Client
	system uuid.UUID
}

func (s appSettings) row(tenantID uuid.UUID) uuid.UUID {
	if tenantID == settings.Platform {
		return s.system
	}
	return tenantID
}

func (s appSettings) Load(ctx context.Context, key string, tenantID uuid.UUID) (platform, tenant settings.Fields, err error) {
	if s.system != uuid.Nil {
		if platform, err = Load[json.RawMessage](ctx, s.c, s.system, key); err != nil {
			return nil, nil, err
		}
	}
	if tenantID != settings.Platform {
		tenant, err = Load[json.RawMessage](ctx, s.c, tenantID, key)
	}
	return platform, tenant, err
}

func (s appSettings) Save(ctx context.Context, key, _ string, tenantID uuid.UUID, fields settings.Fields) error {
	return Save(ctx, s.c, s.row(tenantID), key, fields)
}

func (s appSettings) Delete(ctx context.Context, key string, tenantID uuid.UUID) error {
	return Delete(ctx, s.c, s.row(tenantID), key)
}

// Delete removes a company's row of one kind (the Reset of an inherited setting). Deleting a
// missing row is not an error.
func Delete(ctx context.Context, c *ent.Client, tenantID uuid.UUID, key string) error {
	if _, err := c.AppSetting.Delete().Where(appsetting.TenantID(tenantID), appsetting.AppKey(key)).Exec(ctx); err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	return nil
}
