package nftables_test

import (
	"encoding/json"
	"testing"

	"air-traffic-control/backend/plugins/firewall/nftables"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	return string(b)
}

func TestParseNftRulesetJSON(t *testing.T) {
	raw := mustJSON(t, map[string]any{
		"nftables": []any{
			map[string]any{"metainfo": map[string]any{"version": "1.0.9"}},
			map[string]any{"table": map[string]any{"family": "inet", "name": "filter"}},
			// Duplicate table entry must not be reported twice.
			map[string]any{"table": map[string]any{"family": "inet", "name": "filter"}},
			// Empty table entry resolves to an empty key and is skipped.
			map[string]any{"table": map[string]any{}},
			map[string]any{"rule": map[string]any{
				"chain": "input", "handle": 4, "comment": "SSH",
				"expr": []any{
					map[string]any{"match": map[string]any{
						"left":  map[string]any{"payload": map[string]any{"protocol": "tcp", "field": "dport"}},
						"right": 22,
					}},
					map[string]any{"accept": map[string]any{}},
				},
			}},
			map[string]any{"rule": map[string]any{
				"chain": "forward",
				"expr": []any{
					// sport is neither dport nor saddr: proto/port stay at defaults.
					map[string]any{"match": map[string]any{
						"left":  map[string]any{"payload": map[string]any{"protocol": "udp", "field": "sport"}},
						"right": 53,
					}},
					"not-a-map",
					map[string]any{"drop": map[string]any{}},
				},
			}},
			map[string]any{"rule": map[string]any{
				"chain": "output",
				"expr":  []any{map[string]any{"reject": map[string]any{}}},
			}},
			map[string]any{"rule": map[string]any{
				// No chain: defaults to INPUT.
				"expr": []any{
					map[string]any{"match": map[string]any{
						"left":  map[string]any{"meta": map[string]any{"key": "iifname"}},
						"right": "eth0",
					}},
					map[string]any{"accept": map[string]any{}},
				},
			}},
			map[string]any{"rule": map[string]any{
				"chain": "input",
				"expr": []any{
					map[string]any{"match": map[string]any{
						"left":  map[string]any{"meta": map[string]any{"key": "iif"}},
						"right": "wg0",
					}},
					map[string]any{"match": map[string]any{
						"left":  map[string]any{"payload": map[string]any{"protocol": "ip", "field": "saddr"}},
						"right": "10.0.0.0/8",
					}},
					// Match without a left-hand map: no payload/meta branches.
					map[string]any{"match": map[string]any{"right": true}},
				},
			}},
			// Rule without any expr keeps the defaults.
			map[string]any{"rule": map[string]any{"chain": "input"}},
		},
	})

	rules, tables := nftables.ParseNftRuleset(raw)
	if len(tables) != 1 || tables[0] != "inet filter" {
		t.Fatalf("unexpected tables: %+v", tables)
	}
	if len(rules) != 6 {
		t.Fatalf("expected 6 rules, got %d: %+v", len(rules), rules)
	}

	if r := rules[0]; r.ID != "nft-handle-4" || r.Chain != "INPUT" || r.Policy != "ACCEPT" || r.Proto != "tcp" || r.Port != "22" || r.Comment != "SSH" {
		t.Errorf("unexpected first rule: %+v", r)
	}
	if r := rules[1]; r.ID != "nft-2" || r.Chain != "FORWARD" || r.Policy != "DROP" || r.Proto != "all" || r.Port != "all" || r.Comment != "FORWARD DROP all/all" {
		t.Errorf("unexpected second rule: %+v", r)
	}
	if r := rules[2]; r.Chain != "OUTPUT" || r.Policy != "REJECT" {
		t.Errorf("unexpected third rule: %+v", r)
	}
	if r := rules[3]; r.Chain != "INPUT" || r.Interface != "eth0" || r.Policy != "ACCEPT" {
		t.Errorf("unexpected fourth rule: %+v", r)
	}
	if r := rules[4]; r.Chain != "INPUT" || r.Interface != "wg0" || r.Source != "10.0.0.0/8" || r.Policy != "ACCEPT" {
		t.Errorf("unexpected fifth rule: %+v", r)
	}
	if r := rules[5]; r.Chain != "INPUT" || r.Policy != "ACCEPT" || r.Proto != "all" || r.Port != "all" {
		t.Errorf("unexpected default rule: %+v", r)
	}
}

