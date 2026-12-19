package tailscale

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"tailscale.com/tsnet"
)

// badTsnetServer returns a tsnet.Server whose state directory is a regular
// file. Starting it fails immediately in MkdirAll/Stat, before any network or
// goroutine is created, which keeps these tests hermetic while still exercising
// the real tsnet error paths.
func badTsnetServer(t *testing.T) *tsnet.Server {
	t.Helper()
	notADir := t.TempDir() + "/state"
	if err := os.WriteFile(notADir, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("seed state file: %v", err)
	}
	return &tsnet.Server{Dir: notADir}
}

// nonTmpDir is a scratch directory outside /tmp. ensureTsnet migrates any
// /tmp-based tsnet state dir to the data store, which would replace an
// intentionally broken server with a real one and make the test touch the
// network.
func nonTmpDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "atc-tailscale-test-")
	if err != nil {
		t.Fatalf("create non-tmp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestTsnetStartErrorIncludesBackendError(t *testing.T) {
	srv := badTsnetServer(t)

	err := tsnetStartError(srv, errors.New("up failed"))
	if err == nil {
		t.Fatal("tsnetStartError returned nil")
	}
	if !strings.Contains(err.Error(), "tsnet node is not connected") {
		t.Fatalf("error %q does not explain the node state", err)
	}
	if !strings.Contains(err.Error(), "backend error: up failed") {
		t.Fatalf("error %q lost the underlying backend error", err)
	}
}

func TestEnsureRunningShortCircuitsWhenReady(t *testing.T) {
	td := &tsnetDialer{ready: true}
	if err := td.ensureRunning(context.Background()); err != nil {
		t.Fatalf("ensureRunning on a ready dialer = %v, want nil", err)
	}
}

func TestEnsureRunningCachesFailureDuringCooldown(t *testing.T) {
	td := &tsnetDialer{srv: badTsnetServer(t)}

	first := td.ensureRunning(context.Background())
	if first == nil {
		t.Fatal("ensureRunning succeeded against a server that cannot start")
	}

	// A second call inside the cooldown must return the cached failure without
	// touching the server again.
	start := td.lastErrAt
	second := td.ensureRunning(context.Background())
	if second == nil {
		t.Fatal("second ensureRunning succeeded")
	}
	if second.Error() != first.Error() {
		t.Fatalf("second error = %q, want the cached %q", second, first)
	}
	if !td.lastErrAt.Equal(start) {
		t.Fatalf("cached failure timestamp changed: %v -> %v", start, td.lastErrAt)
	}
}

func TestTsnetDialerDialWrapsCachedFailure(t *testing.T) {
	td := &tsnetDialer{srv: badTsnetServer(t)}
	_, _ = td.Dial(context.Background(), "tcp", "100.64.0.1:22")

	if _, err := td.Dial(context.Background(), "tcp", "100.64.0.1:22"); err == nil {
		t.Fatal("Dial succeeded while the node is known to be unregistered")
	} else if !strings.Contains(err.Error(), "tsnet not ready") {
		t.Fatalf("Dial error = %q, want the not-ready wrapper", err)
	}
}

func TestPluginDialUsesInjectedDialer(t *testing.T) {
	echoAddr := startEchoServer(t)
	p := New()
	p.SetDialer(directDialer{})

	conn, err := p.Dial(context.Background(), "tcp", echoAddr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("hi")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != "hi" {
		t.Fatalf("echo = %q", buf)
	}
}

type failingDialer struct{ err error }

func (d failingDialer) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, d.err
}

func TestPluginDialPropagatesDialerError(t *testing.T) {
	p := New()
	p.SetDialer(failingDialer{err: errors.New("dial boom")})

	if _, err := p.Dial(context.Background(), "tcp", "100.64.0.1:22"); err == nil {
		t.Fatal("Dial succeeded although the dialer failed")
	} else if !strings.Contains(err.Error(), "dial boom") {
		t.Fatalf("Dial error = %q, want the dialer failure", err)
	}
}

func TestPluginDialFailsWithoutAuthKey(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	p := New(WithStateDir(t.TempDir()))
	if _, err := p.Dial(context.Background(), "tcp", "100.64.0.1:22"); err == nil {
		t.Fatal("Dial succeeded without an auth key or fallback")
	} else if !strings.Contains(err.Error(), "no auth key configured") {
		t.Fatalf("Dial error = %q", err)
	}
}

func TestTsnetPingOfflineBranches(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	// No auth key: ensureTsnet fails before any tsnet server exists.
	if _, _, _, err := New(WithStateDir(t.TempDir())).TsnetPing(context.Background(), "100.64.0.1"); err == nil {
		t.Fatal("TsnetPing succeeded without a configured node")
	}

	// An injected dialer means host-socket mode: tsnet is not the transport.
	p := New()
	p.SetDialer(directDialer{})
	_, _, _, err := p.TsnetPing(context.Background(), "100.64.0.1")
	if err == nil || !strings.Contains(err.Error(), "host-socket mode") {
		t.Fatalf("TsnetPing in host-socket mode = %v, want the host ping redirect", err)
	}

	// A tsnet server that cannot start still reports the local-client failure
	// instead of panicking.
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p = New(WithAuthKey("tskey-auth-test"), WithStateDir(nonTmpDir(t)))
	p.tsServer = badTsnetServer(t)
	p.tsDialer = &tsnetDialer{srv: p.tsServer}
	p.tsnetFP = p.effectiveSettings().fingerprint()
	p.tsnetAuth = p.effectiveSettings().AuthKey
	t.Cleanup(func() { _ = p.Close() })
	_, _, _, err = p.TsnetPing(context.Background(), "100.64.0.1")
	if err == nil || !strings.Contains(err.Error(), "tsnet local client unavailable") {
		t.Fatalf("TsnetPing with a broken server = %v", err)
	}
}

func TestTsnetPeersOfflineBranches(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	if _, err := New(WithStateDir(t.TempDir())).TsnetPeers(context.Background()); err == nil {
		t.Fatal("TsnetPeers succeeded without a configured node")
	}

	// Host-socket mode has no tsnet netmap: nil, nil lets the caller fall back.
	p := New()
	p.SetDialer(directDialer{})
	peers, err := p.TsnetPeers(context.Background())
	if err != nil || peers != nil {
		t.Fatalf("TsnetPeers in host-socket mode = (%v, %v), want (nil, nil)", peers, err)
	}

	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p = New(WithAuthKey("tskey-auth-test"), WithStateDir(nonTmpDir(t)))
	p.tsServer = badTsnetServer(t)
	p.tsDialer = &tsnetDialer{srv: p.tsServer}
	p.tsnetFP = p.effectiveSettings().fingerprint()
	p.tsnetAuth = p.effectiveSettings().AuthKey
	t.Cleanup(func() { _ = p.Close() })
	if _, err := p.TsnetPeers(context.Background()); err == nil || !strings.Contains(err.Error(), "tsnet local client unavailable") {
		t.Fatalf("TsnetPeers with a broken server = %v", err)
	}
}
