package websocket

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/plugin"
)

func objectWith(kv map[string]string) *nodeapi.Object {
	o := nodeapi.NewObject()
	for k, v := range kv {
		o.SetString(k, v)
	}
	return o
}

func TestOpenPTYRefusesUnresolvedTarget(t *testing.T) {
	hub := NewHubWithOptions(HubOptions{Resolver: &stubTerminalResolver{}})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "ghost", 80, 24)

	if res.err == nil || !strings.Contains(res.err.Error(), "refusing to substitute a local shell") {
		t.Fatalf("openPTY error = %v, want refusal to substitute a local shell", res.err)
	}
	if res.targetName != "ghost" {
		t.Fatalf("targetName = %q, want %q", res.targetName, "ghost")
	}
}

func TestOpenPTYResolvesLocalNode(t *testing.T) {
	resolver := &stubTerminalResolver{node: objectWith(map[string]string{
		"ip":        "127.0.0.1",
		"shortName": "localbox",
	})}
	hub := NewHubWithOptions(HubOptions{Resolver: resolver})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "some-host", 80, 24)
	if res.err != nil {
		t.Fatalf("openPTY: %v", res.err)
	}
	if res.session == nil {
		t.Fatal("openPTY returned no session for a local target")
	}
	defer res.session.Close()
	if !res.isLocal {
		t.Fatal("openPTY did not mark a loopback node as local")
	}
	if res.targetName != "localbox" {
		t.Fatalf("targetName = %q, want %q", res.targetName, "localbox")
	}
	if len(resolver.queries) != 1 || resolver.queries[0] != "some-host" {
		t.Fatalf("resolver queries = %v, want [some-host]", resolver.queries)
	}
}

func TestOpenPTYContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	hub := NewHubWithOptions(HubOptions{})
	c := newClientForTest(hub)

	res := c.openPTY(ctx, "s", "localhost", 80, 24)

	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("openPTY error = %v, want context.Canceled", res.err)
	}
}

func TestOpenPTYFactsResolverErrors(t *testing.T) {
	remote := objectWith(map[string]string{"id": "n1", "ip": "192.0.2.10", "shortName": "remote"})
	tests := []struct {
		name  string
		facts stubFactsResolver
		want  string
	}{
		{
			name:  "facts error",
			facts: stubFactsResolver{err: errors.New("probe failed")},
			want:  "failed to resolve facts",
		},
		{
			name:  "node missing from inventory",
			facts: stubFactsResolver{},
			want:  "not found in inventory",
		},
		{
			name:  "no ssh transport",
			facts: stubFactsResolver{facts: plugin.HostFacts{HostRoute: "127.0.0.1"}, found: true},
			want:  "no ssh transport",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := NewHubWithOptions(HubOptions{
				Resolver:      &stubTerminalResolver{node: remote},
				FactsResolver: tt.facts,
			})
			c := newClientForTest(hub)

			res := c.openPTY(context.Background(), "s", "remote", 80, 24)

			if res.err == nil || !strings.Contains(res.err.Error(), tt.want) {
				t.Fatalf("openPTY error = %v, want it to contain %q", res.err, tt.want)
			}
		})
	}
}
