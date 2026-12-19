package iptables_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/plugins/firewall/iptables"
)

func TestRead_NilRunnerFails(t *testing.T) {
	if _, err := iptables.New().Read(context.Background(), nil, linuxFacts()); err == nil {
		t.Fatal("expected an error for a nil runner")
	}
}

func TestRead_RunnerErrorIsReturned(t *testing.T) {
	sentinel := errors.New("connection reset by peer")
	runner := funcRunner(func(string) (string, error) { return "", sentinel })

	if _, err := iptables.New().Read(context.Background(), runner, linuxFacts()); !errors.Is(err, sentinel) {
		t.Fatalf("Read error = %v, want %v", err, sentinel)
	}
}

func TestRead_FallbackOutputIsInactive(t *testing.T) {
	runner := funcRunner(func(string) (string, error) {
		return "NO_IPTABLES\n===IP6===\nNO_IP6TABLES\n===NAT===\nNO_IPTABLES\n", nil
	})

	data, err := iptables.New().Read(context.Background(), runner, linuxFacts())
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m := data.(map[string]any)
	if m["status"] != "inactive" {
		t.Errorf("status = %v, want inactive", m["status"])
	}
	if rules := m["rules"].([]iptables.ParsedFirewallRule); len(rules) != 0 {
		t.Errorf("expected no rules, got %+v", rules)
	}
}

func TestRead_IPv6RulesAndPorts(t *testing.T) {
	runner := funcRunner(func(string) (string, error) {
		return "NO_IPTABLES\n===IP6===\n" +
			"-P INPUT ACCEPT\n" +
			"-A INPUT -p tcp --dport 2222 -j ACCEPT\n" +
			"-A INPUT -p udp --dport 53 -j DROP\n" +
			"===NAT===\n" +
			"-A POSTROUTING -j MASQUERADE\n", nil
	})

	data, err := iptables.New().Read(context.Background(), runner, linuxFacts())
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m := data.(map[string]any)
	if m["status"] != "active" {
		t.Errorf("status = %v, want active", m["status"])
	}
	if m["masquerade"] != true {
		t.Errorf("masquerade = %v, want true", m["masquerade"])
	}
	ports := m["ports"].([]string)
	if len(ports) != 1 || ports[0] != "2222/tcp" {
		t.Errorf("ports = %v, want [2222/tcp]", ports)
	}
}
