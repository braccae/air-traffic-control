package glances_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/telemetry/glances"
)

// foldEquivalentAction is "restart_daemon" spelled with the Unicode long s
// (U+017F), which case-folds to "s" but does not lowercase to it.
const foldEquivalentAction = "re\u017Ftart_daemon"

// TestCompile_RejectsFoldEquivalentAction pins Compile's default branch:
// ValidateAction matches declared action names with strings.EqualFold, while
// Compile switches on strings.ToLower. A name that only case-folds to a
// declared action therefore passes validation and must still be rejected by
// the compiler instead of silently compiling a lifecycle task.
func TestCompile_RejectsFoldEquivalentAction(t *testing.T) {
	if !strings.EqualFold(foldEquivalentAction, "restart_daemon") {
		t.Fatalf("precondition: %q must case-fold to restart_daemon", foldEquivalentAction)
	}
	if strings.ToLower(foldEquivalentAction) == "restart_daemon" {
		t.Fatalf("precondition: %q must not lowercase to restart_daemon", foldEquivalentAction)
	}

	p := glances.New()
	if err := p.ValidateAction(plugin.HostFacts{}, foldEquivalentAction, nil); err != nil {
		t.Fatalf("ValidateAction(%q) error = %v, want nil so Compile reaches its switch", foldEquivalentAction, err)
	}

	task, err := p.Compile(plugin.HostFacts{}, foldEquivalentAction, nil)
	if err == nil {
		t.Fatalf("Compile(%q) = %+v, want error", foldEquivalentAction, task)
	}
	if want := "unsupported glances action: " + foldEquivalentAction; !strings.Contains(err.Error(), want) {
		t.Fatalf("Compile(%q) error = %v, want %q", foldEquivalentAction, err, want)
	}
}
