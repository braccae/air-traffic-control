package plugin

import (
	"context"
	"errors"
	"net"
	"testing"

	"golang.org/x/crypto/ssh"
)

// sshClientStub provides interactive SSH clients without dialing anything.
type sshClientStub struct {
	unitPlugin
	evicted []HostFacts
}

func (s *sshClientStub) GetClient(h HostFacts) (*ssh.Client, error) { return nil, nil }

func (s *sshClientStub) EvictClient(h HostFacts) { s.evicted = append(s.evicted, h) }

// dialerStub provides a Dialer without opening sockets.
type dialerStub struct {
	unitPlugin
	dialed []string
}

func (d *dialerStub) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	d.dialed = append(d.dialed, network+" "+address)
	return nil, errors.New("no network in tests")
}

func TestResolveSSHClientBranches(t *testing.T) {
	reg := swapDefaultRegistry(t)

	if _, err := ResolveSSHClient(HostFacts{HostRoute: "127.0.0.1"}); err == nil {
		t.Fatal("expected an error for a local route")
	}
	if _, err := ResolveSSHClient(HostFacts{HostRoute: "10.0.0.5"}); err == nil {
		t.Fatal("expected an error when the connection plugin is not registered")
	}

	_ = reg.Register(&unitPlugin{meta: Meta{ID: "connection/plain", Kind: KindConnection, Name: "plain"}})
	if _, err := ResolveSSHClient(HostFacts{ActiveConnection: "connection/plain"}); err == nil {
		t.Fatal("expected an error for a plugin without SSHClientProvider")
	}

	_ = reg.Register(&sshClientStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/stub", Kind: KindConnection, Name: "stub"}}})
	client, err := ResolveSSHClient(HostFacts{ActiveConnection: "connection/stub"})
	if err != nil || client != nil {
		t.Fatalf("ResolveSSHClient(stub) = %v, %v; want nil, nil", client, err)
	}

	// Route-based selection: a tailnet route picks connection/tailscale.
	_ = reg.Register(&sshClientStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/tailscale", Kind: KindConnection, Name: "tailscale"}}})
	if _, err := ResolveSSHClient(HostFacts{HostRoute: "node.ts.net"}); err != nil {
		t.Fatalf("ResolveSSHClient(tailnet route): %v", err)
	}
}

func TestResolveDialerBranches(t *testing.T) {
	reg := swapDefaultRegistry(t)

	if _, err := ResolveDialer(HostFacts{HostRoute: "127.0.0.1"}); err == nil {
		t.Fatal("expected an error when connection/local is not registered")
	}
	if _, err := ResolveDialer(HostFacts{HostRoute: "10.0.0.5"}); err == nil {
		t.Fatal("expected an error when connection/ssh is not registered")
	}

	dialer := &dialerStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/local", Kind: KindConnection, Name: "local"}}}
	_ = reg.Register(dialer)
	got, err := ResolveDialer(HostFacts{HostRoute: "127.0.0.1"})
	if err != nil || got != dialer {
		t.Fatalf("ResolveDialer(local) = %v, %v; want the stub", got, err)
	}

	_ = reg.Register(&unitPlugin{meta: Meta{ID: "connection/ssh", Kind: KindConnection, Name: "ssh"}})
	if _, err := ResolveDialer(HostFacts{HostRoute: "10.0.0.5"}); err == nil {
		t.Fatal("expected an error for a plugin without Dialer")
	}

	active := &dialerStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/active", Kind: KindConnection, Name: "active"}}}
	_ = reg.Register(active)
	if got, err := ResolveDialer(HostFacts{ActiveConnection: "connection/active"}); err != nil || got != active {
		t.Fatalf("ResolveDialer(active) = %v, %v; want the stub", got, err)
	}
}

func TestEvictSSHClientBranches(t *testing.T) {
	reg := swapDefaultRegistry(t)

	// Local routes and unregistered plugins are silent no-ops.
	EvictSSHClient(HostFacts{HostRoute: "127.0.0.1"})
	EvictSSHClient(HostFacts{ActiveConnection: "connection/missing"})

	_ = reg.Register(&unitPlugin{meta: Meta{ID: "connection/plain", Kind: KindConnection, Name: "plain"}})
	EvictSSHClient(HostFacts{ActiveConnection: "connection/plain"})

	evictor := &sshClientStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/evict", Kind: KindConnection, Name: "evict"}}}
	_ = reg.Register(evictor)
	EvictSSHClient(HostFacts{ActiveConnection: "connection/evict", NodeID: "n1"})
	if len(evictor.evicted) != 1 || evictor.evicted[0].NodeID != "n1" {
		t.Fatalf("evicted = %+v, want one entry for n1", evictor.evicted)
	}

	// Route-based selection evicts through connection/tailscale.
	routeEvictor := &sshClientStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/tailscale", Kind: KindConnection, Name: "tailscale"}}}
	_ = reg.Register(routeEvictor)
	EvictSSHClient(HostFacts{HostRoute: "100.64.0.1", NodeID: "n2"})
	if len(routeEvictor.evicted) != 1 || routeEvictor.evicted[0].NodeID != "n2" {
		t.Fatalf("route evicted = %+v, want one entry for n2", routeEvictor.evicted)
	}
}
