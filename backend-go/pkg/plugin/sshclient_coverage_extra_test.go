package plugin

import "testing"

// TestConnectionHelpersRouteBranches covers the tailscale route selection in
// ResolveDialer and the ssh route selection in EvictSSHClient, the two route
// branches not exercised by the existing helper tests.
func TestConnectionHelpersRouteBranches(t *testing.T) {
	reg := swapDefaultRegistry(t)

	dialer := &dialerStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/tailscale", Kind: KindConnection, Name: "tailscale"}}}
	if err := reg.Register(dialer); err != nil {
		t.Fatalf("register dialer: %v", err)
	}
	if got, err := ResolveDialer(HostFacts{HostRoute: "100.64.0.1"}); err != nil || got != dialer {
		t.Fatalf("ResolveDialer(tailnet route) = %v, %v; want the stub", got, err)
	}

	evictor := &sshClientStub{unitPlugin: unitPlugin{meta: Meta{ID: "connection/ssh", Kind: KindConnection, Name: "ssh"}}}
	if err := reg.Register(evictor); err != nil {
		t.Fatalf("register evictor: %v", err)
	}
	EvictSSHClient(HostFacts{HostRoute: "10.0.0.5", NodeID: "n3"})
	if len(evictor.evicted) != 1 || evictor.evicted[0].NodeID != "n3" {
		t.Fatalf("evicted = %+v, want one entry for n3", evictor.evicted)
	}
}
