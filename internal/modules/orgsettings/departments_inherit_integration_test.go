package orgsettings

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// A company's cost centre and description on a shared department are its own: another company and
// the shared row see nothing of them, and nobody can rename or delete the department.
func TestIntegration_SharedDepartments(t *testing.T) {
	client := orgTestClient(t)
	ctx := context.Background()
	svc := NewService(client)
	ours, theirs, centre, stray := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	// The cost centre on the row was written there by some other company.
	shared := client.Department.Create().SetTitle("Operations").SetCode("OPS").SetCostCenterID(stray).SaveX(ctx)

	got, err := svc.UpdateDepartment(ctx, ours, shared.ID, NamedInput{Title: "Operations", Code: "OPS", CostCenterSet: true, CostCenterID: &centre,
		Extra: map[string]string{ExtraDescription: "Floor and kitchen"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.CostCenterID == nil || *got.CostCenterID != centre || ExtraOf(got.Metadata, ExtraDescription) != "Floor and kitchen" {
		t.Errorf("our department: %+v", got)
	}
	if d, err := svc.GetDepartment(ctx, theirs, shared.ID); err != nil || d.CostCenterID != nil || ExtraOf(d.Metadata, ExtraDescription) != "" {
		t.Errorf("another company sees %+v, %v", d, err)
	}
	if row := client.Department.GetX(ctx, shared.ID); *row.CostCenterID != stray || row.Metadata != nil {
		t.Errorf("the shared row was changed: %+v", row)
	}

	if _, err := svc.UpdateDepartment(ctx, ours, shared.ID, NamedInput{Title: "Service"}); !errors.Is(err, ErrSharedDepartment) {
		t.Errorf("rename: %v", err)
	}
	if err := svc.DeleteDepartment(ctx, ours, shared.ID); !errors.Is(err, ErrSharedDepartment) {
		t.Errorf("delete: %v", err)
	}
	own, err := svc.CreateDepartment(ctx, ours, NamedInput{Title: "Kitchen"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteDepartment(ctx, theirs, own.ID); !errors.Is(err, ErrDepartmentNotFound) {
		t.Errorf("delete of another company's department: %v", err)
	}
	if rows, err := svc.ListDepartments(ctx, ours); err != nil || len(rows) != 2 || rows[0].Title != "Kitchen" || *rows[1].CostCenterID != centre {
		t.Errorf("list: %+v, %v", rows, err)
	}

	// Taking both values off leaves no record behind.
	got, err = svc.UpdateDepartment(ctx, ours, shared.ID, NamedInput{CostCenterSet: true, Extra: map[string]string{ExtraDescription: ""}})
	if err != nil || got.CostCenterID != nil || ExtraOf(got.Metadata, ExtraDescription) != "" {
		t.Errorf("cleared: %+v, %v", got, err)
	}
}
