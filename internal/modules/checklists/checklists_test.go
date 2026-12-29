package checklists

import (
	"strings"
	"testing"

	"github.com/Bengo-Hub/erp-api/internal/modules/finalpay"
)

func titles(items []Item) string {
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.Title
	}
	return strings.Join(names, "|")
}

func TestDefaultsAreValid(t *testing.T) {
	if err := onboardingSpec.Validate(DefaultOnboarding()); err != nil {
		t.Errorf("onboarding: %v", err)
	}
	if err := exitSpec.Validate(DefaultExit()); err != nil {
		t.Errorf("exit: %v", err)
	}
}

func TestExitPointsFollowTheKind(t *testing.T) {
	list := Exit{Items: []Item{
		{Area: "HR", Title: "Union told", Kinds: []string{finalpay.KindRedundancy}},
		{Area: "IT", Title: "Laptop"},
		{Area: "HR", Title: "Hearing", Kinds: []string{finalpay.KindTermination, finalpay.KindDismissal}},
	}}
	for kind, want := range map[string]string{
		finalpay.KindRedundancy:  "Union told|Laptop",
		finalpay.KindDismissal:   "Laptop|Hearing",
		finalpay.KindResignation: "Laptop",
	} {
		if got := titles(list.For(kind)); got != want {
			t.Errorf("%s: got %s, want %s", kind, got, want)
		}
	}
	// The law's steps are on the platform's list for the exits that need them only.
	def := DefaultExit()
	if got := titles(def.For(finalpay.KindRedundancy)); !strings.Contains(got, "Labour officer") || strings.Contains(got, "Hearing") {
		t.Errorf("redundancy: %s", got)
	}
	if got := titles(def.For(finalpay.KindResignation)); strings.Contains(got, "Labour officer") || strings.Contains(got, "Hearing") {
		t.Errorf("resignation: %s", got)
	}
}

func TestListsAreChecked(t *testing.T) {
	for name, items := range map[string][]Item{
		"no name":        {{Area: "HR", Title: " "}},
		"no department":  {{Title: "Laptop"}},
		"unknown kind":   {{Area: "HR", Title: "Laptop", Kinds: []string{"sabbatical"}}},
		"too long":       {{Area: "HR", Title: strings.Repeat("x", 201)}},
		"too many point": make([]Item, 61),
	} {
		if exitSpec.Validate(Exit{Items: items}) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if exitSpec.Validate(Exit{Questions: []string{""}}) == nil {
		t.Error("an empty interview question was accepted")
	}
	if err := exitSpec.Validate(Exit{}); err != nil {
		t.Errorf("a company may keep an empty list: %v", err)
	}
}
