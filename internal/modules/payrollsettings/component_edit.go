package payrollsettings

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll/payrollengine"
)

// Saving a component. The caller hands over the component as it should be from now on (every value,
// not only the changed ones), so a field somebody empties is really cleared. A company's own
// component is stored on its row; a platform component keeps its row and only the values that differ
// from it are stored as the company's choice.

// customDeductionPriority takes a company's own deductions after the catalogue's.
const customDeductionPriority = 20

const dayLayout = "2006-01-02"

// percentBase is what a percentage is taken of: gross pay when the component says so, else basic pay.
func percentBase(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), PercentOfGross) {
		return PercentOfGross
	}
	return PercentOfBasic
}

// applyTo puts the company's own values over the ones of the platform row.
func (c ComponentChoice) applyTo(r *ResolvedComponent) {
	if c.Title != "" {
		r.Title = c.Title
	}
	if c.Description != nil {
		r.Description = *c.Description
	}
	for _, f := range []struct {
		own *decimal.Decimal
		dst *decimal.Decimal
	}{{c.Amount, &r.Amount}, {c.Percentage, &r.Percentage}, {c.UnitRate, &r.UnitRate}, {c.Quantity, &r.Quantity},
		{c.EmployerAmount, &r.EmployerAmount}, {c.EmployerPercentage, &r.EmployerPercentage}} {
		if f.own != nil {
			*f.dst = *f.own
		}
	}
	if c.PercentOf != "" {
		r.PercentOf = percentBase(c.PercentOf)
	}
	if c.UnitType != "" {
		r.UnitType = c.UnitType
	}
	if c.RegistrationNo != nil {
		r.RegistrationNo = *c.RegistrationNo
	}
	r.EffectiveFrom = chosenDay(c.EffectiveFrom, r.EffectiveFrom)
	r.EffectiveTo = chosenDay(c.EffectiveTo, r.EffectiveTo)
	if c.TaxableStatus != "" {
		r.TaxableStatus = c.TaxableStatus
	}
	if c.AppliesTo == AppliesToEveryone {
		r.AppliesTo = AppliesToEveryone
	}
}

// chosenDay is the company's date over the platform's: not set follows the platform, empty clears it.
func chosenDay(own *string, platform *time.Time) *time.Time {
	if own == nil {
		return platform
	}
	if d, err := time.Parse(dayLayout, *own); err == nil {
		return &d
	}
	return nil
}

// CheckTerms refuses a component whose values contradict each other, before it is saved.
func CheckTerms(rc ResolvedComponent) error {
	if strings.TrimSpace(rc.Title) == "" {
		return fmt.Errorf("give the component a name")
	}
	for _, v := range []decimal.Decimal{rc.Amount, rc.Percentage, rc.UnitRate, rc.Quantity, rc.EmployerAmount, rc.EmployerPercentage} {
		if v.IsNegative() {
			return fmt.Errorf("amounts and percentages cannot be negative")
		}
	}
	hundred := decimal.NewFromInt(100)
	if rc.Percentage.GreaterThan(hundred) || rc.EmployerPercentage.GreaterThan(hundred) {
		return fmt.Errorf("a percentage cannot be more than 100")
	}
	if rc.Amount.IsPositive() && rc.Percentage.IsPositive() {
		return fmt.Errorf("give a fixed amount or a percentage, not both")
	}
	if rc.EmployerAmount.IsPositive() && rc.EmployerPercentage.IsPositive() {
		return fmt.Errorf("give the employer's part as a fixed amount or a percentage, not both")
	}
	if rc.EffectiveFrom != nil && rc.EffectiveTo != nil && rc.EffectiveTo.Before(*rc.EffectiveFrom) {
		return fmt.Errorf("the end date is before the start date")
	}
	category := ""
	if rc.Component != nil {
		category = rc.Component.Category
	}
	if category == CategoryBenefits && rc.Percentage.IsPositive() {
		return fmt.Errorf("a benefit takes a fixed monthly value, not a percentage")
	}
	if rc.UnitRate.IsPositive() && !rc.Statutory && rc.ManagedBy == "" {
		if category != CategoryEarnings {
			return fmt.Errorf("only an earning can be paid by the unit")
		}
		if rc.Amount.IsPositive() || rc.Percentage.IsPositive() {
			return fmt.Errorf("pay by the unit takes a rate only, without an amount or a percentage")
		}
	}
	if rc.AppliesTo == AppliesToEveryone {
		if rc.Statutory || rc.ManagedBy != "" {
			return fmt.Errorf("%s is applied by payroll itself", rc.Title)
		}
		if !rc.hasTerms() {
			return fmt.Errorf("give %s an amount or a rate, so it can be applied to everyone", rc.Title)
		}
	}
	return nil
}

