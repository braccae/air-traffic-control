package agent_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/agent"
	"air-traffic-control/backend/pkg/plugin"
	agentconn "air-traffic-control/backend/plugins/connection/agent"
)

// installDefaultServer publishes server as the process-wide agent server for
// the duration of the test, restoring the previous pointer afterwards.
func installDefaultServer(t *testing.T, server *agent.Server) {
	t.Helper()
	previous := agent.DefaultServer()
	agent.SetDefaultServer(server)
	t.Cleanup(func() { agent.SetDefaultServer(previous) })
}

// TestDefaultSessionSourceWithoutServer covers the nil-server arm of
// defaultSessionSource.Session: with no agent transport enabled the plugin
// must report a missing session instead of panicking on a nil server.
func TestDefaultSessionSourceWithoutServer(t *testing.T) {
	installDefaultServer(t, nil)
	if agent.DefaultServer() != nil {
		t.Fatal("the default server must be cleared for this test")
	}
	p := agentconn.New()
	_, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a"})
	if err == nil || !strings.Contains(err.Error(), "no live agent session") {
		t.Fatalf("NewRunner without a default server = %v, want a no live session error", err)
	}
}

// TestDefaultSessionSourceRegistryMiss covers the registry-miss arm: a real
// server is installed but the host was never enrolled, so the registry has no
// session for it.
func TestDefaultSessionSourceRegistryMiss(t *testing.T) {
	_, server := newTestAgentAPI(t)
	installDefaultServer(t, server)

	p := agentconn.New()
	_, err := p.NewRunner(plugin.HostFacts{NodeID: "never-enrolled"})
	if err == nil || !strings.Contains(err.Error(), `no live agent session for host "never-enrolled"`) {
		t.Fatalf("NewRunner for an unregistered host = %v", err)
	}
}

// The registry-hit arm of defaultSessionSource.Session is a ceiling: the
// registry only accepts *agent.Session (pkg/agent/registry.go Register) and
// the only constructor is the unexported newSession used by Server.Connect
// over a live mTLS stream, so no offline test can populate it.

// TestNewWithNilSessionSourceFallsBack covers the nil-source fallback of
// NewWithSessionSource and proves the fallback is the default source by
// consulting the process-wide server.
func TestNewWithNilSessionSourceFallsBack(t *testing.T) {
	installDefaultServer(t, nil)
	p := agentconn.NewWithSessionSource(nil)

	// No default server: the fallback source must handle the nil server.
	if _, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a"}); err == nil || !strings.Contains(err.Error(), "no live agent session") {
		t.Fatalf("NewRunner with a nil source and no server = %v", err)
	}

	// With a server installed the same plugin instance resolves through it.
	_, server := newTestAgentAPI(t)
	installDefaultServer(t, server)
	if _, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a"}); err == nil || !strings.Contains(err.Error(), "no live agent session") {
		t.Fatalf("NewRunner with a nil source and an installed server = %v", err)
	}
}

// TestRequirementsAreEmpty covers Requirements: the agent binary is enrolled
// by the operator, so the plugin declares no host packages or collections.
func TestRequirementsAreEmpty(t *testing.T) {
	req := agentconn.New().Requirements()
	if len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Fatalf("Requirements = %+v, want the zero value", req)
	}
}
