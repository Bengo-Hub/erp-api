package inherited

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/httpware/settings"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// ErrUnknownKey is returned for a record that is neither built in nor saved.
var ErrUnknownKey = errors.New("no such record")

// Keyed describes a setting with several records of one kind, each under its own key, such as the
// bank file templates. Every record is inherited field by field like a Spec, and a company can add
// records of its own. All records of one owner share one app_settings row.
type Keyed[T any] struct {
	Key string
	// Defaults are the records in code by key.
	Defaults func() map[string]T
	Validate func(T) error
}

// Item is one record of a Keyed setting as one company sees it.
type Item[T any] struct {
	Key string `json:"key"`
	// Inherited is true when a record stays after a reset. A record that its owner added is deleted
	// by a reset.
	Inherited bool `json:"inherited"`
	Record[T]
}

// List returns every record a company can use, in the order of their keys.
func (k Keyed[T]) List(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID) ([]Item[T], error) {
	own, err := Load[settings.Fields](ctx, c, tenantID, k.Key)
	if err != nil {
		return nil, err
	}
	platform := map[string]settings.Fields{}
	if system != uuid.Nil && system != tenantID {
		if platform, err = Load[settings.Fields](ctx, c, system, k.Key); err != nil {
			return nil, err
		}
	}
	defaults := k.Defaults()
	keys := map[string]bool{}
	for key := range defaults {
		keys[key] = true
	}
	for key := range platform {
		keys[key] = true
	}
	for key := range own {
		keys[key] = true
	}
	out := make([]Item[T], 0, len(keys))
	for key := range keys {
		rec, err := settings.Overlay(defaults[key], platform[key], own[key])
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", k.Key, key, err)
		}
		_, builtIn := defaults[key]
		_, fromPlatform := platform[key]
		out = append(out, Item[T]{Key: key, Inherited: builtIn || fromPlatform, Record: rec})
	}
	slices.SortFunc(out, func(a, b Item[T]) int {
		if a.Key < b.Key {
			return -1
		}
		return 1
	})
	return out, nil
}

// Find returns one record, or ErrUnknownKey.
func (k Keyed[T]) Find(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID, key string) (Item[T], error) {
	items, err := k.List(ctx, c, system, tenantID)
	if err != nil {
		return Item[T]{}, err
	}
	for _, it := range items {
		if it.Key == key {
			return it, nil
		}
	}
	return Item[T]{}, ErrUnknownKey
}

// Save applies a partial JSON patch to a record that exists and stores only what differs from the
// inherited one.
func (k Keyed[T]) Save(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID, key string, patch []byte) (Record[T], error) {
	if _, err := k.Find(ctx, c, system, tenantID, key); err != nil {
		return Record[T]{}, err
	}
	return k.spec(key).Customise(ctx, keyedRow{appSettings{c, system}, key}, owner(system, tenantID), patch)
}

// Add stores a new record of the company under a new key.
func (k Keyed[T]) Add(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID, value T) (Item[T], error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return Item[T]{}, err
	}
	key := uuid.NewString()
	rec, err := k.spec(key).Customise(ctx, keyedRow{appSettings{c, system}, key}, owner(system, tenantID), raw)
	return Item[T]{Key: key, Record: rec}, err
}

// Reset drops the company's changes to a record, or the whole record when the company added it.
func (k Keyed[T]) Reset(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID, key string) (Record[T], error) {
	return k.spec(key).Reset(ctx, keyedRow{appSettings{c, system}, key}, owner(system, tenantID))
}

func (k Keyed[T]) spec(key string) settings.Spec[T] {
	return settings.Spec[T]{Key: k.Key, Validate: k.Validate, Default: func() T { return k.Defaults()[key] }}
}

// keyedRow is the settings.Store of one record inside the shared row.
type keyedRow struct {
	appSettings
	key string
}

func (s keyedRow) Load(ctx context.Context, key string, tenantID uuid.UUID) (platform, tenant settings.Fields, err error) {
	if s.system != uuid.Nil {
		all, err := Load[settings.Fields](ctx, s.c, s.system, key)
		if err != nil {
			return nil, nil, err
		}
		platform = all[s.key]
	}
	if tenantID != settings.Platform {
		all, err := Load[settings.Fields](ctx, s.c, tenantID, key)
		if err != nil {
			return nil, nil, err
		}
		tenant = all[s.key]
	}
	return platform, tenant, nil
}

func (s keyedRow) Save(ctx context.Context, key, _ string, tenantID uuid.UUID, fields settings.Fields) error {
	all, err := Load[settings.Fields](ctx, s.c, s.row(tenantID), key)
	if err != nil {
		return err
	}
	all[s.key] = fields
	return Save(ctx, s.c, s.row(tenantID), key, all)
}

func (s keyedRow) Delete(ctx context.Context, key string, tenantID uuid.UUID) error {
	all, err := Load[settings.Fields](ctx, s.c, s.row(tenantID), key)
	if err != nil {
		return err
	}
	if _, ok := all[s.key]; !ok {
		return nil
	}
	delete(all, s.key)
	if len(all) == 0 {
		return Delete(ctx, s.c, s.row(tenantID), key)
	}
	return Save(ctx, s.c, s.row(tenantID), key, all)
}
