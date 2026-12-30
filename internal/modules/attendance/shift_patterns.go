package attendance

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeyShiftPatterns is the AppSetting with the shift patterns a company picks from when it fills a
// roster. The platform's list applies until the company keeps its own.
const KeyShiftPatterns = "shift_patterns"

// Kinds of a pattern step.
const (
	StepShift    = "shift"    // one work shift
	StepStraight = "straight" // from the start of the first shift of the day to the end of the last
	StepOff      = "off"
)

// ShiftPatterns is the list of patterns.
type ShiftPatterns struct {
	Patterns []ShiftPattern `json:"patterns"`
}

// ShiftPattern is a rotation: its steps follow each other and then start again.
type ShiftPattern struct {
	Name  string        `json:"name"`
	Steps []PatternStep `json:"steps"`
}

// PatternStep is a number of days of the same kind. A shift step names a work shift of the company,
// or its place in the day (1 is the shift that starts first), which lets one pattern fit every
// company.
type PatternStep struct {
	Kind        string     `json:"kind"`
	Days        int        `json:"days"`
	WorkShiftID *uuid.UUID `json:"work_shift_id,omitempty"`
	ShiftNo     int        `json:"shift_no,omitempty"`
}

// DefaultShiftPatterns are the rotations that suit most shops, kitchens and guards.
func DefaultShiftPatterns() ShiftPatterns {
	first, second := PatternStep{Kind: StepShift, ShiftNo: 1}, PatternStep{Kind: StepShift, ShiftNo: 2}
	days := func(s PatternStep, n int) PatternStep { s.Days = n; return s }
	off := PatternStep{Kind: StepOff, Days: 1}
	return ShiftPatterns{Patterns: []ShiftPattern{
		{Name: "Same shift, one day off a week", Steps: []PatternStep{days(first, 6), off}},
		{Name: "One week early, one week late", Steps: []PatternStep{days(first, 6), off, days(second, 6), off}},
		{Name: "Straight day, then a day off", Steps: []PatternStep{{Kind: StepStraight, Days: 1}, off}},
		{Name: "Early days, a straight day, then a day off", Steps: []PatternStep{days(first, 5), {Kind: StepStraight, Days: 1}, off}},
		{Name: "Four days on, two days off", Steps: []PatternStep{days(first, 4), {Kind: StepOff, Days: 2}}},
	}}
}

// Validate checks a list of patterns before it is saved.
func (p ShiftPatterns) Validate() error {
	if len(p.Patterns) > 50 {
		return errors.New("at most 50 shift patterns")
	}
	names := map[string]bool{}
	for _, pt := range p.Patterns {
		key := inherited.NameKey(pt.Name)
		if key == "" || names[key] {
			return errors.New("every shift pattern needs a name of its own")
		}
		names[key] = true
		total := 0
		for _, st := range pt.Steps {
			if st.Days < 1 {
				return fmt.Errorf("%s: every step lasts at least one day", strings.TrimSpace(pt.Name))
			}
			total += st.Days
			switch st.Kind {
			case StepOff, StepStraight:
			case StepShift:
				if st.WorkShiftID == nil && st.ShiftNo < 1 {
					return fmt.Errorf("%s: choose the shift of every step", strings.TrimSpace(pt.Name))
				}
			default:
				return fmt.Errorf("%s: a step is a shift, a straight day or a day off", strings.TrimSpace(pt.Name))
			}
		}
		if total < 1 || total > maxCycleDays {
			return fmt.Errorf("%s: a pattern is 1 to %d days long", strings.TrimSpace(pt.Name), maxCycleDays)
		}
	}
	return nil
}

var shiftPatternsSpec = inherited.Spec[ShiftPatterns]{Key: KeyShiftPatterns, Default: DefaultShiftPatterns, Validate: ShiftPatterns.Validate}

// ShiftPatterns reads the patterns that apply to a company and where they come from.
func (s *Service) ShiftPatterns(ctx context.Context, tenantID uuid.UUID) (inherited.Record[ShiftPatterns], error) {
	return shiftPatternsSpec.Effective(ctx, s.orm, s.systemTenant, tenantID)
}

// SaveShiftPatterns stores a company's own list.
func (s *Service) SaveShiftPatterns(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[ShiftPatterns], error) {
	return shiftPatternsSpec.Save(ctx, s.orm, s.systemTenant, tenantID, patch)
}

// ResetShiftPatterns goes back to the platform's list.
func (s *Service) ResetShiftPatterns(ctx context.Context, tenantID uuid.UUID) (inherited.Record[ShiftPatterns], error) {
	return shiftPatternsSpec.Reset(ctx, s.orm, s.systemTenant, tenantID)
}
