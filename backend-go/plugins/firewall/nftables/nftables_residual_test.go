// Coverage audit for the residual nftables arms (2026-12-20).
//
// A fresh profile before this file showed 409/415 statements (98.6%) and six
// zero blocks, all in nftables.go. Each one was walked through the helper that
// feeds it:
//
//   - nftables.go:363-364 (ParseNftRuleset chainName == "" -> "INPUT"):
//     CEILING. inChain only becomes true on a `chain <name>` line, which sets
//     currentChain to a non-empty \S+ capture. The only later writes are `}`
//     (clears currentChain and inChain together), a table line (clears inChain,
//     and rules stay skipped until a new chain line re-sets currentChain) and
//     another chain line (sets both again). So a rule body can never be parsed
//     with currentChain empty. TestParseNftRulesetTextRulesAlwaysHaveAChain
//     pins that invariant.
//   - nftables.go:846-847 (Compile re-runs validateNftPort): CEILING. Compile
//     calls ValidateAction first and returns its error (nftables.go:836-838);
//     ValidateAction runs the identical validateNftPort on the same
//     opts["port"]. TestCompileInvalidOptionsAreRejectedByValidateAction shows
//     every value that would fail the later check already fails the earlier.
//   - nftables.go:860-861 (Compile protocol allowlist): CEILING for the same
//     reason; ValidateAction performs the same tcp/udp/sctp check, and Compile
//     additionally defaults an empty protocol to tcp before it.
//   - nftables.go:917-918 (Compile re-runs resolveMasqueradeEnabled): CEILING;
//     ValidateAction already calls it for the masquerade action.
//   - nftables.go:960-961 (Compile re-runs parseNATForwardOptions): CEILING;
//     ValidateAction already calls it for forward_port.
//   - nftables.go:1021 (Compile default branch): REACHABLE. ValidateAction
//     matches action names with strings.EqualFold, while Compile switches on
//     the exact normalized string, so a Unicode case-folded alias
//     ("ma\u017fquerade", U+017F long s) passes validation and falls through to
//     the default. Covered by TestCompileCaseFoldedActionHitsDefault; a
//     follow-up should make both use the same matching.
package nftables_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/firewall/nftables"
)

// TestParseNftRulesetTextRulesAlwaysHaveAChain pins the invariant behind the
// nftables.go:363-364 ceiling: a text rule is only emitted while a chain body
// is open, and an open chain body always carries a non-empty chain name.
func TestParseNftRulesetTextRulesAlwaysHaveAChain(t *testing.T) {
	tests := []struct {
		name  string
		raw   string
		rules int
	}{
		{"rule before any chain", "tcp dport 80 accept", 0},
		{"rule after table without chain", "table inet filter {\n\ttcp dport 80 accept\n}", 0},
		{"rule after closed chain", "table inet filter {\n\tchain input {\n\t}\n\ttcp dport 80 accept\n}", 0},
		{"rule after table switch", "table inet filter {\n\tchain input {\n\t\ttcp dport 22 accept\n\t}\n}\ntable ip nat {\n\ttcp dport 80 accept\n}", 1},
		{"rule in reopened chain", "table inet filter {\n\tchain input {\n\t}\n\tchain output {\n\t\tudp dport 53 drop\n\t}\n}", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, _ := nftables.ParseNftRuleset(tt.raw)
			if len(rules) != tt.rules {
				t.Fatalf("parsed %d rules, want %d: %+v", len(rules), tt.rules, rules)
			}
			for _, r := range rules {
				if r.Chain == "" {
					t.Errorf("parsed rule with empty chain: %+v", r)
				}
			}
		})
	}
}

// TestCompileInvalidOptionsAreRejectedByValidateAction pins the guards behind
// the nftables.go:846-847, 860-861, 917-918 and 960-961 ceilings: Compile calls
// ValidateAction first, and every input that would fail the later re-check is
// already rejected there with the same error.
func TestCompileInvalidOptionsAreRejectedByValidateAction(t *testing.T) {
	p := nftables.New()
	facts := plugin.HostFacts{OSFamily: "linux"}
	tests := []struct {
		name   string
		action string
		opts   map[string]any
	}{
		{"invalid port", "allow_port", map[string]any{"port": "0"}},
		{"invalid protocol", "allow_port", map[string]any{"port": "8080", "proto": "icmp"}},
		{"invalid masquerade enabled", "masquerade", map[string]any{"enabled": "maybe"}},
		{"invalid dnat internal port", "forward_port", map[string]any{"port": "8080", "toport": "80-90"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantErr := p.ValidateAction(facts, tt.action, tt.opts)
			if wantErr == nil {
				t.Fatalf("ValidateAction(%q, %v) accepted options that the later check rejects", tt.action, tt.opts)
			}
			_, err := p.Compile(facts, tt.action, tt.opts)
			if err == nil {
				t.Fatalf("Compile(%q, %v) succeeded, want error", tt.action, tt.opts)
			}
			if err.Error() != wantErr.Error() {
				t.Errorf("Compile error %q differs from ValidateAction error %q", err, wantErr)
			}
		})
	}
}

// TestCompileCaseFoldedActionHitsDefault covers nftables.go:1021. U+017F
// LATIN SMALL LETTER LONG S case-folds to "s", so ValidateAction's EqualFold
// match accepts "ma\u017fquerade" as masquerade while Compile's exact switch
// does not recognize it.
func TestCompileCaseFoldedActionHitsDefault(t *testing.T) {
	p := nftables.New()
	facts := plugin.HostFacts{OSFamily: "linux"}
	action := "ma\u017fquerade"
	opts := map[string]any{"enabled": true, "port": "80"}

	if err := p.ValidateAction(facts, action, opts); err != nil {
		t.Fatalf("ValidateAction(%q) = %v, want nil (EqualFold matches masquerade)", action, err)
	}
	_, err := p.Compile(facts, action, opts)
	if err == nil || !strings.Contains(err.Error(), "unsupported nftables action") {
		t.Fatalf("Compile(%q) error = %v, want unsupported nftables action", action, err)
	}
}
