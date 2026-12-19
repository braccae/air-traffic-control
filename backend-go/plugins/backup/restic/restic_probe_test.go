package restic_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestProbe_NilRunner(t *testing.T) {
	det, err := resticPlugin(t).Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe(nil runner) error = %v", err)
	}
	if det.Detected {
		t.Errorf("Detected = true, want false")
	}
	if det.Status != "OFFLINE" {
		t.Errorf("Status = %q, want OFFLINE", det.Status)
	}
	if det.Error != "runner is nil" {
		t.Errorf("Error = %q, want runner is nil", det.Error)
	}
}

func TestProbe_RunnerErrorIsUnavailable(t *testing.T) {
	det, err := resticPlugin(t).Probe(context.Background(), &captureRunner{err: errors.New("command not found")}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if det.Detected {
		t.Errorf("Detected = true, want false")
	}
	if det.Status != "UNAVAILABLE" {
		t.Errorf("Status = %q, want UNAVAILABLE", det.Status)
	}
	if det.Error != "restic binary not found" {
		t.Errorf("Error = %q, want restic binary not found", det.Error)
	}
}

func TestProbe_WhitespaceOutputIsUnavailable(t *testing.T) {
	det, err := resticPlugin(t).Probe(context.Background(), &captureRunner{output: " \n\t "}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("detection = %+v, want UNAVAILABLE", det)
	}
}

func TestProbe_Detected(t *testing.T) {
	runner := &captureRunner{output: "/usr/bin/restic\n"}
	det, err := resticPlugin(t).Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || det.Details != "restic binary installed" {
		t.Errorf("detection = %+v, want ONLINE", det)
	}
	if runner.command != "command -v restic" {
		t.Errorf("probe command = %q, want command -v restic", runner.command)
	}
}
