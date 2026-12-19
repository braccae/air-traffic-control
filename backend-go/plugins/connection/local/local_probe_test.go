package local_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	localplugin "air-traffic-control/backend/plugins/connection/local"
)

func TestProbe_NilRunnerUsesDefaultRunner(t *testing.T) {
	p := localplugin.New()
	facts := plugin.HostFacts{NodeID: "controller", OSFamily: "linux", HostRoute: "127.0.0.1"}

	det, err := p.Probe(context.Background(), nil, facts)
	if err != nil {
		t.Fatalf("Probe with nil runner failed: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Errorf("expected detected ONLINE probe, got %+v", det)
	}
	if det.Details == "" {
		t.Error("expected uname details from the default runner")
	}
}
