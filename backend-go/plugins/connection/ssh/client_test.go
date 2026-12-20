package ssh_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

func mockServerFacts(t *testing.T, addr string) plugin.HostFacts {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("failed to split mock server address %q: %v", addr, err)
	}
	return plugin.HostFacts{
		NodeID:    "node-ssh-1",
		OSFamily:  "linux",
		HostRoute: host,
		Overrides: map[string]string{
			"port":     port,
			"user":     "testuser",
			"password": "secret",
		},
	}
}

func TestPlugin_GetClientCachesAndEvicts(t *testing.T) {
	addr, cleanup := startMockSSHServer(t, false)
	defer cleanup()
	p := sshplugin.New()
	facts := mockServerFacts(t, addr)

	c1, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient failed: %v", err)
	}
	c2, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("second GetClient failed: %v", err)
	}
	if c1 != c2 {
		t.Fatal("expected the second GetClient call to return the cached client")
	}

	// A different user/port forms a different cache key and must not evict c1.
	other := plugin.HostFacts{HostRoute: facts.HostRoute, Overrides: map[string]string{"port": "1", "user": "other"}}
	p.EvictClient(other)
	if c3, err := p.GetClient(facts); err != nil || c3 != c1 {
		t.Fatalf("expected cached client to survive eviction of another key, got %v (err %v)", c3, err)
	}

	p.EvictClient(facts)
	p.EvictClient(facts)              // already evicted: no-op branch
	p.EvictClient(plugin.HostFacts{}) // empty host route: early return

	c4, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient after eviction failed: %v", err)
	}
	if c4 == c1 {
		t.Fatal("expected a fresh client after eviction")
	}
}

func TestPlugin_GetClientReplacesStaleClient(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	p := sshplugin.New()
	facts := mockServerFacts(t, srv.Addr())

	c1, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient failed: %v", err)
	}
	// Closing the cached client is not an honest stale simulation: the
	// keepalive probe is SendRequest(..., wantReply=false), which only reports
	// that the request packet was written to the mux, and x/crypto's Close can
	// return while the mux reader is still blocked on the socket (the fd is
	// only closed once the last reference drops). A write racing that close
	// therefore still "succeeds". Kill the connection from the server side and
	// wait for the client's mux loop to observe EOF and close its transport, so
	// the probe is guaranteed to see a dead connection.
	srv.CloseConnections()
	if err := c1.Wait(); err == nil {
		t.Fatal("expected the client mux loop to shut down after the server closed the connection")
	}

	c2, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient after stale client failed: %v", err)
	}
	if c2 == c1 {
		t.Fatal("expected GetClient to replace the stale cached client")
	}
}

// TestPlugin_GetClientConcurrentMissKeepsOneCachedClient pins the cache entry
// contract for concurrent misses: the caller that finishes dialing second must
// adopt the entry already in the cache instead of overwriting it (which leaked
// a live client and made later GetClient calls return a different client for
// the same key).
func TestPlugin_GetClientConcurrentMissKeepsOneCachedClient(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	p := sshplugin.New()
	facts := mockServerFacts(t, srv.Addr())

	// Seed the cache, then kill the seeded client so the next GetClient takes
	// the probe-failure path and reconnects.
	seeded, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient failed: %v", err)
	}
	srv.CloseConnections()
	if err := seeded.Wait(); err == nil {
		t.Fatal("expected the seeded client mux loop to shut down after the server closed the connection")
	}

	// Hold the first reconnection before its SSH handshake completes, so the
	// second caller is guaranteed to run while the first one is still dialing.
	held, release := srv.HoldNextConnection()
	defer release()

	type result struct {
		client *ssh.Client
		err    error
	}
	firstCh := make(chan result, 1)
	go func() {
		c, err := p.GetClient(facts)
		firstCh <- result{client: c, err: err}
	}()

	<-held

	second, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("second GetClient failed: %v", err)
	}

	release()
	first := <-firstCh
	if first.err != nil {
		t.Fatalf("first GetClient failed: %v", first.err)
	}
	if first.client != second {
		t.Fatal("expected both concurrent GetClient callers to share the single cached client")
	}

	third, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("third GetClient failed: %v", err)
	}
	if third != second {
		t.Fatal("expected the cache to keep the shared client")
	}
}

func TestPlugin_GetClientErrors(t *testing.T) {
	p := sshplugin.New()

	if _, err := p.GetClient(plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "hostRoute is required") {
		t.Fatalf("expected hostRoute error, got %v", err)
	}

	// Reserve then release a port so dialing it is guaranteed to be refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	facts := mockServerFacts(t, addr)
	if _, err := p.GetClient(facts); err == nil || !strings.Contains(err.Error(), "failed to dial ssh") {
		t.Fatalf("expected dial error, got %v", err)
	}
}

