package tailscale

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTailscaleCLI puts a stub `tailscale` executable first on PATH so
// GetLocalStatus parses deterministic JSON instead of the host's real daemon.
func fakeTailscaleCLI(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "tailscale")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write fake tailscale: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const fakeHostStatusJSON = `{"Self":{"ID":"n1","HostName":"atc","DNSName":"atc-1.tailnet.ts.net.","TailscaleIPs":["100.64.0.5","fd7a:115c::5"],"Online":true},"BackendState":"Running","Peer":{"p1":{"HostName":"peer"}}}`

const fakeHostStatusNeedsLogin = `{"Self":{"ID":"","HostName":"atc","Online":false},"BackendState":"NeedsLogin","Peer":{}}`

// hostSocketPlugin enables the local-dev host-socket fallback against a stubbed
// active host daemon. Its state dir is outside /tmp so ensureTsnet never runs
// the legacy state migration.
func hostSocketPlugin(t *testing.T) *Plugin {
	t.Helper()
	store := withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")
	t.Setenv("TS_CONTROL_URL", "")
	if err := store.Save(SettingsPageID, map[string]any{
		FieldFallbackHostSocket: true,
		FieldStateDir:           nonTmpDir(t),
		FieldProxyMode:          "off",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	orig := tailscaledActive
	tailscaledActive = func() bool { return true }
	t.Cleanup(func() { tailscaledActive = orig })
	return New()
}

func TestSelfStatusReportsHostSocketIdentity(t *testing.T) {
	fakeTailscaleCLI(t, "printf '%s\\n' '"+fakeHostStatusJSON+"'")
	p := hostSocketPlugin(t)

	st := p.SelfStatus(context.Background())
	if st.Error != "" {
		t.Fatalf("SelfStatus error = %q", st.Error)
	}
	if st.Mode != "host-socket" {
		t.Fatalf("Mode = %q, want host-socket", st.Mode)
	}
	if !st.Connected || !st.Online || st.BackendState != "Running" {
		t.Fatalf("connection state = %+v", st)
	}
	if st.NodeID != "n1" || st.DNSName != "atc-1.tailnet.ts.net." {
		t.Fatalf("identity = node %q dns %q", st.NodeID, st.DNSName)
	}
	if st.Hostname != "atc-1" || st.RequestedHostname != "atc" {
		t.Fatalf("hostname = %q requested = %q", st.Hostname, st.RequestedHostname)
	}
	if len(st.TailscaleIPs) != 2 || st.TailscaleIPs[0] != "100.64.0.5" {
		t.Fatalf("TailscaleIPs = %v", st.TailscaleIPs)
	}
	if st.PeerCount != 1 {
		t.Fatalf("PeerCount = %d", st.PeerCount)
	}
	if st.LastUpAt == "" {
		t.Fatal("LastUpAt empty while connected")
	}
	if st.Proxy.Mode != "off" {
		t.Fatalf("Proxy = %+v, want off", st.Proxy)
	}
}

func TestSelfStatusSurfacesHostSocketFailure(t *testing.T) {
	fakeTailscaleCLI(t, "exit 1")
	p := hostSocketPlugin(t)

	st := p.SelfStatus(context.Background())
	if st.Mode != "host-socket" {
		t.Fatalf("Mode = %q", st.Mode)
	}
	if !strings.Contains(st.Error, "host tailscaled status unavailable") {
		t.Fatalf("Error = %q, want the host status failure", st.Error)
	}
	if st.Connected || st.LastUpAt != "" {
		t.Fatalf("status claims a connection that does not exist: %+v", st)
	}
}

func TestSelfStatusReportsTsnetStartFailure(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p := New(WithAuthKey("tskey-auth-test"), WithStateDir(nonTmpDir(t)))
	p.tsServer = badTsnetServer(t)
	p.tsDialer = &tsnetDialer{srv: p.tsServer}
	cfg := p.effectiveSettings()
	p.tsnetFP = cfg.fingerprint()
	p.tsnetAuth = cfg.AuthKey
	t.Cleanup(func() { _ = p.Close() })

	st := p.SelfStatus(context.Background())
	if st.Mode != "tsnet" {
		t.Fatalf("Mode = %q, want tsnet", st.Mode)
	}
	if !st.Configured {
		t.Fatal("Configured = false although an auth key is set")
	}
	if !strings.Contains(st.Error, "tsnet node is not connected") {
		t.Fatalf("Error = %q, want the real start failure", st.Error)
	}
}

func TestEnsureTsnetRebuildsWhenSettingsChange(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	stateDir := nonTmpDir(t)
	stateFile := filepath.Join(stateDir, "tailscaled.state")
	if err := os.WriteFile(stateFile, []byte("old-node-state"), 0o600); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	p := New(WithAuthKey("tskey-auth-new"), WithStateDir(stateDir))
	old := badTsnetServer(t)
	p.tsServer = old
	p.tsnetFP = "stale-fingerprint"
	p.tsnetAuth = "tskey-auth-old"
	t.Cleanup(func() { _ = p.Close() })

	dialer, err := p.ensureTsnet()
	if err != nil {
		t.Fatalf("ensureTsnet: %v", err)
	}
	if _, ok := dialer.(*tsnetDialer); !ok {
		t.Fatalf("dialer = %T, want *tsnetDialer", dialer)
	}
	if p.tsServer == old {
		t.Fatal("stale tsnet server was reused after the configuration changed")
	}
	if p.tsnetAuth != "tskey-auth-new" || p.tsnetFP != p.effectiveSettings().fingerprint() {
		t.Fatalf("cached identity = (%q, %q)", p.tsnetAuth, p.tsnetFP)
	}
	// A changed auth key must discard the old registration state.
	if _, err := os.Stat(stateFile); !os.IsNotExist(err) {
		t.Fatalf("state file survived an auth key change (err=%v)", err)
	}
}

func TestEnsureTsnetKeepsStateWhenAuthKeyUnchanged(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	stateDir := nonTmpDir(t)
	stateFile := filepath.Join(stateDir, "tailscaled.state")
	if err := os.WriteFile(stateFile, []byte("registered-node-state"), 0o600); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	p := New(WithAuthKey("tskey-auth-same"), WithStateDir(stateDir))
	p.tsServer = badTsnetServer(t)
	p.tsnetFP = "stale-fingerprint"
	p.tsnetAuth = "tskey-auth-same"
	t.Cleanup(func() { _ = p.Close() })

	if _, err := p.ensureTsnet(); err != nil {
		t.Fatalf("ensureTsnet: %v", err)
	}
	if _, err := os.Stat(stateFile); err != nil {
		t.Fatalf("state file was discarded although the auth key did not change: %v", err)
	}
}

func TestRepairReturnsEarlyWhenHealthy(t *testing.T) {
	fakeTailscaleCLI(t, "printf '%s\\n' '"+fakeHostStatusJSON+"'")
	p := hostSocketPlugin(t)

	st, steps, err := p.Repair(context.Background())
	if err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if !st.Connected || !st.Online {
		t.Fatalf("Repair status = %+v", st)
	}
	if len(steps) != 1 || !strings.Contains(steps[0], "already healthy") {
		t.Fatalf("steps = %v", steps)
	}
}

func TestRepairStopsWhenContextIsCanceled(t *testing.T) {
	fakeTailscaleCLI(t, "printf '%s\\n' '"+fakeHostStatusNeedsLogin+"'")
	p := hostSocketPlugin(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	st, steps, err := p.Repair(ctx)
	if err == nil {
		t.Fatalf("Repair returned nil error for a canceled context (status %+v, steps %v)", st, steps)
	}
	if st.Connected {
		t.Fatalf("Repair status claims a connection: %+v", st)
	}
}

func TestWatchdogLoopStopsOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Must return immediately instead of waiting for the 30s ticker.
	New().watchdogLoop(ctx)
}
