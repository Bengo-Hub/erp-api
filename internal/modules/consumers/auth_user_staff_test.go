package consumers

import (
	"context"
	"reflect"
	"testing"

	sharedevents "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

// TestRolesFromEvent: no roles key is "unknown" (nil), an empty array is an empty list.
func TestRolesFromEvent(t *testing.T) {
	cases := []struct {
		payload map[string]any
		want    []string
	}{
		{map[string]any{}, nil},
		{map[string]any{"roles": "customer"}, nil},
		{map[string]any{"roles": []any{}}, []string{}},
		{map[string]any{"roles": []any{"customer", 3, "cashier"}}, []string{"customer", "cashier"}},
		{map[string]any{"roles": []string{"student"}}, []string{"student"}},
	}
	for _, c := range cases {
		got := rolesFromEvent(&sharedevents.Event{Payload: c.payload})
		if !reflect.DeepEqual(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%v: got %#v, want %#v", c.payload, got, c.want)
		}
	}
}

// TestIntegration_AuthUserEventStaffOnly: auth.user.created makes an employee only of staff; a
// customer, a self-signup student and a system account (even with superuser) get none, and a
// superuser person does.
func TestIntegration_AuthUserEventStaffOnly(t *testing.T) {
	client := consumersTestClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	c := &AuthUserSyncConsumer{log: zap.NewNop(), svc: employees.NewService(client)}

	send := func(payload map[string]any) uuid.UUID {
		t.Helper()
		user := uuid.New()
		payload["user_id"] = user.String()
		payload["tenant_id"] = tenant.String()
		evt := sharedevents.NewEvent("created", "auth.user", user, tenant, payload)
		if err := c.handleUserEvent(ctx, evt); err != nil {
			t.Fatal(err)
		}
		return user
	}
	employed := func(user uuid.UUID) bool {
		n, err := client.Employee.Query().Where(employee.TenantID(tenant), employee.UserID(user)).Count(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n > 0
	}

	customer := send(map[string]any{"email": "c@x.test", "full_name": "Cee Customer", "roles": []any{"customer"}, "method": "self_signup"})
	student := send(map[string]any{"email": "s@x.test", "full_name": "Stu Dent", "roles": []any{"student"}, "kind": "customer"})
	system := send(map[string]any{"email": "admin@platform.test", "full_name": "Platform Admin", "roles": []any{"superuser", "admin"}, "account_type": "system"})
	owner := send(map[string]any{"email": "owner@gmail.example", "full_name": "Owner Person", "roles": []any{"superuser"}})
	cashier := send(map[string]any{"email": "k@x.test", "full_name": "Kay Cashier", "roles": []any{"cashier"}, "method": "admin_provisioned"})

	for name, u := range map[string]uuid.UUID{"customer": customer, "student": student, "system account": system} {
		if employed(u) {
			t.Errorf("%s became an employee", name)
		}
	}
	if n, _ := client.CustomUser.Query().Count(ctx); n != 2 {
		t.Errorf("CustomUser rows = %d, want 2 (owner and cashier only)", n)
	}
	if !employed(owner) {
		t.Error("superuser person is not an employee")
	}
	if !employed(cashier) {
		t.Error("cashier is not an employee")
	}
}