func TestPlugin_GetClientHandshakeFailure(t *testing.T) {
	addr, cleanup := startMockSSHServer(t, false)
	defer cleanup()
	p := sshplugin.New()
	facts := mockServerFacts(t, addr)
	facts.Overrides["password"] = "wrong"

	if _, err := p.GetClient(facts); err == nil || !strings.Contains(err.Error(), "ssh handshake failed") {
		t.Fatalf("expected handshake error, got %v", err)
	}
}

func TestPlugin_ProbeBranches(t *testing.T) {
	p := sshplugin.New()
	ctx := context.Background()

	// Nil runner and unreachable facts: NewRunner fails, reported as OFFLINE.
	det, err := p.Probe(ctx, nil, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe returned unexpected error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error == "" {
		t.Errorf("expected OFFLINE detection for bad facts, got %+v", det)
	}

	// Failing runner: reported as UNREACHABLE.
	det, err = p.Probe(ctx, &fakeSSHRunner{err: errors.New("connection reset")}, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe returned unexpected error: %v", err)
	}
	if det.Detected || det.Status != "UNREACHABLE" || !strings.Contains(det.Error, "connection reset") {
		t.Errorf("expected UNREACHABLE detection for failing runner, got %+v", det)
	}

	// Nil runner but a reachable host: Probe builds the runner itself.
	addr, cleanup := startMockSSHServer(t, true)
	defer cleanup()
	host, port, _ := net.SplitHostPort(addr)
	facts := plugin.HostFacts{HostRoute: host, Overrides: map[string]string{"port": port}}
	det, err = p.Probe(ctx, nil, facts)
	if err != nil {
		t.Fatalf("Probe returned unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Errorf("expected ONLINE detection, got %+v", det)
	}
	if det.Details != "echo-output" {
		t.Errorf("expected trimmed command output %q, got %q", "echo-output", det.Details)
	}
}

func TestPlugin_ReadDefaultsAndInvalidOverrides(t *testing.T) {
	p := sshplugin.New()
	ctx := context.Background()
	runner := &fakeSSHRunner{output: "OpenSSH_9.6p1\n"}

	readInfo := func(t *testing.T, facts plugin.HostFacts) map[string]any {
		t.Helper()
		data, err := p.Read(ctx, runner, facts)
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
		payload, ok := data.(map[string]any)
		if !ok {
			t.Fatalf("expected map[string]any, got %T", data)
		}
		info, ok := payload["ssh"].(map[string]any)
		if !ok {
			t.Fatalf("expected ssh map, got %+v", payload)
		}
		return info
	}

	info := readInfo(t, plugin.HostFacts{HostRoute: "host-a"})
	if info["user"] != sshplugin.DefaultUser || info["port"] != sshplugin.DefaultPort {
		t.Errorf("expected default user/port, got %+v", info)
	}

	for _, port := range []string{"not-a-port", "0", "65536"} {
		info := readInfo(t, plugin.HostFacts{HostRoute: "host-a", Overrides: map[string]string{"port": port}})
		if info["port"] != sshplugin.DefaultPort {
			t.Errorf("expected invalid port %q to fall back to %d, got %v", port, sshplugin.DefaultPort, info["port"])
		}
	}

	info = readInfo(t, plugin.HostFacts{HostRoute: "host-a", Overrides: map[string]string{"user": "   "}})
	if info["user"] != sshplugin.DefaultUser {
		t.Errorf("expected blank user override to fall back to %q, got %v", sshplugin.DefaultUser, info["user"])
	}
}

func TestPlugin_ReadAgentAvailability(t *testing.T) {
	p := sshplugin.New()
	runner := &fakeSSHRunner{output: "OpenSSH_9.6p1"}

	t.Run("agent present", func(t *testing.T) {
		t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))
		data, err := p.Read(context.Background(), runner, plugin.HostFacts{HostRoute: "host-a"})
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
		info := data.(map[string]any)["ssh"].(map[string]any)
		if info["agentAvailable"] != true {
			t.Errorf("expected agentAvailable=true, got %+v", info)
		}
	})

	t.Run("agent absent", func(t *testing.T) {
		t.Setenv("SSH_AUTH_SOCK", "")
		want := fallbackAgentSocketExists()
		data, err := p.Read(context.Background(), runner, plugin.HostFacts{HostRoute: "host-a"})
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
		info := data.(map[string]any)["ssh"].(map[string]any)
		if info["agentAvailable"] != want {
			t.Errorf("expected agentAvailable=%v, got %+v", want, info)
		}
	})
}

func TestPlugin_NewRunnerError(t *testing.T) {
	p := sshplugin.New()
	if _, err := p.NewRunner(plugin.HostFacts{}); err == nil {
		t.Fatal("expected NewRunner to fail without a host route")
	}
}
