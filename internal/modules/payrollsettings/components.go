package payrollsettings

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/appsetting"
	"github.com/Bengo-Hub/erp-api/internal/ent/generalhrsettings"
	"github.com/Bengo-Hub/erp-api/internal/ent/payrollcomponent"
)

// ComponentChoicesKey is the AppSetting key holding a tenant's choices over the platform
// component catalogue: one small record per component code (on or off, and any values the
// tenant set). The platform component rows themselves are never copied per tenant. A tenant's own
// component keeps its values on its row and only who gets it here, under the row's id.
const ComponentChoicesKey = "payroll.components"

// ComponentChoice is a tenant's choice for one component. A nil or empty field follows the
// component's row; a pointer to zero or to an empty text is a value the tenant cleared.
type ComponentChoice struct {
	Active             *bool            `json:"active,omitempty"`
	Title              string           `json:"title,omitempty"`
	Description        *string          `json:"description,omitempty"`
	Amount             *decimal.Decimal `json:"amount,omitempty"`
	Percentage         *decimal.Decimal `json:"percentage,omitempty"`
	PercentOf          string           `json:"percent_of,omitempty"`
	UnitType           string           `json:"unit_type,omitempty"`
	UnitRate           *decimal.Decimal `json:"unit_rate,omitempty"`
	Quantity           *decimal.Decimal `json:"quantity,omitempty"`
	EmployerAmount     *decimal.Decimal `json:"employer_amount,omitempty"`
	EmployerPercentage *decimal.Decimal `json:"employer_percentage,omitempty"`
	RegistrationNo     *string          `json:"registration_no,omitempty"`
	// Months the component applies in, as dates (YYYY-MM-DD).
	EffectiveFrom *string `json:"effective_from,omitempty"`
	EffectiveTo   *string `json:"effective_to,omitempty"`
	// TaxableStatus picks the tenant's tax treatment, e.g. a gratuity paid into a registered
	// pension scheme (gratuity_pension) over the platform's contract gratuity rule.
	TaxableStatus string `json:"taxable_status,omitempty"`
	// AppliesTo is who gets the component: AppliesToEveryone, or empty for the people it is given
	// to on their own page.
	AppliesTo string `json:"applies_to,omitempty"`
}

// customised reports whether the choice changes any value (beyond on or off).
func (c ComponentChoice) customised() bool {
	c.Active = nil
	return c != ComponentChoice{}
}

// ResolvedComponent is one payroll component as a tenant sees it, with the values that apply.
type ResolvedComponent struct {
	Component *ent.PayrollComponent // the platform or tenant row
	Code      string
	Source    string
	// Active is whether the component applies for the tenant.
	Active bool
	// DefaultActive is what Active would be without the tenant's choice.
	DefaultActive bool
	Customised    bool
	ManagedBy     string
	Statutory     bool
	// StatutoryToggle is the engine code of the tenant toggle governing a statutory component.
	StatutoryToggle string

	// The values that apply, the tenant's own over the platform row.
	Title              string
	Description        string
	Amount             decimal.Decimal
	Percentage         decimal.Decimal
	PercentOf          string // PercentOfBasic or PercentOfGross
	UnitType           string // days, hours or pieces for pay by the unit
	UnitRate           decimal.Decimal
	Quantity           decimal.Decimal
	EmployerAmount     decimal.Decimal
	EmployerPercentage decimal.Decimal
	RegistrationNo     string
	EffectiveFrom      *time.Time
	EffectiveTo        *time.Time
	// TaxableStatus is the tax treatment that applies: taxable, nontaxable, gratuity or
	// gratuity_pension.
	TaxableStatus string
	// AppliesTo is AppliesToEveryone or AppliesToChosen (company_wide.go).
	AppliesTo string
}

// choiceKey is the key a platform component's choice is stored under: its code, else its id.
func choiceKey(c *ent.PayrollComponent) string {
	if c.WbCode != nil && *c.WbCode != "" {
		return *c.WbCode
	}
	return c.ID.String()
}

