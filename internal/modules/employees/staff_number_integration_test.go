package employees

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
)

// plainNumbers counts NO/1, NO/2 and so on.
type plainNumbers struct{ last int }

func (p *plainNumbers) GenerateEmployeeNumber(context.Context, uuid.UUID) (string, error) {
	p.last++
	return fmt.Sprintf("NO/%d", p.last), nil
}

func (p *plainNumbers) PeekEmployeeNumber(context.Context, uuid.UUID) (string, error) {
	return fmt.Sprintf("NO/%d", p.last+1), nil
}

func (p *plainNumbers) RestartEmployeeNumbers(_ context.Context, _ uuid.UUID, n int) ([]string, error) {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("NEW/%d", i+1)
	}
	p.last = n
	return out, nil
}

// A staff number belongs to one person, and a member number that was the staff number follows it.
func TestIntegration_StaffNumbers(t *testing.T) {
	c := staffTestClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	svc := NewService(c).WithSequence(&plainNumbers{})
	add := func(first, number string) (uuid.UUID, string) {
		t.Helper()
		e, err := svc.Create(ctx, tenant, CreateInput{FirstName: first, LastName: "Demo", EmployeeNumber: number})
		if err != nil {
			t.Fatal(err)
		}
		return e.ID, numberOf(e)
	}
	if next, err := svc.NextNumber(ctx, tenant); err != nil || next != "NO/1" {
		t.Errorf("next = %q, %v", next, err)
	}
	asha, number := add("Asha", "")
	if number != "NO/1" {
		t.Errorf("number = %q", number)
	}
	musa, _ := add("Musa", " HAND/9 ")
	if _, err := svc.Create(ctx, tenant, CreateInput{FirstName: "Juma", LastName: "Demo", EmployeeNumber: "hand/9"}); err == nil || err.Error() != "Musa Demo already has the staff number hand/9." {
		t.Errorf("the same number twice: %v", err)
	}
	if _, err := svc.Create(ctx, uuid.New(), CreateInput{FirstName: "Juma", LastName: "Demo", EmployeeNumber: "HAND/9"}); err != nil {
		t.Errorf("the number of another company: %v", err)
	}

	follows := c.EmployeeBenefit.Create().SetTenantID(tenant).SetEmployeeID(asha).SetMetadata(map[string]any{"reference": "NO/1", "note": "kept"}).SaveX(ctx)
	own := c.EmployeeBenefit.Create().SetTenantID(tenant).SetEmployeeID(musa).SetMetadata(map[string]any{"reference": "M-77"}).SaveX(ctx)
	member := func(id uuid.UUID) any { return c.EmployeeBenefit.GetX(ctx, id).Metadata["reference"] }

	change := func(id uuid.UUID, number string) error {
		_, err := svc.Update(ctx, tenant, id, UpdateInput{EmployeeNumber: &number})
		return err
	}
	if err := change(asha, "HAND/9"); err == nil {
		t.Error("changed to the number of somebody else")
	}
	if err := change(asha, "no/1"); err != nil {
		t.Errorf("the same number in small letters: %v", err)
	}
	if err := change(asha, "HAND/10"); err != nil {
		t.Fatal(err)
	}
	if got := member(follows.ID); got != "HAND/10" {
		t.Errorf("the member number stayed %v", got)
	}

	if n, err := svc.RenumberEmployees(ctx, tenant); err != nil || n != 2 {
		t.Fatalf("renumbered %d, %v", n, err)
	}
	if e := c.Employee.GetX(ctx, asha); numberOf(e) != "NEW/1" || member(follows.ID) != "NEW/1" || member(own.ID) != "M-77" {
		t.Errorf("after the renumbering: %q, %v, %v", numberOf(e), member(follows.ID), member(own.ID))
	}
	if note := c.EmployeeBenefit.GetX(ctx, follows.ID).Metadata["note"]; note != "kept" {
		t.Errorf("the rest of the details: %v", note)
	}
}
