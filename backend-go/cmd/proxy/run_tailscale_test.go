package proxy_test

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/cmd/proxy"
	"air-traffic-control/backend/pkg/plugin"
)

// eofConn is a net.Conn that ends the output copy immediately and accepts any
// write, so a Run invocation that reaches a dialer returns without real I/O.
type eofConn struct{}

func (eofConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (eofConn) Write(b []byte) (int, error)      { return len(b), nil }
func (eofConn) Close() error                     { return nil }
func (eofConn) LocalAddr() net.Addr              { return &net.IPAddr{} }
func (eofConn) RemoteAddr() net.Addr             { return &net.IPAddr{} }
func (eofConn) SetDeadline(time.Time) error      { return nil }
func (eofConn) SetReadDeadline(time.Time) error  { return nil }
func (eofConn) SetWriteDeadline(time.Time) error { return nil }

// TestRunUsesCompatibleTailscaleDialer covers the registry branch where the
// registered tailscale plugin is a Dialer and accepts the target host. The
// plugin's dialer is swapped for an in-process stub so no tsnet node starts.
func TestRunUsesCompatibleTailscaleDialer(t *testing.T) {
	p, ok := plugin.Get("connection/tailscale")
	if !ok {
		t.Fatal("connection/tailscale plugin is not registered")
	}
	setter, ok := p.(interface{ SetDialer(plugin.Dialer) })
	if !ok {
		t.Fatalf("connection/tailscale plugin %T does not accept an injected dialer", p)
	}

	var gotNetwork, gotAddress string
	setter.SetDialer(&stubDialer{dialFn: func(_ context.Context, network, address string) (net.Conn, error) {
		gotNetwork, gotAddress = network, address
		return eofConn{}, nil
	}})
	t.Cleanup(func() { setter.SetDialer(nil) })

	if err := proxy.Run([]string{"100.64.0.1", "22"}); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if gotNetwork != "tcp" {
		t.Fatalf("dial network = %q, want tcp", gotNetwork)
	}
	if gotAddress != "100.64.0.1:22" {
		t.Fatalf("dial address = %q, want 100.64.0.1:22", gotAddress)
	}
}

// TestRunFallsBackToTsnetFor100Host covers the fallback branch that constructs
// a fresh tailscale plugin for a host whose name starts with "100." but is not a
// CGNAT address. With no auth key and an empty state dir the plugin refuses to
// start a node, so the dial fails fast and offline.
func TestRunFallsBackToTsnetFor100Host(t *testing.T) {
	t.Setenv("ATC_DB_PATH", filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	t.Setenv("TS_AUTHKEY", "")
	t.Setenv("TS_CONTROL_URL", "")

	err := proxy.Run([]string{"100.example.com", "22"})
	if err == nil {
		t.Fatal("Run = nil, want a dial error from the unconfigured tsnet node")
	}
	if !strings.Contains(err.Error(), "failed to dial target 100.example.com:22") {
		t.Fatalf("error = %q, want it to name the target", err)
	}
	if !strings.Contains(err.Error(), "no auth key configured") {
		t.Fatalf("error = %q, want the missing-auth-key guard", err)
	}
}
