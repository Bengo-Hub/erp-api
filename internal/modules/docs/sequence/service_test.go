package sequence

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

func TestFormat(t *testing.T) {
	at := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	for want, f := range map[string]Format{
		"ACME/2027/007":     {Prefix: "ACME", Separator: "/", DateFormat: "YYYY", Padding: 3, ResetFreq: "yearly"},
		"PAY-270105-000007": standards[DocTypePayslip],
		"0127.7":            {Separator: ".", DateFormat: "MMYY", ResetFreq: "monthly"},
		"A7":                {Prefix: "A", ResetFreq: "never"},
	} {
		if got := f.number(7, at); got != want || f.check() != nil {
			t.Errorf("%+v: %q (%v), want %q", f, got, f.check(), want)
		}
	}
	for what, f := range map[string]Format{
		"the year is missing":  {Prefix: "A", ResetFreq: "yearly"},
		"the month is missing": {DateFormat: "YYYY", ResetFreq: "monthly"},
		"unknown date":         {DateFormat: "QQ", ResetFreq: "never"},
		"unknown restart":      {ResetFreq: "weekly"},
		"too many digits":      {Padding: 13, ResetFreq: "never"},
	} {
		if f.check() == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	for kind, f := range standards {
		if err := f.check(); err != nil {
			t.Errorf("standard of %s: %v", kind, err)
		}
	}
	if len(kinds) != len(standards) {
		t.Errorf("%d kinds are listed, %d have a standard", len(kinds), len(standards))
	}
}

func TestIntegration_Numbers(t *testing.T) {
	orm := testdb.Client(t)
	ctx := context.Background()
	s := New(orm)
	at := func(text string) {
		t.Helper()
		now, err := time.Parse(time.RFC3339, text)
		if err != nil {
			t.Fatal(err)
		}
		s.clock = func() time.Time { return now }
	}
	tenant := uuid.New()
	orm.AuthTenant.Create().SetID(tenant).SetSlug("demo-cafe").SetName("Demo Cafe").SaveX(ctx)
	staff := func(want string) {
		t.Helper()
		peek, err := s.PeekEmployeeNumber(ctx, tenant)
		if err != nil || peek != want {
			t.Errorf("peek = %q, %v, want %q", peek, err, want)
		}
		if got, err := s.GenerateEmployeeNumber(ctx, tenant); err != nil || got != want {
			t.Errorf("number = %q, %v, want %q", got, err, want)
		}
	}

	// Reading the list makes no rows.
	at("2026-12-31T10:00:00Z")
	all, err := s.List(ctx, tenant)
	if err != nil || len(all) != len(kinds) || all[0].Next != "DEMOCAFE/2026/001" || orm.DocumentSequence.Query().CountX(ctx) != 0 {
		t.Fatalf("list = %+v, %v", all, err)
	}
	staff("DEMOCAFE/2026/001")
	staff("DEMOCAFE/2026/002")

	// Half past nine in the evening in London is the new year in Nairobi.
	at("2026-12-31T21:30:00Z")
	staff("DEMOCAFE/2027/001")
	staff("DEMOCAFE/2027/002")

	// A number HR typed is skipped, also when its record was removed.
	orm.Employee.Create().SetTenantID(tenant).SetFirstName("Asha").SetEmployeeNumber("DEMOCAFE/2027/003").SaveX(ctx)
	orm.Employee.Create().SetTenantID(tenant).SetFirstName("Musa").SetEmployeeNumber("DEMOCAFE/2027/004").SetDeleted(true).SaveX(ctx)
	staff("DEMOCAFE/2027/005")

	// An older row that never recorded when it started counts from its last change, and editing the
	// format does not move that.
	old := uuid.New()
	orm.DocumentSequence.Create().SetTenantID(old).SetDocType(DocTypeEmployeeNumber).SetPrefix("OLD").SetSeparator("/").SetDateFormat("YYYY").
		SetPadding(3).SetResetFreq("yearly").SetCurrentVal(7).SetUpdatedAt(time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)).SaveX(ctx)
	at("2027-01-01T08:00:00Z")
	saved, err := s.Save(ctx, old, DocTypeEmployeeNumber, Format{Prefix: " NEW ", Separator: "/", DateFormat: "YYYY", Padding: 2, ResetFreq: "yearly"})
	if err != nil || saved.Next != "NEW/2027/01" || saved.NextVal != 1 || saved.CurrentVal != 7 {
		t.Errorf("saved = %+v, %v", saved, err)
	}
	if got, err := s.GenerateEmployeeNumber(ctx, old); err != nil || got != "NEW/2027/01" {
		t.Errorf("after the change = %q, %v", got, err)
	}
	if _, err := s.Save(ctx, old, DocTypeEmployeeNumber, Format{Prefix: "NEW", ResetFreq: "yearly"}); err == nil {
		t.Error("a yearly restart without a year was saved")
	}
	if _, err := s.Save(ctx, old, "invoice", standards[DocTypePayslip]); err == nil {
		t.Error("an unknown kind was saved")
	}

	// Payslips of one run are numbered at the same time.
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]bool{}
	for range 12 {
		wg.Go(func() {
			number, err := s.GenerateNumber(ctx, tenant, DocTypePayslip)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || seen[number] {
				t.Errorf("payslip number %q twice, or %v", number, err)
			}
			seen[number] = true
		})
	}
	wg.Wait()
	if !seen["PAY-270101-000012"] {
		t.Errorf("numbers = %v", seen)
	}

	// Starting again leaves out the number of the removed record only.
	numbers, err := s.RestartEmployeeNumbers(ctx, tenant, 4)
	if err != nil || len(numbers) != 4 || numbers[2] != "DEMOCAFE/2027/003" || numbers[3] != "DEMOCAFE/2027/005" {
		t.Errorf("restarted = %v, %v", numbers, err)
	}
}
