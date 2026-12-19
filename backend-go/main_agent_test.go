package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	agenttransport "air-traffic-control/backend/pkg/agent"
	agentconn "air-traffic-control/backend/plugins/connection/agent"
)

// TestServerMux_AgentTransportOptIn proves the agent listener is off unless
// enabled and that enabling it mounts the control-plane API.
func TestServerMux_AgentTransportOptIn(t *testing.T) {
	// Disabled by default: no listener, no routes.
	mux, _, services := newServerMux(nil, nil, "", nil)
	if agenttransport.DefaultServer() != nil {
		t.Fatal("the agent transport must not start by default")
	}
	if rec := serveTestMux(mux, http.MethodGet, "/api/agent/status"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/agent/status while disabled = %d, want 404", rec.Code)
	}
	services.Stop(context.Background())

	// Enabled through the environment (the deployment-time override).
	dir := t.TempDir()
	t.Setenv(agentconn.EnvEnabled, "1")
	t.Setenv(agentconn.EnvListen, "127.0.0.1:0")
	t.Setenv(agentconn.EnvCADir, filepath.Join(dir, "ca"))
	t.Setenv(agentconn.EnvAuditLog, filepath.Join(dir, "audit.jsonl"))

	mux, _, services = newServerMux(nil, nil, "", nil)
	t.Cleanup(func() {
		services.Stop(context.Background())
		agenttransport.SetDefaultServer(nil)
	})
	server := agenttransport.DefaultServer()
	if server == nil {
		t.Fatal("expected the agent transport to start when enabled")
	}
	if server.Addr() == nil {
		t.Fatal("expected a bound agent listener")
	}

	rec := serveTestMux(mux, http.MethodGet, "/api/agent/status")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/status = %d: %s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status["enabled"] != true {
		t.Errorf("unexpected status: %+v", status)
	}
}
