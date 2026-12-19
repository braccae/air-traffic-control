package tailscale

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// failingRunner simulates a transport-level failure for every command.
type failingRunner struct{ err error }

func (f failingRunner) RunCommand(context.Context, string) (string, error) {
	return "", f.err
}

func TestProbeCommandErrorIsUnavailable(t *testing.T) {
	det, err := New().Probe(context.Background(), failingRunner{err: errors.New("ssh: connection refused")}, plugin.HostFacts{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("expected UNAVAILABLE detection on command error, got %+v", det)
	}
	if det.Error != "tailscale status command failed or tailscale not running" {
		t.Errorf("Error = %q", det.Error)
	}
}

func TestProbeInvalidStatusJSONIsUnavailable(t *testing.T) {
	r := &fakeRunner{responses: map[string]string{"status --json": `{"BackendState": `}}
	det, err := New().Probe(context.Background(), r, plugin.HostFacts{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("expected UNAVAILABLE detection on invalid JSON, got %+v", det)
	}
	if det.Error != "failed to parse tailscale status json" {
		t.Errorf("Error = %q", det.Error)
	}
}

func TestProbeDefaultsMissingBackendStateToOnline(t *testing.T) {
	r := &fakeRunner{responses: map[string]string{"status --json": `{"Peer": {}}`}}
	det, err := New().Probe(context.Background(), r, plugin.HostFacts{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("expected detected ONLINE when BackendState is absent, got %+v", det)
	}
	if !strings.Contains(det.Details, "0 peer(s)") {
		t.Errorf("Details = %q, want 0 peer(s)", det.Details)
	}
}
