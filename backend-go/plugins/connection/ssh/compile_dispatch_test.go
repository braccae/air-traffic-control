package ssh_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

// ValidateAction compares action names with strings.EqualFold, while Compile
// dispatches on strings.ToLower. The two disagree for runes whose simple case
// fold maps onto ASCII but whose lowercase mapping does not: U+017F (LONG S)
// folds to "s" yet lowercases to itself. This exercises the defensive default
// branch that rejects an action accepted by validation but not by dispatch.
func TestCompile_DefaultBranchForFoldedActionName(t *testing.T) {
	p := sshplugin.New()
	action := "te\u017ft_connection"

	if err := p.ValidateAction(plugin.HostFacts{}, action, nil); err != nil {
		t.Fatalf("expected EqualFold validation to accept %q, got %v", action, err)
	}
	if _, err := p.Compile(plugin.HostFacts{}, action, nil); err == nil || !strings.Contains(err.Error(), "unsupported ssh action") {
		t.Fatalf("expected the dispatch default branch to reject %q, got %v", action, err)
	}
}