// resolveComponent applies the tenant's choice and statutory toggles to one row.
func resolveComponent(c *ent.PayrollComponent, tenantID, systemTenant uuid.UUID, choices map[string]ComponentChoice, toggles statutoryToggleSet) ResolvedComponent {
	r := ResolvedComponent{
		Component: c, Title: c.Title, Statutory: c.Statutory,
		Amount: c.Amount, Percentage: c.Percentage, PercentOf: percentBase(c.PercentOf),
		UnitType: c.UnitType, UnitRate: c.UnitRate, Quantity: c.Quantity,
		EmployerAmount: c.EmployerAmount, EmployerPercentage: c.EmployerPercentage,
		EffectiveFrom: c.EffectiveFrom, EffectiveTo: c.EffectiveTo,
		TaxableStatus: c.TaxableStatus, AppliesTo: AppliesToChosen,
	}
	if c.Description != nil {
		r.Description = *c.Description
	}
	if c.RegistrationNo != nil {
		r.RegistrationNo = *c.RegistrationNo
	}
	if c.WbCode != nil {
		r.Code = *c.WbCode
	}
	isPlatformRow := systemTenant != uuid.Nil && c.TenantID == systemTenant
	if !isPlatformRow || tenantID == systemTenant {
		r.Source = SourceTenant
		if isPlatformRow {
			r.Source = SourcePlatform
		}
		if it, ok := catalogueByCode[r.Code]; ok && isPlatformRow {
			r.ManagedBy = it.ManagedBy
		}
		r.Active, r.DefaultActive = c.IsActive, c.IsActive
		if !isPlatformRow && choices[c.ID.String()].AppliesTo == AppliesToEveryone {
			r.AppliesTo = AppliesToEveryone
		}
		return r
	}
	r.Source = SourcePlatform
	if it, ok := catalogueByCode[r.Code]; ok {
		r.ManagedBy = it.ManagedBy
	}
	// Default: statutory and module-managed components are on, the rest are opt-in. A platform
	// row switched off by the platform owner is off for everyone.
	r.DefaultActive = c.IsActive && (c.Statutory || r.ManagedBy != "")
	r.Active = r.DefaultActive
	if comp, ok := statutoryToggleOf[r.Code]; ok && c.Statutory {
		r.StatutoryToggle = comp
		r.Active = c.IsActive && toggles.enabled(comp)
		return r
	}
	ch, ok := choices[choiceKey(c)]
	if !ok {
		return r
	}
	if ch.Active != nil {
		r.Active = c.IsActive && *ch.Active
	}
	if ch.customised() {
		r.Customised = true
		r.Source = SourceTenant
		ch.applyTo(&r)
	}
	return r
}

