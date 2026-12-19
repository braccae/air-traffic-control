package auth

import (
	"reflect"
	"testing"
)

func TestRoleOrdering(t *testing.T) {
	if !RoleAdmin.AtLeast(RoleAdmin) || !RoleAdmin.AtLeast(RoleOperator) || !RoleAdmin.AtLeast(RoleViewer) {
		t.Fatal("admin must satisfy every role")
	}
	if RoleOperator.AtLeast(RoleAdmin) {
		t.Fatal("operator must not satisfy admin")
	}
	if !RoleOperator.AtLeast(RoleViewer) {
		t.Fatal("operator must satisfy viewer")
	}
	if RoleViewer.AtLeast(RoleOperator) {
		t.Fatal("viewer must not satisfy operator")
	}
	if Role("").AtLeast(RoleViewer) {
		t.Fatal("empty role must never satisfy a check")
	}
	if Role("superuser").AtLeast(RoleViewer) {
		t.Fatal("unknown role must never satisfy a check")
	}
}

func TestParseRole(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Role
		ok   bool
	}{
		{"admin", RoleAdmin, true},
		{" ADMIN ", RoleAdmin, true},
		{"Operator", RoleOperator, true},
		{"viewer", RoleViewer, true},
		{"root", "", false},
		{"", "", false},
	} {
		got, ok := ParseRole(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseRole(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if got := NormalizeRole("nonsense", RoleViewer); got != RoleViewer {
		t.Errorf("NormalizeRole fallback = %q, want viewer", got)
	}
	if got := NormalizeRole("ADMIN", RoleViewer); got != RoleAdmin {
		t.Errorf("NormalizeRole admin = %q", got)
	}
}

func TestMapRole(t *testing.T) {
	mapping := RoleMapping{
		Admin:    []string{"atc-admins", "platform-*"},
		Operator: []string{"atc-operators", "platform-ops"},
		Viewer:   []string{"atc-viewers"},
		Default:  RoleViewer,
	}

	cases := []struct {
		name   string
		values []string
		want   Role
	}{
		{"exact admin", []string{"atc-admins"}, RoleAdmin},
		{"wildcard admin", []string{"platform-eu"}, RoleAdmin},
		{"case insensitive", []string{"ATC-ADMINS"}, RoleAdmin},
		{"operator", []string{"atc-operators"}, RoleOperator},
		{"viewer", []string{"atc-viewers"}, RoleViewer},
		{"admin wins over operator", []string{"atc-operators", "atc-admins"}, RoleAdmin},
		{"operator wins over viewer", []string{"atc-viewers", "atc-operators"}, RoleOperator},
		{"no match falls back", []string{"some-other-group"}, RoleViewer},
		{"empty falls back", nil, RoleViewer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MapRole(tc.values, mapping); got != tc.want {
				t.Fatalf("MapRole(%v) = %q, want %q", tc.values, got, tc.want)
			}
		})
	}

	// An invalid default can never grant more than viewer.
	if got := MapRole(nil, RoleMapping{Default: Role("root")}); got != RoleViewer {
		t.Fatalf("invalid default = %q, want viewer", got)
	}
	// A malformed glob is ignored instead of panicking.
	if got := MapRole([]string{"x"}, RoleMapping{Admin: []string{"["}, Default: RoleViewer}); got != RoleViewer {
		t.Fatalf("malformed pattern = %q, want viewer", got)
	}
}

func TestClaimValues(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want []string
	}{
		{"nil", nil, nil},
		{"string", "a b c", []string{"a", "b", "c"}},
		{"blank string", "   ", nil},
		{"string slice", []string{"a", " b ", ""}, []string{"a", "b"}},
		{"any slice", []any{"a", 42.0, "c"}, []string{"a", "42", "c"}},
		{"unsupported", 7, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClaimValues(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ClaimValues(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestPrincipalCan(t *testing.T) {
	viewer := Principal{Role: RoleViewer}
	operator := Principal{Role: RoleOperator}
	admin := Principal{Role: RoleAdmin}

	if viewer.Can(ActionTerminal) {
		t.Error("viewer must not open a terminal")
	}
	if !operator.Can(ActionTerminal) || !admin.Can(ActionTerminal) {
		t.Error("operator and admin may open a terminal")
	}
	if !viewer.Can(ActionRead) {
		t.Error("viewer must be able to read")
	}
	if viewer.Can("unknown-mutation") || admin.Can("unknown-mutation") {
		t.Error("unclassified actions must be denied for every role")
	}
}
