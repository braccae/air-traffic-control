package firewalld_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/firewall/firewalld"
)

func TestFirewalldPlugin_ProbeNilRunner(t *testing.T) {
	p, ok := plugin.Get("firewall/firewalld")
	if !ok {
		t.Fatalf("firewall/firewalld not registered")
	}

	det, err := p.Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" {
		t.Errorf("expected Detected=false, Status=OFFLINE, got %+v", det)
	}
}

func TestFirewalldPlugin_ReadErrorPaths(t *testing.T) {
	p, ok := plugin.Get("firewall/firewalld")
	if !ok {
		t.Fatalf("firewall/firewalld not registered")
	}
	reader := p.(plugin.Reader)
	facts := plugin.HostFacts{OSFamily: "linux"}

	if _, err := reader.Read(context.Background(), nil, facts); err == nil {
		t.Errorf("expected an error for a nil runner")
	}
	if _, err := reader.Read(context.Background(), &mockRunner{err: errors.New("ssh failed")}, facts); err == nil {
		t.Errorf("expected the runner error to be returned")
	}
}

func TestFirewalldPlugin_ReadPartialSections(t *testing.T) {
	p, ok := plugin.Get("firewall/firewalld")
	if !ok {
		t.Fatalf("firewall/firewalld not registered")
	}
	reader := p.(plugin.Reader)
	facts := plugin.HostFacts{OSFamily: "linux"}

	read := func(t *testing.T, out string) map[string]any {
		t.Helper()
		data, err := reader.Read(context.Background(), &mockRunner{
			responses: map[string]string{"firewall-cmd --state": out},
		}, facts)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		return data.(map[string]any)
	}

	t.Run("running without sections falls back to iptables", func(t *testing.T) {
		m := read(t, "running\n")
		if m["status"] != "running" || m["backend"] != "iptables (firewalld)" || m["nftablesActive"] != false {
			t.Errorf("unexpected read result: %+v", m)
		}
	})

	t.Run("zones without list-all", func(t *testing.T) {
		m := read(t, "running\n===ZONES===\npublic\n  interfaces: eth0\n")
		zones, ok := m["zones"].(map[string]any)
		if !ok {
			t.Fatalf("zones is %T, want map[string]any", m["zones"])
		}
		if _, ok := zones["public"]; !ok {
			t.Errorf("expected the public zone, got %+v", zones)
		}
	})

	t.Run("list-all without nft", func(t *testing.T) {
		m := read(t, "running\n===ZONES===\npublic\n  interfaces: eth0\n===LIST_ALL===\n  services: ssh\n  ports: 22/tcp\n")
		if got := m["services"].([]string); len(got) != 1 || got[0] != "ssh" {
			t.Errorf("services = %v, want [ssh]", got)
		}
		if got := m["ports"].([]string); len(got) != 1 || got[0] != "22/tcp" {
			t.Errorf("ports = %v, want [22/tcp]", got)
		}
	})

	t.Run("sudo error reports no zones and keeps the error", func(t *testing.T) {
		const sudoErr = "sudo: firewall-cmd: command not found"
		m := read(t, sudoErr+"\n===ZONES===\n"+sudoErr+"\n===LIST_ALL===\n"+sudoErr+"\n===NFT===\nNO_NFT\n")
		if m["status"] != "inactive" || m["backend"] != "" {
			t.Errorf("unexpected status/backend: %+v", m)
		}
		zones, ok := m["zones"].(map[string]any)
		if !ok {
			t.Fatalf("zones is %T, want map[string]any", m["zones"])
		}
		if len(zones) != 0 {
			t.Errorf("expected no zones from error output, got %+v", zones)
		}
		if m["error"] != sudoErr {
			t.Errorf("error = %v, want %q", m["error"], sudoErr)
		}
	})

	t.Run("inactive clears parsed rules", func(t *testing.T) {
		m := read(t, "not running\n===ZONES===\npublic\n  interfaces: eth0\n===LIST_ALL===\n  services: ssh\n  ports: 22/tcp\n  masquerade: yes\n  forward-ports: port=8080:proto=tcp:toport=80\n===NFT===\ntable inet firewalld\n")
		if m["status"] != "inactive" || m["backend"] != "" {
			t.Errorf("unexpected status/backend: %+v", m)
		}
		if got := m["rules"].([]firewalld.ParsedFirewallRule); len(got) != 0 {
			t.Errorf("expected no rules when inactive, got %+v", got)
		}
		if got := m["forwardPorts"].([]firewalld.ForwardPort); len(got) != 0 {
			t.Errorf("expected no forward ports when inactive, got %+v", got)
		}
		if m["masquerade"] != false {
			t.Errorf("expected masquerade=false when inactive, got %v", m["masquerade"])
		}
	})
}