// hasTerms reports whether the component says by itself how much is due.
func (rc ResolvedComponent) hasTerms() bool {
	return rc.Amount.IsPositive() || rc.Percentage.IsPositive() || rc.unitPay().IsPositive()
}

// unitPay is the monthly amount of a component paid by the unit: the rate times the quantity.
func (rc ResolvedComponent) unitPay() decimal.Decimal {
	return rc.UnitRate.Mul(rc.Quantity)
}

// SaveComponent stores a component as rc says it should be. rc.Component is the row it belongs to;
// without an id it is a new component of the company.
func (s *Service) SaveComponent(ctx context.Context, tenantID uuid.UUID, rc ResolvedComponent) (*ResolvedComponent, error) {
	rc.Title, rc.PercentOf = strings.TrimSpace(rc.Title), percentBase(rc.PercentOf)
	if err := CheckTerms(rc); err != nil {
		return nil, err
	}
	switch {
	case rc.Component.ID == uuid.Nil:
		id, err := s.createComponent(ctx, tenantID, rc)
		if err != nil {
			return nil, err
		}
		return s.finishOwn(ctx, tenantID, id, rc)
	case rc.Component.TenantID == tenantID:
		if err := s.updateComponent(ctx, rc); err != nil {
			return nil, err
		}
		return s.finishOwn(ctx, tenantID, rc.Component.ID, rc)
	}
	cur, err := s.Component(ctx, tenantID, rc.Component.ID)
	if err != nil {
		return nil, err
	}
	if cur.StatutoryToggle != "" || cur.Statutory {
		// The rates of a statutory item come from its formula: a company only switches it on or off.
		if rc.Active != cur.Active {
			return s.SetComponentActive(ctx, tenantID, rc.Component.ID, rc.Active)
		}
		return cur, nil
	}
	choices, err := s.componentChoices(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	k := choiceKey(cur.Component)
	ch := differences(cur.Component, rc)
	if rc.Active != cur.DefaultActive {
		active := rc.Active
		ch.Active = &active
	}
	if ch.Active == nil && !ch.customised() {
		delete(choices, k)
	} else {
		choices[k] = ch
	}
	if err := s.saveComponentChoices(ctx, tenantID, choices); err != nil {
		return nil, err
	}
	return s.Component(ctx, tenantID, rc.Component.ID)
}

// differences is what the company wants different from the platform row. Values that are the same are
// left out, so a later change of the platform row still reaches the company.
func differences(base *ent.PayrollComponent, rc ResolvedComponent) ComponentChoice {
	var ch ComponentChoice
	if rc.Title != base.Title {
		ch.Title = rc.Title
	}
	text := func(own string, row *string) *string {
		was := ""
		if row != nil {
			was = *row
		}
		if own == was {
			return nil
		}
		return &own
	}
	ch.Description = text(rc.Description, base.Description)
	ch.RegistrationNo = text(rc.RegistrationNo, base.RegistrationNo)
	number := func(own, row decimal.Decimal) *decimal.Decimal {
		if own.Equal(row) {
			return nil
		}
		return &own
	}
	ch.Amount = number(rc.Amount, base.Amount)
	ch.Percentage = number(rc.Percentage, base.Percentage)
	ch.UnitRate = number(rc.UnitRate, base.UnitRate)
	ch.Quantity = number(rc.Quantity, base.Quantity)
	ch.EmployerAmount = number(rc.EmployerAmount, base.EmployerAmount)
	ch.EmployerPercentage = number(rc.EmployerPercentage, base.EmployerPercentage)
	if rc.PercentOf != percentBase(base.PercentOf) {
		ch.PercentOf = rc.PercentOf
	}
	if rc.UnitType != base.UnitType {
		ch.UnitType = rc.UnitType
	}
	day := func(own, row *time.Time) *string {
		return text(dayText(own), pointerTo(dayText(row)))
	}
	ch.EffectiveFrom = day(rc.EffectiveFrom, base.EffectiveFrom)
	ch.EffectiveTo = day(rc.EffectiveTo, base.EffectiveTo)
	if rc.TaxableStatus != base.TaxableStatus {
		ch.TaxableStatus = rc.TaxableStatus
	}
	if rc.AppliesTo == AppliesToEveryone {
		ch.AppliesTo = AppliesToEveryone
	}
	return ch
}

func pointerTo(s string) *string { return &s }

func dayText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(dayLayout)
}

