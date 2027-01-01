// Package business holds the settings of a company. Branding belongs to auth-api, tax rates to payroll
// and document numbers to docs/sequence.
package business

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/companysettings"
)

// Service reads and saves company settings.
type Service struct{ orm *ent.Client }

func NewService(orm *ent.Client) *Service { return &Service{orm: orm} }

// SettingsInput is the upsert payload for a tenant's company settings.
type SettingsInput struct {
	LegalName               string
	KRAPin                  string
	NSSFEmployerNo          string
	SHIFEmployerNo          string
	ContactEmail            string
	ContactPhone            string
	PostalAddress           string
	PhysicalAddress         string
	FinancialYearStartMonth int
	DefaultCurrency         string
	Timezone                string
	DateFormat              string
	TimeFormat              string
}

// GetSettings returns the tenant's company settings (or ent.NotFound when unset).
func (s *Service) GetSettings(ctx context.Context, tenantID uuid.UUID) (*ent.CompanySettings, error) {
	return s.orm.CompanySettings.Query().Where(companysettings.TenantID(tenantID)).Only(ctx)
}

// UpsertSettings creates or updates the tenant's single company-settings row.
func (s *Service) UpsertSettings(ctx context.Context, tenantID uuid.UUID, in SettingsInput) (*ent.CompanySettings, error) {
	if in.FinancialYearStartMonth < 0 || in.FinancialYearStartMonth > 12 {
		return nil, fmt.Errorf("business: financial_year_start_month must be 0-12")
	}
	existing, err := s.orm.CompanySettings.Query().Where(companysettings.TenantID(tenantID)).Only(ctx)
	if ent.IsNotFound(err) {
		b := s.orm.CompanySettings.Create().
			SetTenantID(tenantID).
			SetLegalName(in.LegalName).SetKraPin(in.KRAPin).
			SetNssfEmployerNo(in.NSSFEmployerNo).SetShifEmployerNo(in.SHIFEmployerNo).
			SetContactEmail(in.ContactEmail).SetContactPhone(in.ContactPhone).
			SetPostalAddress(in.PostalAddress).SetPhysicalAddress(in.PhysicalAddress)
		if in.FinancialYearStartMonth > 0 {
			b = b.SetFinancialYearStartMonth(in.FinancialYearStartMonth)
		}
		if in.DefaultCurrency != "" {
			b = b.SetDefaultCurrency(in.DefaultCurrency)
		}
		if in.Timezone != "" {
			b = b.SetTimezone(in.Timezone)
		}
		if in.DateFormat != "" {
			b = b.SetDateFormat(in.DateFormat)
		}
		if in.TimeFormat != "" {
			b = b.SetTimeFormat(in.TimeFormat)
		}
		row, cerr := b.Save(ctx)
		if cerr != nil {
			return nil, fmt.Errorf("business: create settings: %w", cerr)
		}
		return row, nil
	}
	if err != nil {
		return nil, fmt.Errorf("business: load settings: %w", err)
	}
	u := existing.Update().
		SetLegalName(in.LegalName).SetKraPin(in.KRAPin).
		SetNssfEmployerNo(in.NSSFEmployerNo).SetShifEmployerNo(in.SHIFEmployerNo).
		SetContactEmail(in.ContactEmail).SetContactPhone(in.ContactPhone).
		SetPostalAddress(in.PostalAddress).SetPhysicalAddress(in.PhysicalAddress)
	if in.FinancialYearStartMonth > 0 {
		u = u.SetFinancialYearStartMonth(in.FinancialYearStartMonth)
	}
	if in.DefaultCurrency != "" {
		u = u.SetDefaultCurrency(in.DefaultCurrency)
	}
	if in.Timezone != "" {
		u = u.SetTimezone(in.Timezone)
	}
	if in.DateFormat != "" {
		u = u.SetDateFormat(in.DateFormat)
	}
	if in.TimeFormat != "" {
		u = u.SetTimeFormat(in.TimeFormat)
	}
	row, uerr := u.Save(ctx)
	if uerr != nil {
		return nil, fmt.Errorf("business: update settings: %w", uerr)
	}
	return row, nil
}
