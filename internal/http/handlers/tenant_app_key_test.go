package handlers

import (
	"testing"

	authclient "github.com/Bengo-Hub/shared-auth-client"
)

// 24 December 2026: every App key is a service caller, a tenant's own included, so the service
// shortcut in hasPermission gave The Nook's site key every erp permission. Only an internal
// service or a platform key keeps it.
func TestTenantAppKeyHasNoServiceShortcut(t *testing.T) {
	tenantApp := &authclient.Claims{TenantID: "t-urban", ServiceName: "tenant", IsService: true, IsTenantApp: true, Roles: []string{"service"}}
	if hasPermission(RequestScope{Claims: tenantApp}, "erp.payroll.view") {
		t.Fatal("a tenant's App key must not pass every permission")
	}
	internal := &authclient.Claims{ServiceName: "projects-api", IsService: true}
	if !hasPermission(RequestScope{Claims: internal}, "erp.payroll.view") {
		t.Fatal("an internal service keeps its shortcut")
	}
	platform := &authclient.Claims{ServiceName: "platform", IsService: true, IsPlatformOwner: true, Roles: []string{"superuser", "service"}}
	if !hasPermission(RequestScope{Claims: platform}, "erp.payroll.view") {
		t.Fatal("a platform key keeps its shortcut")
	}
}
