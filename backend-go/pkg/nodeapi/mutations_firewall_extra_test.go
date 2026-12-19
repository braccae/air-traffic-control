package nodeapi_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/nodeapi"
)

// firewallRunner answers the firewall inspection commands with canned output
// and refuses everything else, so no test ever reaches a real host.
func firewallRunner(ruleset string, readErr error) func(ctx context.Context, node *nodeapi.Object, cmd string, timeout time.Duration) (string, error) {
	return func(_ context.Context, _ *nodeapi.Object, cmd string, _ time.Duration) (string, error) {
		switch {
		case strings.Contains(cmd, "nft list ruleset"):
			return ruleset, readErr
		case strings.Contains(cmd, "pve-firewall"):
			return "", nil
		}
		return "ok", nil
	}
}

func TestFirewallAdoptImportsExistingNatModel(t *testing.T) {
	h := setupMutationTestHarness(t)
	ruleset := `table inet filter {
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		masquerade
	}
	chain prerouting {
		type nat hook prerouting priority dstnat; policy accept;
		tcp dport 8080 dnat to 10.0.0.5:80
		udp dport 5353 dnat to :53
	}
}`
	h.runner.setRunFn(firewallRunner(ruleset, nil))

	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/adopt", http.MethodPost, map[string]any{"plugin": "nftables"})
	if resp.StatusCode != http.StatusOK || data["success"] != true {
		t.Fatalf("adopt failed: %d %+v", resp.StatusCode, data)
	}
	adopted, _ := data["adopted"].(float64)
	if adopted != 3 {
		t.Errorf("adopted = %v, want masquerade plus two forwards", data["adopted"])
	}

	rules, err := h.store.ListFirewallRules("node-1")
	if err != nil {
		t.Fatalf("ListFirewallRules: %v", err)
	}
	kinds := map[string]int{}
	for _, rule := range rules {
		kinds[rule.Kind]++
		if !rule.Adopted || rule.HostID != "node-1" {
			t.Errorf("rule %+v should be marked adopted on node-1", rule)
		}
	}
	if kinds["masquerade"] != 1 || kinds["forward_port"] != 2 {
		t.Errorf("adopted rule kinds = %v", kinds)
	}
}

func TestFirewallAdoptRejectsUnsupportedPlugin(t *testing.T) {
	h := setupMutationTestHarness(t)
	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/adopt", http.MethodPost, map[string]any{"plugin": "firewalld"})
	if resp.StatusCode != http.StatusBadRequest || data["success"] != false {
		t.Fatalf("expected 400 for firewalld adopt, got %d %+v", resp.StatusCode, data)
	}
}

func TestFirewallAdoptReportsReadFailure(t *testing.T) {
	h := setupMutationTestHarness(t)
	h.runner.setRunFn(firewallRunner("", errors.New("nft: permission denied")))
	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/adopt", http.MethodPost, map[string]any{"plugin": "nftables"})
	if resp.StatusCode != http.StatusBadGateway || data["success"] != false {
		t.Fatalf("expected 502 on read failure, got %d %+v", resp.StatusCode, data)
	}
	if errText, _ := data["error"].(string); !strings.Contains(errText, "permission denied") {
		t.Errorf("error = %q, want the transport error", errText)
	}
}

func TestFirewallMasqueradeValidatesInput(t *testing.T) {
	h := setupMutationTestHarness(t)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"malformed enabled", map[string]any{"enabled": "yes"}},
		{"missing enabled", map[string]any{"plugin": "nftables"}},
		{"unsupported plugin", map[string]any{"enabled": true, "plugin": "ufw"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/masquerade", http.MethodPost, tc.body)
			if resp.StatusCode != http.StatusBadRequest || data["success"] != false {
				t.Fatalf("expected 400, got %d %+v", resp.StatusCode, data)
			}
		})
	}
}

func TestFirewallMasqueradePersistsAndRemovesNatModel(t *testing.T) {
	h := setupMutationTestHarness(t)
	h.runner.setRunFn(firewallRunner("", nil))

	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/masquerade", http.MethodPost, map[string]any{
		"enabled": true, "plugin": "nftables", "zone": "public",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable masquerade failed: %d %+v", resp.StatusCode, data)
	}
	// The Ansible task is staged even when the play cannot reach the host.
	if data["staged"] != true {
		t.Errorf("expected the task to be staged: %+v", data)
	}
	rules, err := h.store.ListFirewallRules("node-1")
	if err != nil {
		t.Fatalf("ListFirewallRules: %v", err)
	}
	if len(rules) != 1 || rules[0].Kind != "masquerade" {
		t.Fatalf("expected one persisted masquerade rule, got %+v", rules)
	}

	resp, data = doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/masquerade", http.MethodPost, map[string]any{
		"enabled": false, "plugin": "nftables",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable masquerade failed: %d %+v", resp.StatusCode, data)
	}
	if rules, _ = h.store.ListFirewallRules("node-1"); len(rules) != 0 {
		t.Errorf("expected the masquerade rule to be removed, got %+v", rules)
	}

	// firewalld is delegated to its native module and keeps no raw model rows.
	resp, data = doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/masquerade", http.MethodPost, map[string]any{
		"enabled": true, "plugin": "firewalld",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("firewalld masquerade failed: %d %+v", resp.StatusCode, data)
	}
	if rules, _ = h.store.ListFirewallRules("node-1"); len(rules) != 0 {
		t.Errorf("firewalld masquerade must not persist raw rules, got %+v", rules)
	}
}
