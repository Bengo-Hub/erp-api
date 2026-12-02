package inherited

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/appsetting"
)

// Where an effective field of a single-record setting came from.
const (
	SourcePlatform = "platform" // the code default or the platform tenant's row
	SourceTenant   = "tenant"   // the company's own override
)

// Record is a single-record setting (one JSON object per kind, such as the officer pay policy)
// resolved for a company: the code default overlaid by the platform row, then by the company's
// override. Each stored row holds only the fields it changes.
type Record[T any] struct {
	Value T `json:"value"`
	// Sources maps each JSON field name to SourcePlatform or SourceTenant.
	Sources map[string]string `json:"sources"`
	// Customised is true when the company has at least one field of its own.
	Customised bool `json:"customised"`
}

// Fields reads a stored single-record row as its changed fields. A missing row is empty.
func Fields(ctx context.Context, c *ent.Client, tenantID uuid.UUID, key string) (map[string]json.RawMessage, error) {
	return Load[json.RawMessage](ctx, c, tenantID, key)
}

// Overlay applies the platform fields then the tenant fields on top of def and reports where each
// field came from. Unknown field names in a stored row are ignored by the decode into T.
func Overlay[T any](def T, platform, tenant map[string]json.RawMessage) (Record[T], error) {
	raw, err := json.Marshal(def)
	if err != nil {
		return Record[T]{}, err
	}
	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &merged); err != nil {
		return Record[T]{}, err
	}
	sources := make(map[string]string, len(merged))
	for k := range merged {
		sources[k] = SourcePlatform
	}
	for k, v := range platform {
		if _, ok := merged[k]; ok {
			merged[k] = v
		}
	}
	customised := false
	for k, v := range tenant {
		if _, ok := merged[k]; ok {
			merged[k] = v
			sources[k] = SourceTenant
			customised = true
		}
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return Record[T]{}, err
	}
	var val T
	if err := json.Unmarshal(out, &val); err != nil {
		return Record[T]{}, fmt.Errorf("decode merged setting: %w", err)
	}
	return Record[T]{Value: val, Sources: sources, Customised: customised}, nil
}

// Diff returns the fields of next that differ from base (compared as JSON), which is what a
// company's override stores: a field set back to the platform value stops being an override.
func Diff[T any](base, next T) (map[string]json.RawMessage, error) {
	var a, b map[string]json.RawMessage
	ra, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	rb, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(ra, &a); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(rb, &b); err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for k, v := range b {
		if string(a[k]) != string(v) {
			out[k] = v
		}
	}
	return out, nil
}

// Delete removes a company's row of one kind (the Reset of an inherited setting). Deleting a
// missing row is not an error.
func Delete(ctx context.Context, c *ent.Client, tenantID uuid.UUID, key string) error {
	if _, err := c.AppSetting.Delete().Where(appsetting.TenantID(tenantID), appsetting.AppKey(key)).Exec(ctx); err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	return nil
}
