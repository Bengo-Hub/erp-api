// Package checklists holds the lists HR works through when somebody joins or leaves. The platform's
// lists apply to every company until it saves its own.
package checklists

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// App settings the lists are kept under.
const (
	KeyOnboarding = "hrm.onboarding_checklist"
	KeyExit       = "hrm.exit_checklist"
)

// Item is one point of a checklist.
type Item struct {
	// Area is the department responsible, as the company names it.
	Area  string `json:"area"`
	Title string `json:"title"`
	// Kinds limits an exit point to some kinds of exit; empty applies to every exit.
	Kinds []string `json:"kinds,omitempty"`
}

// Onboarding is the list for a new member of staff.
type Onboarding struct {
	Items []Item `json:"items"`
}

// Exit is the list for a leaver, and the questions of the exit interview.
type Exit struct {
	Items     []Item   `json:"items"`
	Questions []string `json:"questions"`
}

// For returns the points that apply to a kind of exit, in order.
func (e Exit) For(kind string) []Item {
	out := make([]Item, 0, len(e.Items))
	for _, it := range e.Items {
		if len(it.Kinds) == 0 || slices.Contains(it.Kinds, kind) {
			out = append(out, it)
		}
	}
	return out
}

// DefaultOnboarding is the platform's list for a new member of staff.
func DefaultOnboarding() Onboarding {
	return Onboarding{Items: []Item{
		{Area: "IT", Title: "Provision laptop / equipment"},
		{Area: "IT", Title: "Create email & system accounts"},
		{Area: "IT", Title: "Grant building / door access"},
		{Area: "HR", Title: "Collect signed contract"},
		{Area: "HR", Title: "Collect statutory details (KRA PIN, NSSF, SHIF)"},
		{Area: "HR", Title: "Collect bank / payment details"},
		{Area: "HR", Title: "Add employee to payroll"},
		{Area: "Training", Title: "Company orientation"},
		{Area: "Training", Title: "Role-specific training"},
		{Area: "Training", Title: "Safety & compliance induction"},
	}}
}

// DefaultExit is the platform's list for a leaver. The redundancy and dismissal points are the
// steps the Employment Act asks for (s.40 and s.41).
func DefaultExit() Exit {
	return Exit{
		Items: []Item{
			{Area: "HR", Title: "Labour officer and union told in writing at least a month before", Kinds: []string{finalpay.KindRedundancy}},
			{Area: "HR", Title: "Selection for redundancy recorded (seniority, skill, ability, reliability)", Kinds: []string{finalpay.KindRedundancy}},
			{Area: "HR", Title: "Hearing held with the person and a companion of their choice", Kinds: []string{finalpay.KindTermination, finalpay.KindDismissal}},
			{Area: "HR", Title: "Reasons given in writing", Kinds: []string{finalpay.KindTermination, finalpay.KindDismissal}},
			{Area: "Manager", Title: "Handover notes and open work passed on"},
			{Area: "Manager", Title: "Stock, till float and keys handed over"},
			{Area: "Admin", Title: "ID card, access cards and uniform returned"},
			{Area: "IT", Title: "Laptop, phone and other equipment returned"},
			{Area: "IT", Title: "Email and system logins closed on the last day"},
			{Area: "Finance", Title: "Advances, loans and imprest checked"},
			{Area: "Finance", Title: "Company cards and petty cash returned"},
			{Area: "HR", Title: "Exit interview held"},
			{Area: "HR", Title: "Final pay confirmed"},
			{Area: "HR", Title: "Certificate of service given"},
		},
		Questions: []string{
			"What made you decide to leave?",
			"What did you like about working here?",
			"What should we change?",
			"How was the support from your manager?",
			"Would you work here again?",
		},
	}
}

func validateItems(items []Item) error {
	if len(items) > 60 {
		return errors.New("a checklist can have at most 60 points")
	}
	for i, it := range items {
		switch {
		case strings.TrimSpace(it.Title) == "":
			return fmt.Errorf("point %d has no name", i+1)
		case len(it.Title) > 200:
			return fmt.Errorf("point %d is longer than 200 characters", i+1)
		case strings.TrimSpace(it.Area) == "":
			return fmt.Errorf("%s: say which department is responsible", it.Title)
		case len(it.Area) > 60:
			return fmt.Errorf("%s: the department name is longer than 60 characters", it.Title)
		}
		for _, k := range it.Kinds {
			if !finalpay.ValidKind(k) {
				return fmt.Errorf("%s: %q is not a kind of exit", it.Title, k)
			}
		}
	}
	return nil
}

var onboardingSpec = inherited.Spec[Onboarding]{
	Key: KeyOnboarding, Default: DefaultOnboarding,
	Validate: func(v Onboarding) error { return validateItems(v.Items) },
}

var exitSpec = inherited.Spec[Exit]{
	Key: KeyExit, Default: DefaultExit,
	Validate: func(v Exit) error {
		if len(v.Questions) > 40 {
			return errors.New("an exit interview can have at most 40 questions")
		}
		for i, q := range v.Questions {
			if strings.TrimSpace(q) == "" || len(q) > 300 {
				return fmt.Errorf("question %d must have 1 to 300 characters", i+1)
			}
		}
		return validateItems(v.Items)
	},
}

// Service reads and saves the lists.
type Service struct {
	orm    *ent.Client
	system uuid.UUID
}

// NewService builds the service; system is the platform tenant whose rows are the defaults.
func NewService(orm *ent.Client, system uuid.UUID) *Service {
	return &Service{orm: orm, system: system}
}

// SystemTenant is the platform tenant.
func (s *Service) SystemTenant() uuid.UUID { return s.system }

// Onboarding is the company's effective list for a new member of staff.
func (s *Service) Onboarding(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Onboarding], error) {
	return onboardingSpec.Effective(ctx, s.orm, s.system, tenantID)
}

// SaveOnboarding stores the company's (or the platform's) list.
func (s *Service) SaveOnboarding(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[Onboarding], error) {
	return onboardingSpec.Save(ctx, s.orm, s.system, tenantID, patch)
}

// ResetOnboarding drops the company's own list.
func (s *Service) ResetOnboarding(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Onboarding], error) {
	return onboardingSpec.Reset(ctx, s.orm, s.system, tenantID)
}

// Exit is the company's effective list for a leaver.
func (s *Service) Exit(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Exit], error) {
	return exitSpec.Effective(ctx, s.orm, s.system, tenantID)
}

// SaveExit stores the company's (or the platform's) list and interview questions.
func (s *Service) SaveExit(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[Exit], error) {
	return exitSpec.Save(ctx, s.orm, s.system, tenantID, patch)
}

// ResetExit drops the company's own list and questions.
func (s *Service) ResetExit(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Exit], error) {
	return exitSpec.Reset(ctx, s.orm, s.system, tenantID)
}