// createComponent adds a component of the company's own. Its deductions come off after PAYE, because
// only a scheme the law names lowers the taxable pay.
func (s *Service) createComponent(ctx context.Context, tenantID uuid.UUID, rc ResolvedComponent) (uuid.UUID, error) {
	in := rc.Component
	c := s.orm.PayrollComponent.Create().SetTenantID(tenantID).
		SetTitle(rc.Title).SetIsActive(rc.Active).SetCategory(in.Category).SetNonCash(in.NonCash).
		SetAmount(rc.Amount).SetPercentage(rc.Percentage).SetPercentOf(rc.PercentOf).
		SetUnitType(rc.UnitType).SetUnitRate(rc.UnitRate).SetQuantity(rc.Quantity).
		SetEmployerAmount(rc.EmployerAmount).SetEmployerPercentage(rc.EmployerPercentage).
		SetTaxableStatus(rc.TaxableStatus).SetMode(in.Mode).SetCheckoff(in.Checkoff).
		SetNillableEffectiveFrom(rc.EffectiveFrom).SetNillableEffectiveTo(rc.EffectiveTo).
		SetDeductionPhase(payrollengine.PhaseAfterPAYE).SetDeductionPriority(customDeductionPriority)
	if rc.Code != "" {
		c = c.SetWbCode(rc.Code)
	}
	if rc.Description != "" {
		c = c.SetDescription(rc.Description)
	}
	if rc.RegistrationNo != "" {
		c = c.SetRegistrationNo(rc.RegistrationNo)
	}
	row, err := c.Save(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	return row.ID, nil
}

func (s *Service) updateComponent(ctx context.Context, rc ResolvedComponent) error {
	in := rc.Component
	u := s.orm.PayrollComponent.UpdateOneID(in.ID).
		SetTitle(rc.Title).SetIsActive(rc.Active).SetCategory(in.Category).SetNonCash(in.NonCash).
		SetAmount(rc.Amount).SetPercentage(rc.Percentage).SetPercentOf(rc.PercentOf).
		SetUnitType(rc.UnitType).SetUnitRate(rc.UnitRate).SetQuantity(rc.Quantity).
		SetEmployerAmount(rc.EmployerAmount).SetEmployerPercentage(rc.EmployerPercentage).
		SetTaxableStatus(rc.TaxableStatus).SetMode(in.Mode).SetCheckoff(in.Checkoff).
		SetDescription(rc.Description).SetRegistrationNo(rc.RegistrationNo)
	if rc.EffectiveFrom != nil {
		u = u.SetEffectiveFrom(*rc.EffectiveFrom)
	} else {
		u = u.ClearEffectiveFrom()
	}
	if rc.EffectiveTo != nil {
		u = u.SetEffectiveTo(*rc.EffectiveTo)
	} else {
		u = u.ClearEffectiveTo()
	}
	return u.Exec(ctx)
}

// finishOwn stores who a company's own component is for and answers with the component. The platform
// owner's own rows are the catalogue: every company decides itself who gets them.
func (s *Service) finishOwn(ctx context.Context, tenantID, id uuid.UUID, rc ResolvedComponent) (*ResolvedComponent, error) {
	if tenantID != s.systemTenant {
		if err := s.setOwnAppliesTo(ctx, tenantID, id, rc.AppliesTo); err != nil {
			return nil, err
		}
	}
	return s.Component(ctx, tenantID, id)
}

func (s *Service) setOwnAppliesTo(ctx context.Context, tenantID, id uuid.UUID, appliesTo string) error {
	choices, err := s.componentChoices(ctx, tenantID)
	if err != nil {
		return err
	}
	k := id.String()
	everyone := appliesTo == AppliesToEveryone
	if (choices[k].AppliesTo == AppliesToEveryone) == everyone {
		return nil
	}
	if everyone {
		choices[k] = ComponentChoice{AppliesTo: AppliesToEveryone}
	} else {
		delete(choices, k)
	}
	return s.saveComponentChoices(ctx, tenantID, choices)
}

// ForgetOwnComponent drops what the company stored about a component of its own that is deleted.
func (s *Service) ForgetOwnComponent(ctx context.Context, tenantID, id uuid.UUID) error {
	return s.setOwnAppliesTo(ctx, tenantID, id, AppliesToChosen)
}
