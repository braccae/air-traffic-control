package tailscale

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestReadNilRunnerReturnsError(t *testing.T) {
	_, err := New().Read(context.Background(), nil, plugin.HostFacts{NodeID: "node-1"})
	if err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("expected runner is nil error, got %v", err)
	}
}

func TestReadCommandErrorPropagates(t *testing.T) {
	want := errors.New("ssh: handshake failed")
	_, err := New().Read(context.Background(), failingRunner{err: want}, plugin.HostFacts{NodeID: "node-1"})
	if !errors.Is(err, want) {
		t.Fatalf("Read error = %v, want %v", err, want)
	}
}

func TestReadInvalidStatusJSONReturnsError(t *testing.T) {
	r := &fakeRunner{responses: map[string]string{"status --json": `not json`}}
	_, err := New().Read(context.Background(), r, plugin.HostFacts{NodeID: "node-1"})
	if err == nil || !strings.Contains(err.Error(), "invalid tailscale status json") {
		t.Fatalf("expected invalid tailscale status json error, got %v", err)
	}
}

func TestReadSkipsNonMapPeerEntry(t *testing.T) {
	r := &fakeRunner{responses: map[string]string{
		"status --json": `{"Peer": {"nodekey:bad": "not-a-map", "nodekey:good": {"HostName": "good"}}}`,
	}}
	got, err := New().Read(context.Background(), r, plugin.HostFacts{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	result := got.(ReadResult)
	if len(result.Peers) != 1 || result.Peers[0].Key != "nodekey:good" || result.Peers[0].HostName != "good" {
		t.Fatalf("expected only the map-shaped peer, got %+v", result.Peers)
	}
}

func TestReadInvalidPrefsJSONLeavesZeroPrefs(t *testing.T) {
	r := &fakeRunner{responses: map[string]string{
		"status --json": `{"BackendState": "Running"}`,
		"debug prefs":   `{"CorpDNS": tru`,
	}}
	got, err := New().Read(context.Background(), r, plugin.HostFacts{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	result := got.(ReadResult)
	if result.Prefs.AcceptDNS || result.Prefs.SSH || result.Prefs.Hostname != "" {
		t.Errorf("expected zero-value prefs for unparseable output, got %+v", result.Prefs)
	}
}

func TestParsePrefsPrefersExitNodeIPOverID(t *testing.T) {
	prefs := parsePrefs(map[string]any{
		"ExitNodeIP": "100.64.0.9",
		"ExitNodeID": "nodeid-fallback",
		"Hostname":   "dev-pc",
	})
	if prefs.ExitNode != "100.64.0.9" {
		t.Errorf("ExitNode = %q, want ExitNodeIP to win", prefs.ExitNode)
	}

	prefs = parsePrefs(map[string]any{"ExitNodeID": "nodeid-fallback"})
	if prefs.ExitNode != "nodeid-fallback" {
		t.Errorf("ExitNode = %q, want ExitNodeID fallback", prefs.ExitNode)
	}
}
