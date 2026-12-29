package inherited

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/httpware/settings"
)

// A request that lost its company must not change what every company inherits. No database is
// needed: the change is refused before a row is read.
func TestChangeWithoutCompanyIsRefused(t *testing.T) {
	type rule struct {
		Days int `json:"days"`
	}
	spec := Spec[rule]{Key: "test.rule", Default: func() rule { return rule{Days: 14} }}
	for name, system := range map[string]uuid.UUID{"no platform tenant": uuid.Nil, "platform tenant": uuid.New()} {
		if _, err := spec.Save(context.Background(), nil, system, uuid.Nil, []byte(`{"days":3}`)); !errors.Is(err, settings.ErrNoTenant) {
			t.Errorf("%s: save: %v, want ErrNoTenant", name, err)
		}
		if _, err := spec.Reset(context.Background(), nil, system, uuid.Nil); !errors.Is(err, settings.ErrNoTenant) {
			t.Errorf("%s: reset: %v, want ErrNoTenant", name, err)
		}
	}
}
