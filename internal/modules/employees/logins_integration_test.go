package employees

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestNameKey(t *testing.T) {
	for name, want := range map[string]string{
		"Asha Otieno": "asha otieno", "OTIENO,  Asha": "asha otieno", "Asha": "", "": "", "Asha W. Otieno": "asha otieno w",
	} {
		if got := nameKey(name); got != want {
			t.Errorf("nameKey(%q) = %q, want %q", name, got, want)
		}
	}
}

// One person, one record: a new login finds the record HR already made, and HR can correct a link.
func TestIntegration_StaffLogins(t *testing.T) {
	c := staffTestClient(t)
	ctx := context.Background()
	tenant := addTenant(t, c, "logins")
	svc := NewService(c).WithSequence(&plainNumbers{})
	member := func(name, email string) AuthMember {
		return AuthMember{TenantID: tenant, AuthUserID: uuid.New(), Email: email, FullName: name, Roles: []string{"cashier"}}
	}
	add := func(first, last, email string) uuid.UUID {
		t.Helper()
		e, err := svc.Create(ctx, tenant, CreateInput{FirstName: first, LastName: last, Email: email})
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	asha, musa := add("Asha", "Otieno", "asha@demo.test"), add("Musa", "Demo", "")

	// The same e-mail address: the login joins the record, whatever its name says.
	mail := member("A. Otieno", "ASHA@demo.test")
	if e, out, err := svc.ProjectAuthMember(ctx, mail); err != nil || out != SyncUpdated || e.ID != asha || e.UserID == nil || *e.UserID != mail.AuthUserID {
		t.Fatalf("same address: %v %s %v", e, out, err)
	}
	// Only the same name: nothing is made and nothing is linked, HR is shown who it may be.
	twin := member("Demo Musa", "till@demo.test")
	if e, out, err := svc.ProjectAuthMember(ctx, twin); err != nil || out != SyncSameName || e.ID != musa || e.UserID != nil {
		t.Fatalf("same name: %v %s %v", e, out, err)
	}
	if n := c.Employee.Query().CountX(ctx); n != 2 {
		t.Fatalf("%d records, want 2", n)
	}
	guest := member("Some Guest", "g@demo.test")
	guest.Roles = []string{"customer"}
	rows, err := svc.Logins(ctx, tenant, []AuthMember{twin, mail, guest})
	if err != nil || len(rows) != 2 {
		t.Fatalf("logins: %+v %v", rows, err)
	}
	if rows[0].Employee == nil || rows[0].Employee.ID != asha || rows[0].Suggested != nil {
		t.Errorf("linked login = %+v", rows[0])
	}
	if s := rows[1].Suggested; rows[1].Employee != nil || s == nil || s.ID != musa || s.HasLogin || rows[1].Removed {
		t.Errorf("open login = %+v", rows[1])
	}

	// HR says it is the same person. The address fills in, and the login cannot go to a second person.
	e, err := svc.LinkLogin(ctx, tenant, musa, twin)
	if err != nil || *e.UserID != twin.AuthUserID || e.Email != "till@demo.test" {
		t.Fatalf("link: %v %v", e, err)
	}
	if _, err := svc.LinkLogin(ctx, tenant, add("Cyrus", "Demo", ""), twin); err == nil || err.Error() != "Musa Demo already uses this login. Take it off that person first." {
		t.Errorf("a login for two people: %v", err)
	}
	if _, err := svc.LinkLogin(ctx, tenant, musa, member("Musa Demo", "second@demo.test")); err == nil || err.Error() != "Musa Demo already has another login. Take that one off first." {
		t.Errorf("two logins for one person: %v", err)
	}
	if _, err := svc.LinkLogin(ctx, uuid.New(), musa, twin); err == nil {
		t.Error("linked from another company")
	}
	if _, err := svc.LinkLogin(ctx, tenant, musa, guest); err == nil {
		t.Error("linked a login that is not staff")
	}
	if e, err := svc.UnlinkLogin(ctx, tenant, musa); err != nil || e.UserID != nil {
		t.Errorf("unlink: %v %v", e, err)
	}

	// HR picked it as somebody new who has the same name.
	twin.Chosen = true
	if e, out, err := svc.ProjectAuthMember(ctx, twin); err != nil || out != SyncCreated || e.ID == musa {
		t.Errorf("chosen: %v %s %v", e, out, err)
	} else if err := svc.SoftDelete(ctx, tenant, e.ID); err != nil {
		t.Fatal(err)
	}
	// That was wrong: the double is removed, and its login moves to the right person.
	twin.Chosen = false
	if rows, err := svc.Logins(ctx, tenant, []AuthMember{twin}); err != nil || !rows[0].Removed || rows[0].Suggested == nil || rows[0].Suggested.ID != musa {
		t.Errorf("after removing the double: %+v %v", rows, err)
	}
	if _, err := svc.LinkLogin(ctx, tenant, musa, twin); err != nil {
		t.Fatal(err)
	}
	if e, out, err := svc.ProjectAuthMember(ctx, twin); err != nil || out != SyncUpdated || e.ID != musa {
		t.Errorf("the next login event: %v %s %v", e, out, err)
	}
}
