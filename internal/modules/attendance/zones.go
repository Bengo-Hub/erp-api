package attendance

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authoutlet"
	"github.com/Bengo-Hub/erp-api/internal/ent/companysettings"
)

// tenantZones resolves the time zone for an outlet of one tenant: the outlet's own zone, else
// the company zone, else Africa/Nairobi. Loaded once per request or batch (two queries).
type tenantZones struct {
	fallback *time.Location
	outlets  map[uuid.UUID]*time.Location
}

// CompanyZone is the time zone a company works in: the one of its company settings, else
// Africa/Nairobi. The zone is usable even when reading the settings fails.
func CompanyZone(ctx context.Context, orm *ent.Client, tenantID uuid.UUID) (*time.Location, error) {
	zone, _ := time.LoadLocation(defaultZone)
	name, err := orm.CompanySettings.Query().Where(companysettings.TenantID(tenantID)).
		Select(companysettings.FieldTimezone).Limit(1).Strings(ctx)
	if err != nil || len(name) == 0 || name[0] == "" {
		return zone, err
	}
	if loc, err := time.LoadLocation(name[0]); err == nil {
		zone = loc
	}
	return zone, nil
}

// loadZones reads the company zone and every outlet zone of the tenant.
func (s *Service) loadZones(ctx context.Context, tenantID uuid.UUID) (*tenantZones, error) {
	zone, err := CompanyZone(ctx, s.orm, tenantID)
	if err != nil {
		return nil, err
	}
	z := &tenantZones{fallback: zone, outlets: map[uuid.UUID]*time.Location{}}
	outlets, err := s.orm.AuthOutlet.Query().Where(authoutlet.TenantID(tenantID)).
		Select(authoutlet.FieldID, authoutlet.FieldTimezone).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range outlets {
		if o.Timezone == "" {
			continue
		}
		if loc, lerr := time.LoadLocation(o.Timezone); lerr == nil {
			z.outlets[o.ID] = loc
		}
	}
	return z, nil
}

// For returns the zone of the first outlet given that has one, else the tenant zone.
func (z *tenantZones) For(outletIDs ...*uuid.UUID) *time.Location {
	for _, id := range outletIDs {
		if id == nil {
			continue
		}
		if loc, ok := z.outlets[*id]; ok {
			return loc
		}
	}
	return z.fallback
}

// Named returns the named IANA zone when it loads, else the outlet chain of For.
func (z *tenantZones) Named(name string, outletIDs ...*uuid.UUID) *time.Location {
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return z.For(outletIDs...)
}
