package iptables_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/firewall/iptables"
)

// funcRunner adapts a function to plugin.Runner so tests can script both
// command output and failures without touching a real host.
type funcRunner func(cmd string) (string, error)

func (f funcRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	return f(cmd)
}

func linuxFacts() plugin.HostFacts {
	return plugin.HostFacts{OSFamily: "linux"}
}

func TestProbe_NilRunnerIsOffline(t *testing.T) {
	det, err := iptables.New().Probe(context.Background(), nil, linuxFacts())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error == "" {
		t.Fatalf("expected an OFFLINE detection with an error message, got %+v", det)
	}
}

func TestProbe_RunnerErrorsAreReported(t *testing.T) {
	sentinel := errors.New("ssh: handshake failed")
	tests := []struct {
		name   string
		failOn string
	}{
		{name: "binary probe", failOn: "command -v iptables"},
		{name: "state probe", failOn: "===RULES==="},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := funcRunner(func(cmd string) (string, error) {
				if strings.Contains(cmd, tt.failOn) {
					return "", sentinel
				}
				return "/usr/sbin/iptables\n", nil
			})
			det, err := iptables.New().Probe(context.Background(), runner, linuxFacts())
			if !errors.Is(err, sentinel) {
				t.Fatalf("Probe error = %v, want %v", err, sentinel)
			}
			if det.Detected || det.Status != "ERROR" || det.Error == "" {
				t.Fatalf("expected an ERROR detection, got %+v", det)
			}
		})
	}
}

func TestProbe_KernelModulesOnlyIsActive(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		if strings.Contains(cmd, "command -v iptables") {
			return "/usr/sbin/iptables\n", nil
		}
		return "NO_FIREWALLD\n===RULES===\nNO_RULES\n===MODS===\nip_tables 32768 1\n", nil
	})

	det, err := iptables.New().Probe(context.Background(), runner, linuxFacts())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "active" || !strings.Contains(det.Details, "kernel modules") {
		t.Fatalf("expected active detection from kernel modules, got %+v", det)
	}
}

func TestProbe_ChainPolicyOnlyIsActive(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		if strings.Contains(cmd, "command -v iptables") {
			return "/usr/sbin/iptables\n", nil
		}
		return "NO_FIREWALLD\n===RULES===\n-P INPUT ACCEPT\n===MODS===\n", nil
	})

	det, err := iptables.New().Probe(context.Background(), runner, linuxFacts())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "active" || !strings.Contains(det.Details, "0 rules") {
		t.Fatalf("expected active detection from chain policy, got %+v", det)
	}
}

func TestProbe_InstalledWithoutRulesIsInactive(t *testing.T) {
	runner := funcRunner(func(cmd string) (string, error) {
		if strings.Contains(cmd, "command -v iptables") {
			return "/usr/sbin/iptables\n", nil
		}
		return "NO_FIREWALLD\n===RULES===\nNO_RULES\n===MODS===\n", nil
	})

	det, err := iptables.New().Probe(context.Background(), runner, linuxFacts())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "inactive" {
		t.Fatalf("expected inactive detection, got %+v", det)
	}
}
