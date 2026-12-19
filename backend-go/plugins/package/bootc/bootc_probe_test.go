package bootc

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// TestProbe_DetectsBootcVersion covers the ONLINE success path: a runnable
// bootc binary reports its version and the probe surfaces it as details.
func TestProbe_DetectsBootcVersion(t *testing.T) {
	r := &fakeRunner{output: "  bootc 1.1.0  \n"}

	d, err := New().Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !d.Detected || d.Status != "ONLINE" {
		t.Fatalf("expected ONLINE detection, got %+v", d)
	}
	if d.Details != "bootc 1.1.0" {
		t.Errorf("Details = %q, want trimmed version output", d.Details)
	}
	if d.Error != "" {
		t.Errorf("Error = %q, want empty on success", d.Error)
	}
	if !strings.Contains(r.lastCmd, "command -v bootc") || !strings.Contains(r.lastCmd, "bootc --version") {
		t.Errorf("Probe did not verify the bootc binary; ran %q", r.lastCmd)
	}
}

// TestProbe_BlankOutputIsUnavailable covers a runner that succeeds but prints
// nothing: the binary is treated as unavailable rather than detected.
func TestProbe_BlankOutputIsUnavailable(t *testing.T) {
	r := &fakeRunner{output: " \n\t "}

	d, err := New().Probe(context.Background(), r, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if d.Detected || d.Status != "UNAVAILABLE" {
		t.Errorf("expected UNAVAILABLE for blank output, got %+v", d)
	}
}