func TestParseNftRulesetFallbacks(t *testing.T) {
	for _, raw := range []string{
		"",
		"   ",
		"NO_NFT",
		"{not valid json",
		`{"nftables": []}`,
	} {
		rules, tables := nftables.ParseNftRuleset(raw)
		if len(rules) != 0 || len(tables) != 0 {
			t.Errorf("ParseNftRuleset(%q) = %+v, %+v; want empty results", raw, rules, tables)
		}
	}
}

func TestParseNftRulesetTextEdges(t *testing.T) {
	raw := `# ruleset heading
table inet filter {
	chain input {
		type filter hook input priority filter; policy drop;
		policy accept;
		tcp dport { 80, 443 } accept
		icmp type echo-request accept
		counter

	}
	chain input {
		udp dport 53 drop # handle 9
	}
}`

	rules, tables := nftables.ParseNftRuleset(raw)
	if len(tables) != 1 || tables[0] != "inet filter" {
		t.Fatalf("unexpected tables: %+v", tables)
	}
	if len(rules) != 3 {
		t.Fatalf("expected 3 rules, got %d: %+v", len(rules), rules)
	}
	if r := rules[0]; r.Port != "80, 443" || r.Proto != "tcp" || r.Policy != "ACCEPT" {
		t.Errorf("unexpected port-set rule: %+v", r)
	}
	if r := rules[1]; r.Proto != "icmp" || r.Port != "icmp" || r.Policy != "ACCEPT" {
		t.Errorf("unexpected icmp rule: %+v", r)
	}
	if r := rules[2]; r.ID != "nft-handle-9" || r.Proto != "udp" || r.Port != "53" || r.Policy != "DROP" {
		t.Errorf("unexpected handle rule: %+v", r)
	}
}

func TestParseNftNATJSON(t *testing.T) {
	raw := mustJSON(t, map[string]any{
		"nftables": []any{
			// Trailing spaces keep the textual DNAT regex from swallowing the
			// surrounding JSON punctuation into the captured port.
			map[string]any{"rule": map[string]any{"comment": "tcp dport 8080 dnat to 10.0.0.5:80 "}},
			map[string]any{"rule": map[string]any{"comment": "dnat to :53 "}},
			map[string]any{"rule": map[string]any{"expr": []any{map[string]any{"masquerade": nil}}}},
		},
	})

	masquerade, forwards := nftables.ParseNftNAT(raw)
	if !masquerade {
		t.Errorf("expected masquerade=true for JSON ruleset")
	}
	if len(forwards) != 2 {
		t.Fatalf("expected 2 forward ports, got %d: %+v", len(forwards), forwards)
	}
	if f := forwards[0]; f.Proto != "tcp" || f.Port != "8080" || f.ToAddr != "10.0.0.5" || f.ToPort != "80" {
		t.Errorf("unexpected first JSON forward: %+v", f)
	}
	if f := forwards[1]; f.Proto != "tcp" || f.Port != "all" || f.ToAddr != "" || f.ToPort != "53" {
		t.Errorf("unexpected second JSON forward: %+v", f)
	}
}

func TestParseNftNATTextEdges(t *testing.T) {
	if m, f := nftables.ParseNftNAT("   "); m || len(f) != 0 {
		t.Errorf("expected empty NAT state for blank input, got masquerade=%v forwards=%+v", m, f)
	}

	raw := `table inet filter {
	chain prerouting {
		type nat hook prerouting priority dstnat; policy accept;
		dnat to 10.1.2.3:80
		counter
	}
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
	}
	dnat to 9.9.9.9:99
}`

	masquerade, forwards := nftables.ParseNftNAT(raw)
	if masquerade {
		t.Errorf("expected masquerade=false when postrouting has no masquerade rule")
	}
	if len(forwards) != 1 {
		t.Fatalf("expected 1 forward port (rule after chain close ignored), got %d: %+v", len(forwards), forwards)
	}
	if f := forwards[0]; f.Proto != "tcp" || f.Port != "all" || f.ToAddr != "10.1.2.3" || f.ToPort != "80" {
		t.Errorf("unexpected forward: %+v", f)
	}
}
