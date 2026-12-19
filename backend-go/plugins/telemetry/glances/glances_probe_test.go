package glances_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/telemetry/glances"
)

func TestProbe_GlancesCLITierWhenDaemonAbsent(t *testing.T) {
	runner := &mockRunner{responses: map[string]string{
		"command -v glances": "/usr/bin/glances\n",
	}}

	det, err := glances.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("detection = %+v, want ONLINE", det)
	}
	if det.Details != "Glances CLI available" {
		t.Errorf("Details = %q, want Glances CLI available", det.Details)
	}
}

func TestProbe_UnavailableWhenNoTierDetected(t *testing.T) {
	det, err := glances.New().Probe(context.Background(), &mockRunner{}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("detection = %+v, want UNAVAILABLE", det)
	}
	if det.Error != "neither glances nor readable /proc/stat found" {
		t.Errorf("Error = %q", det.Error)
	}
}
