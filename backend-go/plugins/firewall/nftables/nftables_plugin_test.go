package nftables_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/firewall/nftables"
)

type mapRunner struct {
	responses map[string]string
	errs      map[string]error
}

func (m mapRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	for pattern, err := range m.errs {
		if strings.Contains(cmd, pattern) {
			return "", err
		}
	}
	for pattern, resp := range m.responses {
		if strings.Contains(cmd, pattern) {
			return resp, nil
		}
	}
	return "", nil
}

func TestProbeBranches(t *testing.T) {
	p := nftables.New()
	ctx := context.Background()
	linux := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner", func(t *testing.T) {
		det, err := p.Probe(ctx, nil, linux)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "OFFLINE" || !strings.Contains(det.Error, "runner is nil") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("binary probe failure", func(t *testing.T) {
		det, err := p.Probe(ctx, mapRunner{errs: map[string]error{
			"command -v nft": errors.New("ssh: connect to host refused"),
		}}, linux)
		if err == nil {
			t.Fatalf("expected error from failed binary probe")
		}
		if det.Status != "ERROR" || !strings.Contains(det.Error, "ssh") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("firewalld owns filtering", func(t *testing.T) {
		det, err := p.Probe(ctx, mapRunner{responses: map[string]string{
			"command -v nft":       "/usr/sbin/nft\n",
			"firewall-cmd --state": "running\n",
		}}, linux)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "inactive" || !strings.Contains(det.Details, "firewalld/ufw") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("ufw owns filtering", func(t *testing.T) {
		det, err := p.Probe(ctx, mapRunner{responses: map[string]string{
			"command -v nft": "/usr/sbin/nft\n",
			"ufw status":     "Status: active\n",
		}}, linux)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "inactive" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("installed but no tables", func(t *testing.T) {
		det, err := p.Probe(ctx, mapRunner{responses: map[string]string{
			"command -v nft": "/usr/sbin/nft\n",
		}}, linux)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "inactive" || !strings.Contains(det.Details, "no tables loaded") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("tables listing failure", func(t *testing.T) {
		det, err := p.Probe(ctx, mapRunner{
			responses: map[string]string{"command -v nft": "/usr/sbin/nft\n"},
			errs:      map[string]error{"nft list tables": errors.New("permission denied")},
		}, linux)
		if err == nil {
			t.Fatalf("expected error from failed table listing")
		}
		if det.Status != "ERROR" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("active ruleset counts tables", func(t *testing.T) {
		det, err := p.Probe(ctx, mapRunner{responses: map[string]string{
			"command -v nft":  "/usr/sbin/nft\n",
			"nft list tables": "table inet filter\ntable ip nat\n",
		}}, linux)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "active" || !strings.Contains(det.Details, "(2 tables)") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})
}

func TestReadBranches(t *testing.T) {
	p := nftables.New()
	ctx := context.Background()
	linux := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner", func(t *testing.T) {
		if _, err := p.Read(ctx, nil, linux); err == nil {
			t.Fatalf("expected error for nil runner")
		}
	})

	t.Run("command failure", func(t *testing.T) {
		if _, err := p.Read(ctx, mapRunner{errs: map[string]error{
			"nft list ruleset": errors.New("connection lost"),
		}}, linux); err == nil {
			t.Fatalf("expected error from failed ruleset read")
		}
	})

	t.Run("no nft output is inactive", func(t *testing.T) {
		data, err := p.Read(ctx, mapRunner{responses: map[string]string{
			"nft list ruleset": "NO_NFT\n",
		}}, linux)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		m := data.(map[string]any)
		if m["status"] != "inactive" || m["nftablesActive"] != false {
			t.Fatalf("unexpected read result: %+v", m)
		}
		if tables := m["tables"].([]string); len(tables) != 0 {
			t.Fatalf("expected no tables, got %+v", tables)
		}
	})
}

func TestPluginStaticSurfaces(t *testing.T) {
	p := nftables.New()

	req := p.Requirements()
	if got := req.HostPackages["dnf"]; len(got) != 1 || got[0] != "nftables" {
		t.Errorf("unexpected dnf host packages: %+v", got)
	}
	if len(req.ControllerCollections) != 1 || req.ControllerCollections[0] != "ansible.posix" {
		t.Errorf("unexpected controller collections: %+v", req.ControllerCollections)
	}

	if page := p.SettingsPage(); page.ID != nftables.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", page.ID, nftables.SettingsPageID)
	}

	actions := p.Actions()
	mgmt := p.ManagementActions()
	if len(actions) != len(mgmt) {
		t.Fatalf("Actions() returned %d entries, ManagementActions() returned %d", len(actions), len(mgmt))
	}
	for i := range actions {
		if actions[i].Name != mgmt[i].Name {
			t.Errorf("Actions()[%d].Name = %q, want %q", i, actions[i].Name, mgmt[i].Name)
		}
	}

	if !p.Compatible(plugin.HostFacts{OSFamily: "linux"}) {
		t.Errorf("expected linux host to be compatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Errorf("expected windows host to be incompatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "router_switch"}) {
		t.Errorf("expected router_switch host to be incompatible")
	}
}

func TestValidateActionBranches(t *testing.T) {
	p := nftables.New()
	facts := plugin.HostFacts{OSFamily: "linux"}
	tests := []struct {
		name    string
		action  string
		opts    map[string]any
		wantErr bool
	}{
		{"port alias", "port", map[string]any{"port": "8080"}, false},
		{"forward alias", "forward-port", map[string]any{"port": "8080", "toport": "80"}, false},
		{"masquerade alias", "toggle_masquerade", map[string]any{"enabled": "enabled"}, false},
		{"embedded protocol", "allow_port", map[string]any{"port": "8080/udp"}, false},
		{"invalid port", "allow_port", map[string]any{"port": "0"}, true},
		{"invalid embedded protocol", "allow_port", map[string]any{"port": "8080/icmp"}, true},
		{"invalid protocol", "allow_port", map[string]any{"port": "8080", "proto": "icmp"}, true},
		{"invalid table", "allow_port", map[string]any{"port": "8080", "table": "inet filter; reboot"}, true},
		{"invalid chain", "allow_port", map[string]any{"port": "8080", "chain": "input; reboot"}, true},
		{"masquerade invalid enabled", "masquerade", map[string]any{"enabled": "maybe"}, true},
		{"masquerade invalid state", "masquerade", map[string]any{"state": "maybe"}, true},
		{"forward invalid address", "forward_port", map[string]any{"port": "8080", "toport": "80", "toaddr": "nope"}, true},
		{"forward range toport", "forward_port", map[string]any{"port": "8080", "toport": "80-90"}, true},
		{"unknown action", "bogus", map[string]any{"port": "80"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := p.ValidateAction(facts, tt.action, tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateAction(%q, %v) error = %v, wantErr %v", tt.action, tt.opts, err, tt.wantErr)
			}
		})
	}
}

func TestCompileEdgeBranches(t *testing.T) {
	p := nftables.New()
	facts := plugin.HostFacts{OSFamily: "linux"}
	tests := []struct {
		name    string
		action  string
		opts    map[string]any
		wantCmd string
		wantErr bool
	}{
		{"embedded protocol", "allow_port", map[string]any{"port": "8080/udp"}, "udp dport 8080 accept", false},
		{"default protocol", "allow_port", map[string]any{"port": "8080"}, "tcp dport 8080 accept", false},
		{"deny policy drop", "deny_port", map[string]any{"port": "23", "policy": "drop"}, "tcp dport 23 drop", false},
		{"masquerade invalid table", "masquerade", map[string]any{"enabled": true, "table": "bogus"}, "", true},
		{"forward invalid table", "forward_port", map[string]any{"port": "8080", "toport": "80", "table": "bogus"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task, err := p.Compile(facts, tt.action, tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Compile(%q, %v) error = %v, wantErr %v", tt.action, tt.opts, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(task.Steps) != 1 {
				t.Fatalf("expected 1 step, got %+v", task.Steps)
			}
			cmd, _ := task.Steps[0].Params["cmd"].(string)
			if !strings.Contains(cmd, tt.wantCmd) {
				t.Errorf("command %q does not contain %q", cmd, tt.wantCmd)
			}
		})
	}
}

func TestCompileTaskActionFromParams(t *testing.T) {
	p := nftables.New()
	task, err := p.CompileTask(context.Background(), plugin.HostFacts{OSFamily: "linux"}, newapi.TaskRequest{
		Params: map[string]any{"action": "allow_port", "port": "8080"},
	})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %+v", task.Steps)
	}
}
