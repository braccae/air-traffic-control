package tailscale

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"tailscale.com/tsnet"

	"air-traffic-control/backend/pkg/plugin"
)

// TestCloseTsnetServerDefaultSeamClosesServer covers the default seam body: it
// must delegate to tsnet.Server.Close, including the already-closed result.
func TestCloseTsnetServerDefaultSeamClosesServer(t *testing.T) {
	srv := &tsnet.Server{}
	if err := closeTsnetServer(srv); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := closeTsnetServer(srv); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("second close = %v, want net.ErrClosed", err)
	}
}

// TestValidateActionRejectsUnsafeServiceName covers the service-name guard in
// the restart action, both for a leading dash and for shell metacharacters.
func TestValidateActionRejectsUnsafeServiceName(t *testing.T) {
	p := New()
	for _, service := range []string{"-evil.service", "tailscaled.service; rm -rf /", "a b.service"} {
		err := p.ValidateAction(plugin.HostFacts{}, "restart_tailscaled", map[string]any{"service": service})
		if err == nil {
			t.Fatalf("ValidateAction accepted service %q", service)
		}
		if !strings.Contains(err.Error(), "service name") {
			t.Fatalf("error for %q = %v, want the service-name diagnostic", service, err)
		}
	}
}

// TestTsnetDialerDialReachesServerDial covers the success-return statement of
// tsnetDialer.Dial: a ready dialer skips ensureRunning and delegates to the
// server, whose start failure is returned to the caller.
func TestTsnetDialerDialReachesServerDial(t *testing.T) {
	td := &tsnetDialer{srv: badTsnetServer(t), ready: true}
	conn, err := td.Dial(context.Background(), "tcp", "100.64.0.1:22")
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil {
		t.Fatal("Dial succeeded against a server that cannot start")
	}
}
