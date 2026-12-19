package local_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	localplugin "air-traffic-control/backend/plugins/connection/local"
)

func TestRead_NilRunnerAndDefaultRoute(t *testing.T) {
	p := localplugin.New()

	// A nil runner is resolved through NewRunner, and an empty host route
	// defaults to loopback.
	got, err := p.Read(context.Background(), nil, plugin.HostFacts{NodeID: "controller"})
	if err != nil {
		t.Fatalf("Read with nil runner failed: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}
	if m["hostRoute"] != "127.0.0.1" {
		t.Errorf("hostRoute = %v, want 127.0.0.1", m["hostRoute"])
	}
	conn, ok := m["connection"].(map[string]any)
	if !ok {
		t.Fatalf("expected connection map, got %T", m["connection"])
	}
	if conn["hostRoute"] != "127.0.0.1" {
		t.Errorf("connection hostRoute = %v, want 127.0.0.1", conn["hostRoute"])
	}
	if m["uname"] == "" || conn["uname"] == "" {
		t.Error("expected uname details from the default runner")
	}
}

func TestRead_ExplicitRouteIsPreserved(t *testing.T) {
	p := localplugin.New()
	route := " 10.0.0.5 "

	got, err := p.Read(context.Background(), &fakeRunner{output: "Linux controller"}, plugin.HostFacts{HostRoute: route})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m := got.(map[string]any)
	if m["hostRoute"] != "10.0.0.5" {
		t.Errorf("hostRoute = %v, want trimmed explicit route", m["hostRoute"])
	}
}
