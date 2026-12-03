package main

import (
	"context"
	"testing"

	"github.com/Bengo-Hub/erp-api/internal/modules/rbac"
)

// The server's push names every seeded role exactly as the seed names it (humanize), so auth keeps
// the names the seed's old one-shot push gave them.
func TestSSOCatalogueMatchesSeed(t *testing.T) {
	roles := rbac.SSOCatalogue(context.Background(), nil, nil)
	if len(roles) != len(roleGrants) {
		t.Fatalf("pushed %d roles, seeded %d", len(roles), len(roleGrants))
	}
	for _, r := range roles {
		if _, ok := roleGrants[r.Code]; !ok {
			t.Errorf("%s is pushed but not seeded", r.Code)
		}
		if r.Name != humanize(r.Code) {
			t.Errorf("%s: pushed name %q, seed name %q", r.Code, r.Name, humanize(r.Code))
		}
	}
}
