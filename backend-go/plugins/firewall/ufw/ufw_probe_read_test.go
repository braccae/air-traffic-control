package ufw_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/firewall/ufw"
)

// funcRunner scripts command output per command so error branches can be
// exercised without touching a real host.
type funcRunner func(cmd string) (string, error)

func (f funcRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	return f(cmd)
}

func TestProbe_NilRunner(t *testing.T) {
	det, err := ufw.New().Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" {
		t.Fatalf("expected offline detection for nil runner, got %+v", det)
	}
}

func TestProbe_BinaryProbeError(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		return "", errors.New("ssh connection refused")
	})
	det, err := ufw.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err == nil {
		t.Fatalf("expected error when binary probe fails, got %+v", det)
	}
	if det.Detected || det.Status != "ERROR" {
		t.Fatalf("expected ERROR detection, got %+v", det)
	}
}

func TestProbe_StatusProbeError(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/sbin/ufw\n", nil
		}
		return "", errors.New("sudo: a password is required")
	})
	det, err := ufw.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err == nil {
		t.Fatalf("expected error when status probe fails, got %+v", det)
	}
	if det.Detected || det.Status != "ERROR" {
		t.Fatalf("expected ERROR detection, got %+v", det)
	}
}

func TestProbe_InstalledButInactive(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/sbin/ufw\n", nil
		}
		return "Status: inactive\n", nil
	})
	det, err := ufw.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "inactive" {
		t.Fatalf("expected inactive detection, got %+v", det)
	}
}

func TestRead_NilRunner(t *testing.T) {
	if _, err := ufw.New().Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"}); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestRead_CommandError(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		return "", errors.New("connection reset")
	})
	if _, err := ufw.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"}); err == nil {
		t.Fatal("expected command error to propagate")
	}
}

func TestRead_InactiveClearsRules(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		return `Status: inactive

To                         Action      From
--                         ------      ----
22/tcp                     ALLOW IN    Anywhere
`, nil
	})
	data, err := ufw.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := data.(map[string]any)
	if m["status"] != "inactive" {
		t.Fatalf("expected inactive status, got %+v", m)
	}
	if rules := m["rules"].([]ufw.ParsedFirewallRule); len(rules) != 0 {
		t.Fatalf("expected rules to be cleared when inactive, got %+v", rules)
	}
	if ports := m["ports"].([]string); len(ports) != 0 {
		t.Fatalf("expected no ports when inactive, got %+v", ports)
	}
}

func TestRead_ActivePortsOnlyFromAcceptRules(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		return ufwVerboseFixture, nil
	})
	data, err := ufw.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := data.(map[string]any)
	ports := m["ports"].([]string)
	if len(ports) != 2 || ports[0] != "22/tcp" || ports[1] != "443/tcp" {
		t.Fatalf("expected only ACCEPT ports [22/tcp 443/tcp], got %+v", ports)
	}
}
