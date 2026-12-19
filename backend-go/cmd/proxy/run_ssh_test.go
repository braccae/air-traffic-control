package proxy_test

import (
	"context"
	"net"
	"testing"

	"air-traffic-control/backend/cmd/proxy"
	"air-traffic-control/backend/pkg/plugin"
)

// sshDialerPlugin stands in for the SSH connection plugin. It is registered
// once per test process and delegates unknown targets to the real network
// dialer, so it stays harmless to the other Run tests.
type sshDialerPlugin struct {
	addresses []string
}

func (p *sshDialerPlugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:   "connection/ssh",
		Kind: plugin.KindConnection,
		Name: "ssh",
	}
}

func (p *sshDialerPlugin) Compatible(plugin.HostFacts) bool  { return true }
func (p *sshDialerPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (p *sshDialerPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}

func (p *sshDialerPlugin) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	p.addresses = append(p.addresses, address)
	if address == "192.0.2.10:22" {
		return eofConn{}, nil
	}
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// ensureSSHPlugin registers the fake SSH plugin on first use. Tests repeat in
// the same process under -count, and the registry has no unregister, so later
// runs reuse the instance registered by the first.
func ensureSSHPlugin(t *testing.T) *sshDialerPlugin {
	t.Helper()
	if p, ok := plugin.Get("connection/ssh"); ok {
		fake, ok := p.(*sshDialerPlugin)
		if !ok {
			t.Fatalf("connection/ssh already registered as %T", p)
		}
		return fake
	}
	fake := &sshDialerPlugin{}
	if err := plugin.Register(fake); err != nil {
		t.Fatalf("register fake ssh plugin: %v", err)
	}
	return fake
}

// TestRunUsesSSHPluginDialer covers the branch where neither the tailscale
// plugin nor the tailnet-name fallback applies and the registered SSH plugin is
// used as the dialer.
func TestRunUsesSSHPluginDialer(t *testing.T) {
	fake := ensureSSHPlugin(t)

	if err := proxy.Run([]string{"192.0.2.10", "22"}); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}

	want := "192.0.2.10:22"
	for _, address := range fake.addresses {
		if address == want {
			return
		}
	}
	t.Fatalf("ssh dialer saw addresses %v, want %q", fake.addresses, want)
}
