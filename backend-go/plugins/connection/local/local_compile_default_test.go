package local_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	localplugin "air-traffic-control/backend/plugins/connection/local"
)

// TestCompile_FoldEquivalentActionHitsDefaultBranch pins the gap between
// ValidateAction, which compares action names with strings.EqualFold, and the
// Compile switch, which dispatches on strings.ToLower. The long s (U+017F)
// folds to 's' under EqualFold but is left untouched by ToLower, so validation
// accepts the action while the switch falls through to its default branch.
func TestCompile_FoldEquivalentActionHitsDefaultBranch(t *testing.T) {
	p := localplugin.New()
	facts := plugin.HostFacts{NodeID: "controller", HostRoute: "127.0.0.1"}
	action := "gather_factſ"

	if err := p.ValidateAction(facts, action, nil); err != nil {
		t.Fatalf("ValidateAction(%q) = %v, want the fold-equivalent name to validate", action, err)
	}

	_, err := p.Compile(facts, action, nil)
	if err == nil {
		t.Fatalf("Compile(%q) succeeded, want an unsupported action error", action)
	}
	want := "unsupported local connection action: " + action
	if err.Error() != want {
		t.Errorf("Compile(%q) error = %q, want %q", action, err, want)
	}
}