// mergeComponents is the pure list merge: the tenant's own components plus the platform
// catalogue, where a tenant component with the same code or title replaces the platform one.
// Statutory components come first, then by title.
func mergeComponents(rows []*ent.PayrollComponent, tenantID, systemTenant uuid.UUID, choices map[string]ComponentChoice, toggles statutoryToggleSet) []ResolvedComponent {
	platformTenant := systemTenant != uuid.Nil && tenantID == systemTenant
	ownCodes, ownTitles := map[string]bool{}, map[string]bool{}
	if !platformTenant {
		for _, c := range rows {
			if c.TenantID != tenantID {
				continue
			}
			if c.WbCode != nil && *c.WbCode != "" {
				ownCodes[*c.WbCode] = true
			}
			ownTitles[strings.ToLower(strings.TrimSpace(c.Title))] = true
		}
	}
	out := make([]ResolvedComponent, 0, len(rows))
	for _, c := range rows {
		if !platformTenant && c.TenantID == systemTenant {
			if (c.WbCode != nil && ownCodes[*c.WbCode]) || ownTitles[strings.ToLower(strings.TrimSpace(c.Title))] {
				continue
			}
		}
		out = append(out, resolveComponent(c, tenantID, systemTenant, choices, toggles))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Statutory != out[j].Statutory {
			return out[i].Statutory
		}
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out
}

// componentChoices loads the tenant's catalogue choices (empty when none saved).
func (s *Service) componentChoices(ctx context.Context, tenantID uuid.UUID) (map[string]ComponentChoice, error) {
	out := map[string]ComponentChoice{}
	row, err := s.orm.AppSetting.Query().
		Where(appsetting.TenantID(tenantID), appsetting.AppKey(ComponentChoicesKey)).Only(ctx)
	if ent.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if row.Value != "" {
		if err := json.Unmarshal([]byte(row.Value), &out); err != nil {
			return nil, fmt.Errorf("decode component choices: %w", err)
		}
	}
	return out, nil
}

func (s *Service) saveComponentChoices(ctx context.Context, tenantID uuid.UUID, choices map[string]ComponentChoice) error {
	raw, err := json.Marshal(choices)
	if err != nil {
		return err
	}
	return s.orm.AppSetting.Create().
		SetTenantID(tenantID).SetAppKey(ComponentChoicesKey).SetValue(string(raw)).
		OnConflictColumns(appsetting.FieldTenantID, appsetting.FieldAppKey).
		UpdateNewValues().Exec(ctx)
}

// componentContext loads what component resolution needs besides the rows: the tenant's choices
// and statutory toggles (two queries).
func (s *Service) componentContext(ctx context.Context, tenantID uuid.UUID) (map[string]ComponentChoice, statutoryToggleSet, error) {
	choices, err := s.componentChoices(ctx, tenantID)
	if err != nil {
		return nil, allStatutoryOn, err
	}
	toggles, err := s.statutoryToggles(ctx, tenantID)
	if err != nil {
		return nil, allStatutoryOn, err
	}
	return choices, toggles, nil
}

// ResolveComponents lists the components a tenant sees (optionally one category): its own plus
// the platform catalogue with its choices applied. Three queries whatever the catalogue size.
func (s *Service) ResolveComponents(ctx context.Context, tenantID uuid.UUID, category string) ([]ResolvedComponent, error) {
	q := s.orm.PayrollComponent.Query().Where(payrollcomponent.TenantIDIn(s.scopeTenants(tenantID)...))
	if category != "" {
		q = q.Where(payrollcomponent.Category(category))
	}
	rows, err := q.Order(ent.Asc(payrollcomponent.FieldTitle)).All(ctx)
	if err != nil {
		return nil, err
	}
	choices, toggles, err := s.componentContext(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return mergeComponents(rows, tenantID, s.systemTenant, choices, toggles), nil
}

// ComponentsByID resolves the given component ids (the tenant's or platform ones) in one query,
// for payroll runs and payslips. Ids outside the tenant's scope are left out.
func (s *Service) ComponentsByID(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]ResolvedComponent, error) {
	out := map[uuid.UUID]ResolvedComponent{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.orm.PayrollComponent.Query().
		Where(payrollcomponent.IDIn(ids...), payrollcomponent.TenantIDIn(s.scopeTenants(tenantID)...)).All(ctx)
	if err != nil {
		return nil, err
	}
	choices, toggles, err := s.componentContext(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		out[c.ID] = resolveComponent(c, tenantID, s.systemTenant, choices, toggles)
	}
	return out, nil
}

// Component resolves one component the tenant can see.
func (s *Service) Component(ctx context.Context, tenantID, id uuid.UUID) (*ResolvedComponent, error) {
	m, err := s.ComponentsByID(ctx, tenantID, []uuid.UUID{id})
	if err != nil {
		return nil, err
	}
	r, ok := m[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

// SetComponentActive switches a component on or off for the tenant. The tenant's own component is
// updated in place; a statutory platform component flips the tenant's statutory toggle (the same
// switch as the Tax and Statutory tab, so there is one source of truth); any other platform
// component records the choice in the tenant's catalogue choices.
func (s *Service) SetComponentActive(ctx context.Context, tenantID, id uuid.UUID, active bool) (*ResolvedComponent, error) {
	cur, err := s.Component(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	c := cur.Component
	switch {
	case c.TenantID == tenantID:
		if err := s.orm.PayrollComponent.UpdateOneID(id).SetIsActive(active).Exec(ctx); err != nil {
			return nil, err
		}
	case cur.StatutoryToggle != "":
		if err := s.setStatutoryToggle(ctx, tenantID, cur.StatutoryToggle, active); err != nil {
			return nil, err
		}
	default:
		choices, err := s.componentChoices(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		k := choiceKey(c)
		ch := choices[k]
		if active == cur.DefaultActive && !ch.customised() {
			delete(choices, k)
		} else {
			ch.Active = &active
			choices[k] = ch
		}
		if err := s.saveComponentChoices(ctx, tenantID, choices); err != nil {
			return nil, err
		}
	}
	return s.Component(ctx, tenantID, id)
}

// RevertComponent drops the tenant's choice for a platform component, so the platform default
// (values and on or off) applies again. A statutory toggle is switched back on.
func (s *Service) RevertComponent(ctx context.Context, tenantID, id uuid.UUID) (*ResolvedComponent, error) {
	cur, err := s.Component(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if cur.Component.TenantID == tenantID {
		return nil, fmt.Errorf("this component belongs to your organisation: there is no platform default to revert to")
	}
	if cur.StatutoryToggle != "" && !cur.Active {
		if err := s.setStatutoryToggle(ctx, tenantID, cur.StatutoryToggle, true); err != nil {
			return nil, err
		}
	}
	choices, err := s.componentChoices(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if _, ok := choices[choiceKey(cur.Component)]; ok {
		delete(choices, choiceKey(cur.Component))
		if err := s.saveComponentChoices(ctx, tenantID, choices); err != nil {
			return nil, err
		}
	}
	return s.Component(ctx, tenantID, id)
}

// setStatutoryToggle writes one statutory toggle on the tenant's general HR settings row,
// creating the row (all other toggles on) when the tenant has none.
func (s *Service) setStatutoryToggle(ctx context.Context, tenantID uuid.UUID, comp string, on bool) error {
	g, err := s.orm.GeneralHRSettings.Query().Where(generalhrsettings.TenantID(tenantID)).Only(ctx)
	if ent.IsNotFound(err) {
		g, err = s.orm.GeneralHRSettings.Create().SetTenantID(tenantID).Save(ctx)
	}
	if err != nil {
		return err
	}
	u := g.Update()
	switch comp {
	case "paye":
		u = u.SetPayeEnabled(on)
	case "nssf":
		u = u.SetNssfEnabled(on)
	case "shif", "nhif":
		u = u.SetShifEnabled(on)
	case "housing_levy":
		u = u.SetHousingLevyEnabled(on)
	case "nita":
		u = u.SetNitaEnabled(on)
	default:
		return fmt.Errorf("unknown statutory component %q", comp)
	}
	return u.Exec(ctx)
}
