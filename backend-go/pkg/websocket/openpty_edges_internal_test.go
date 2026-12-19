package websocket

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	sshclient "air-traffic-control/backend/pkg/ssh"
)

// cancellingFactsResolver cancels the PTY context while resolving, simulating
// shutdown landing between the initial context check and the facts lookup.
type cancellingFactsResolver struct {
	cancel context.CancelFunc
}

func (r cancellingFactsResolver) ResolveNode(string) (plugin.HostFacts, bool, error) {
	r.cancel()
	return plugin.HostFacts{}, true, nil
}

func TestOpenPTYLocalQueryResolvesMetadata(t *testing.T) {
	resolver := &stubTerminalResolver{node: objectWith(map[string]string{
		"ip":        "127.0.0.1",
		"shortName": "meta-box",
	})}
	hub := NewHubWithOptions(HubOptions{
		Resolver:   resolver,
		SSHManager: sshclient.NewClientManager(),
	})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "localhost", 80, 24)
	if res.err != nil {
		t.Fatalf("openPTY: %v", res.err)
	}
	if res.session == nil {
		t.Fatal("openPTY returned no local session")
	}
	defer res.session.Close()
	if !res.isLocal {
		t.Fatal("openPTY did not treat an explicit localhost query as local")
	}
	if res.targetName != "meta-box" {
		t.Fatalf("targetName = %q, want %q", res.targetName, "meta-box")
	}
	if len(resolver.queries) != 1 || resolver.queries[0] != "localhost" {
		t.Fatalf("resolver queries = %v, want [localhost]", resolver.queries)
	}
}

func TestOpenPTYContextCancelledDuringFactsResolution(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := NewHubWithOptions(HubOptions{
		Resolver: &stubTerminalResolver{node: objectWith(map[string]string{
			"id": "n1",
			"ip": "192.0.2.10",
		})},
		FactsResolver: cancellingFactsResolver{cancel: cancel},
	})
	c := newClientForTest(hub)

	res := c.openPTY(ctx, "s", "remote", 80, 24)

	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("openPTY error = %v, want context.Canceled", res.err)
	}
}
