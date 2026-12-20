// Coverage note (2026-12-19, updated 2026-12-20): this package is at 98.8%
// (410/415 statements). Five of the six residual statements are unreachable
// through the public API, so this is the documented ceiling rather than a gap
// to chase:
//
//   - nftables.go:363-364: ParseNftRuleset's `chainName = "INPUT"` fallback.
//     inChain is only set together with a non-empty currentChain (from a
//     `chain <name>` line) and both are cleared together on `}`, so a rule can
//     never be parsed with inChain true and currentChain empty.
//   - nftables.go:846-847 and 860-861: Compile re-runs validateNftPort and the
//     protocol check after ValidateAction, which already rejects every value
//     that would fail them (it runs the identical checks on the same options).
//   - nftables.go:917-918 and 960-961: Compile re-runs resolveMasqueradeEnabled
//     and parseNATForwardOptions after ValidateAction already returned their
//     errors for the same options.
//   - nftables.go:1021: Compile's default branch. Unlike the others this one is
//     reachable: ValidateAction matches action names with strings.EqualFold,
//     so a Unicode case-folded alias passes validation while Compile's exact
//     switch misses it. Covered by TestCompileCaseFoldedActionHitsDefault in
//     nftables_residual_test.go.
package nftables_test

import (
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/firewall/nftables"
)

// withGlobalSettings installs a temporary SQLite-backed settings store for the
// duration of a test and persists the supplied nftables defaults into it.
func withGlobalSettings(t *testing.T, values map[string]any) {
	t.Helper()

	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	prev := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(prev) })

	if err := store.Save(nftables.SettingsPageID, values); err != nil {
		t.Fatalf("save nftables settings failed: %v", err)
	}
}

// The settings page lets an operator persist the datacenter-wide default table
// and chain. Compile validates them after ValidateAction (which only inspects
// explicitly supplied options), so an unsafe persisted default must be rejected
// before it is interpolated into a shell command.
func TestCompileRejectsInvalidDefaultTableFromSettings(t *testing.T) {
	withGlobalSettings(t, map[string]any{"defaultTable": "inet filter; reboot"})

	p := nftables.New()
	_, err := p.Compile(plugin.HostFacts{OSFamily: "linux"}, "allow_port", map[string]any{"port": "8080"})
	if err == nil || !strings.Contains(err.Error(), "invalid nftables table") {
		t.Fatalf("Compile with unsafe default table error = %v, want invalid nftables table", err)
	}
}

func TestCompileRejectsInvalidDefaultChainFromSettings(t *testing.T) {
	withGlobalSettings(t, map[string]any{
		"defaultTable": "inet filter",
		"defaultChain": "input; reboot",
	})

	p := nftables.New()
	_, err := p.Compile(plugin.HostFacts{OSFamily: "linux"}, "allow_port", map[string]any{"port": "8080"})
	if err == nil || !strings.Contains(err.Error(), "invalid nftables chain") {
		t.Fatalf("Compile with unsafe default chain error = %v, want invalid nftables chain", err)
	}
}

// Every action exposed through ManagementActions must be handled by Compile,
// which is why the switch's default branch is unreachable through the public
// API: ValidateAction has already matched the action against this exact list.
func TestCompileHandlesEveryManagementAction(t *testing.T) {
	validOpts := map[string]map[string]any{
		"allow_port":   {"port": "8080"},
		"deny_port":    {"port": "23"},
		"masquerade":   {"enabled": true},
		"forward_port": {"port": "8080", "toport": "80"},
	}

	p := nftables.New()
	for _, spec := range p.ManagementActions() {
		opts, ok := validOpts[spec.Name]
		if !ok {
			t.Fatalf("no valid option set declared for management action %q", spec.Name)
		}
		task, err := p.Compile(plugin.HostFacts{OSFamily: "linux"}, spec.Name, opts)
		if err != nil {
			t.Errorf("Compile(%q) failed: %v", spec.Name, err)
			continue
		}
		if len(task.Steps) == 0 {
			t.Errorf("Compile(%q) produced no task steps", spec.Name)
		}
	}
}
