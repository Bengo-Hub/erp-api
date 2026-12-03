package rbac

import (
	"context"
	"strings"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/role"
	"github.com/Bengo-Hub/erp-api/internal/rolesync"
)

// ServiceTag is erp's service name and role scope in auth-api's role registry.
const ServiceTag = "erp"

// SSOCatalogue is the role catalogue erp-api pushes to auth-api's POST /api/v1/s2s/roles/sync
// (internal/rolesync) as one complete catalogue: every built-in role (the roles cmd/seed creates;
// its test keeps the two lists equal) under its code and its seed name, scope erp, as the seed's
// one-shot push sent them. Each role now also carries the permission codes of its global row as the
// seed wrote them. Auth only records them. A failed read is reported through onErr and the roles
// are pushed without permissions, so the push itself is never lost. A company's own roles stay in
// erp.
func SSOCatalogue(ctx context.Context, client *ent.Client, onErr func(error)) []rolesync.Role {
	perms := map[string][]string{}
	if client != nil {
		rows, err := client.Role.Query().
			Where(role.RoleCodeIn(builtInRoleCodes...), role.TenantIDIsNil()).
			WithPermissions().
			All(ctx)
		if err != nil {
			if onErr != nil {
				onErr(err)
			}
		} else {
			for _, r := range rows {
				for _, p := range r.Edges.Permissions {
					perms[r.RoleCode] = append(perms[r.RoleCode], p.PermissionCode)
				}
			}
		}
	}
	return ssoCatalogueFrom(perms)
}

// ssoCatalogueFrom builds the catalogue from the built-in codes and each code's permission codes.
func ssoCatalogueFrom(perms map[string][]string) []rolesync.Role {
	out := make([]rolesync.Role, 0, len(builtInRoleCodes))
	for _, code := range builtInRoleCodes {
		out = append(out, rolesync.Role{Code: code, Name: seedRoleName(code), Scope: ServiceTag, Permissions: perms[code]})
	}
	return out
}

// seedRoleName is the name cmd/seed gives a role: the code with "." and "_" as spaces and each word
// capitalised, e.g. "hr_manager" -> "Hr Manager".
func seedRoleName(code string) string {
	words := strings.Fields(strings.NewReplacer(".", " ", "_", " ").Replace(code))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}
