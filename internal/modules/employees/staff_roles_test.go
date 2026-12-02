package employees

import "testing"

// TestClassify covers the one staff decision every SSO path uses.
func TestClassify(t *testing.T) {
	p := DefaultStaffRoles()
	cases := []struct {
		name string
		m    AuthMember
		want MemberKind
	}{
		{"customer only", AuthMember{Roles: []string{"customer"}}, MemberNonStaff},
		{"every default non-staff role", AuthMember{Roles: DefaultNonStaffRoles}, MemberNonStaff},
		{"student and parent", AuthMember{Roles: []string{"student", "parent"}}, MemberNonStaff},
		{"case and spaces ignored", AuthMember{Roles: []string{" Customer ", "MEMBER"}}, MemberNonStaff},
		{"marketflow reviewer login", AuthMember{Roles: []string{"marketflow_reviewer"}}, MemberNonStaff},
		{"cashier is staff", AuthMember{Roles: []string{"cashier"}}, MemberStaff},
		{"customer who is also staff", AuthMember{Roles: []string{"customer", "hr_manager"}}, MemberStaff},
		{"student who is also admin", AuthMember{Roles: []string{"student", "admin"}}, MemberStaff},
		{"superuser person is staff", AuthMember{Email: "owner@gmail.example", Roles: []string{"superuser"}}, MemberStaff},
		{"system account with superuser", AuthMember{AccountType: "system", Roles: []string{"superuser", "admin"}}, MemberSystem},
		{"system account type any case", AuthMember{AccountType: " System ", Roles: []string{"hr_manager"}}, MemberSystem},
		{"system kind", AuthMember{Kind: "system", Roles: []string{"admin"}}, MemberSystem},
		{"platform admin heuristic", AuthMember{PlatformAdmin: true, Roles: []string{"superuser"}}, MemberSystem},
		{"customer kind beats roles", AuthMember{Kind: "customer", Roles: []string{"cashier"}}, MemberNonStaff},
		{"staff kind with no roles", AuthMember{Kind: "staff"}, MemberStaff},
		{"staff kind but every role non-staff", AuthMember{Kind: "staff", Roles: []string{"customer"}}, MemberNonStaff},
		{"no roles (email change event)", AuthMember{}, MemberUnknown},
		{"blank roles are no roles", AuthMember{Roles: []string{"", " "}}, MemberNonStaff},
		{"stated empty role list", AuthMember{Roles: []string{}}, MemberNonStaff},
		{"person account type is a person", AuthMember{AccountType: "person", Roles: []string{"cashier"}}, MemberStaff},
		{"staff kind, company lists the role as non-staff", AuthMember{Kind: "staff", Roles: []string{"guest"}}, MemberNonStaff},
		{"vouched staff with no roles", AuthMember{VouchedStaff: true}, MemberStaff},
		{"vouched but system account", AuthMember{VouchedStaff: true, AccountType: "system"}, MemberSystem},
		{"vouched but a customer", AuthMember{VouchedStaff: true, Roles: []string{"customer"}}, MemberNonStaff},
	}
	for _, c := range cases {
		if got := p.Classify(c.m); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// TestClassifyCompanyPolicy: a company that lists its own non-staff role (or none) decides by it.
func TestClassifyCompanyPolicy(t *testing.T) {
	own := StaffRoles{NonStaffRoles: []string{"driver"}}
	if got := own.Classify(AuthMember{Roles: []string{"driver"}}); got != MemberNonStaff {
		t.Errorf("driver under a policy listing it: %s", got)
	}
	if got := own.Classify(AuthMember{Roles: []string{"customer"}}); got != MemberStaff {
		t.Errorf("customer under a policy not listing it: %s", got)
	}
	none := StaffRoles{}
	if got := none.Classify(AuthMember{Roles: []string{"customer"}}); got != MemberStaff {
		t.Errorf("empty policy: %s", got)
	}
}

func TestStaffRolesValidate(t *testing.T) {
	if err := DefaultStaffRoles().Validate(); err != nil {
		t.Fatalf("default policy invalid: %v", err)
	}
	for _, bad := range []string{"", "Customer", "has space", "x;drop"} {
		if err := (StaffRoles{NonStaffRoles: []string{bad}}).Validate(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = "r"
	}
	if err := (StaffRoles{NonStaffRoles: many}).Validate(); err == nil {
		t.Error("101 roles accepted")
	}
}

// TestDefaultNonStaffRolesFollowAuth: the default keeps auth-api's CUSTOMER_ROLES default.
func TestDefaultNonStaffRolesFollowAuth(t *testing.T) {
	p := DefaultStaffRoles()
	for _, r := range []string{"customer", "member", "student", "parent", "client", "isp_customer", "library_member", "guest", "patient"} {
		if !p.IsNonStaffRole(r) {
			t.Errorf("%s missing from the default non-staff roles", r)
		}
	}
	// The default is a copy: changing it never changes the package default.
	p.NonStaffRoles[0] = "changed"
	if DefaultStaffRoles().NonStaffRoles[0] != "customer" {
		t.Error("DefaultStaffRoles shares its slice")
	}
}
