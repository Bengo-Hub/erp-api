package payrollsettings

import (
	"context"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeyFinalPay is the app setting that holds the rates of a leaver's final pay. The platform's row is
// the default for every company. How part of a month is paid is the general HR setting partial_months.
const KeyFinalPay = "payroll.final_pay"

var finalPaySpec = inherited.Spec[finalpay.Settings]{
	Key: KeyFinalPay, Default: finalpay.DefaultSettings,
	Validate: func(v finalpay.Settings) error { return v.Validate() },
}

// FinalPay is the company's effective final pay rates with the source of each field.
func (s *Service) FinalPay(ctx context.Context, tenantID uuid.UUID) (inherited.Record[finalpay.Settings], error) {
	return finalPaySpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
}

// SaveFinalPay stores a company's (or, for the platform tenant, the platform's) changes.
func (s *Service) SaveFinalPay(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[finalpay.Settings], error) {
	return finalPaySpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
}

// ResetFinalPay drops the company's own rates, so it inherits the platform's again.
func (s *Service) ResetFinalPay(ctx context.Context, tenantID uuid.UUID) (inherited.Record[finalpay.Settings], error) {
	return finalPaySpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
}
