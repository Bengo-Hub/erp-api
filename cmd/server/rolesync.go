package main

import (
	"context"

	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/rbac"
	"github.com/Bengo-Hub/erp-api/internal/rolesync"
)

// newRoleSync builds the syncer that pushes erp's role catalogue to auth-api (internal/rolesync):
// in the background at every start, retried with backoff, never blocking. It replaces the one-shot
// push cmd/seed made before the server started. Each push reads the roles' permission codes from
// the global rows the seed wrote (rbac.SSOCatalogue).
func newRoleSync(authURL, apiKey string, orm *ent.Client, log *zap.Logger) *rolesync.Syncer {
	log = log.Named("rolesync")
	return rolesync.New(rolesync.Config{AuthURL: authURL, APIKey: apiKey, Service: rbac.ServiceTag,
		Log: zapRoleSyncLog(log)},
		func(ctx context.Context) ([]rolesync.Role, error) {
			return rbac.SSOCatalogue(ctx, orm, func(err error) {
				log.Warn("role permissions not read; roles pushed without them", zap.Error(err))
			}), nil
		})
}

// zapRoleSyncLog adapts the role sync's log lines to zap.
func zapRoleSyncLog(log *zap.Logger) func(level, msg string, fields map[string]any) {
	return func(level, msg string, fields map[string]any) {
		zf := make([]zap.Field, 0, len(fields))
		for k, v := range fields {
			zf = append(zf, zap.Any(k, v))
		}
		switch level {
		case "error":
			log.Error(msg, zf...)
		case "warn":
			log.Warn(msg, zf...)
		default:
			log.Info(msg, zf...)
		}
	}
}
