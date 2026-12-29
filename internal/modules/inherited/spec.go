package inherited

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// ErrInvalid wraps a validation failure of a setting (the handlers answer 400).
var ErrInvalid = errors.New("invalid setting")

// Spec describes one single-record setting: the AppSetting key it is stored under, the code
// default the platform inherits, and the check a change must pass.
type Spec[T any] struct {
	Key      string
	Default  func() T
	Validate func(T) error
}

// Effective resolves the setting for a company: code default, then platform row, then company row.
// For the platform tenant itself the platform row is the company row; system uuid.Nil means code
// defaults only.
func (sp Spec[T]) Effective(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID) (Record[T], error) {
	var platform map[string]json.RawMessage
	var err error
	if system != uuid.Nil {
		if platform, err = Fields(ctx, c, system, sp.Key); err != nil {
			return Record[T]{}, err
		}
	}
	if tenantID == system {
		return Overlay(sp.Default(), nil, platform)
	}
	own, err := Fields(ctx, c, tenantID, sp.Key)
	if err != nil {
		return Record[T]{}, err
	}
	return Overlay(sp.Default(), platform, own)
}

// Save applies a partial JSON patch to the current effective value and stores only the fields that
// differ from what the company would otherwise inherit (the code default for the platform).
func (sp Spec[T]) Save(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID, patch []byte) (Record[T], error) {
	cur, err := sp.Effective(ctx, c, system, tenantID)
	if err != nil {
		return cur, err
	}
	// A field in the patch replaces the whole field. Decoding straight into the current value would
	// keep old fields of list items the patch leaves out.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(patch, &fields); err != nil {
		return cur, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	changed, err := Overlay(cur.Value, nil, fields)
	if err != nil {
		return cur, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	next := changed.Value
	if err := sp.Validate(next); err != nil {
		return cur, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	base := sp.Default()
	if tenantID != system {
		p, err := sp.Effective(ctx, c, system, system)
		if err != nil {
			return cur, err
		}
		base = p.Value
	}
	diff, err := Diff(base, next)
	if err != nil {
		return cur, err
	}
	if len(diff) == 0 {
		err = Delete(ctx, c, tenantID, sp.Key)
	} else {
		err = Save(ctx, c, tenantID, sp.Key, diff)
	}
	if err != nil {
		return cur, err
	}
	return sp.Effective(ctx, c, system, tenantID)
}

// Reset drops the company's own row, so it inherits the platform's values again.
func (sp Spec[T]) Reset(ctx context.Context, c *ent.Client, system, tenantID uuid.UUID) (Record[T], error) {
	if err := Delete(ctx, c, tenantID, sp.Key); err != nil {
		return Record[T]{}, err
	}
	return sp.Effective(ctx, c, system, tenantID)
}
