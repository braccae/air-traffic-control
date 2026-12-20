package cloudflaremesh

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
)

// Coverage ceiling: cloudflaremesh.go:248-249 (`word = "UNKNOWN"` in Probe) is
// unreachable. The block runs only after the `!status.Installed` early return,
// and parseWarpCLIOutput (warp.go:74) sets Installed = status.Status != ""
// where Status is always a strings.TrimSpace'd line suffix. Trimming an
// already-trimmed non-empty string is non-empty - zero-width characters are
// not whitespace and survive both trims - so word can never be "" there.

// withConnectionLookup swaps the package registry seam for one test and
// restores it afterwards, mirroring TestNewRunnerDelegatesToSSHTransport.
func withConnectionLookup(t *testing.T, lookup func(string) (plugin.Plugin, bool)) {
	t.Helper()
	prev := lookupConnectionPlugin
	lookupConnectionPlugin = lookup
	t.Cleanup(func() { lookupConnectionPlugin = prev })
}

// bareConnectionPlugin is a transport implementing only plugin.Plugin: it has
// no NewRunner, GetClient or EvictClient capability.
type bareConnectionPlugin struct{}

func (bareConnectionPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: "connection/ssh", Kind: plugin.KindConnection, Name: "ssh"}
}
func (bareConnectionPlugin) Compatible(plugin.HostFacts) bool  { return true }
func (bareConnectionPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (bareConnectionPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}

// clientConnectionPlugin is a transport that can hand out interactive clients.
type clientConnectionPlugin struct {
	bareConnectionPlugin
	asked []plugin.HostFacts
}

func (c *clientConnectionPlugin) GetClient(h plugin.HostFacts) (*ssh.Client, error) {
	c.asked = append(c.asked, h)
	return nil, errors.New("stub ssh client")
}

// evictingConnectionPlugin records EvictClient calls.
type evictingConnectionPlugin struct {
	bareConnectionPlugin
	evicted []plugin.HostFacts
}

func (e *evictingConnectionPlugin) EvictClient(h plugin.HostFacts) {
	e.evicted = append(e.evicted, h)
}

// cloudflaremesh.go:265-269 - Read without a runner builds one from the SSH
// transport and returns its error (with a nil payload) when that fails.
func TestReadWithoutRunnerReturnsTransportError(t *testing.T) {
	withConnectionLookup(t, func(string) (plugin.Plugin, bool) { return nil, false })

	payload, err := New().Read(context.Background(), nil, meshFacts())
	if err == nil || !strings.Contains(err.Error(), "connection/ssh") {
		t.Fatalf("err = %v, want a connection/ssh transport error", err)
	}
	if payload != nil {
		t.Fatalf("payload = %#v, want nil", payload)
	}
}

// cloudflaremesh.go:356 - a transport without a runner factory is a loud error,
// never a nil runner.
func TestNewRunnerRequiresTransportRunnerFactory(t *testing.T) {
	withConnectionLookup(t, func(string) (plugin.Plugin, bool) { return bareConnectionPlugin{}, true })

	runner, err := New().NewRunner(meshFacts())
	if err == nil || !strings.Contains(err.Error(), "does not provide a command runner") {
		t.Fatalf("runner = %v, err = %v", runner, err)
	}
	if runner != nil {
		t.Fatalf("runner = %v, want nil", runner)
	}
}

// cloudflaremesh.go:366 - no registered transport surfaces as an error that
// names the missing plugin.
func TestGetClientWithoutTransportFails(t *testing.T) {
	withConnectionLookup(t, func(string) (plugin.Plugin, bool) { return nil, false })

	client, err := New().GetClient(meshFacts())
	if err == nil || !strings.Contains(err.Error(), "connection/ssh") {
		t.Fatalf("client = %v, err = %v", client, err)
	}
	if client != nil {
		t.Fatalf("client = %v, want nil", client)
	}
}

// cloudflaremesh.go:372 - GetClient delegates to the transport's provider and
// returns its result unchanged.
func TestGetClientDelegatesToTransportProvider(t *testing.T) {
	transport := &clientConnectionPlugin{}
	withConnectionLookup(t, func(string) (plugin.Plugin, bool) { return transport, true })

	client, err := New().GetClient(meshFacts())
	if client != nil {
		t.Fatalf("client = %v, want nil", client)
	}
	if err == nil || err.Error() != "stub ssh client" {
		t.Fatalf("err = %v, want the transport's own error", err)
	}
	if len(transport.asked) != 1 || transport.asked[0].NodeID != "node-1" {
		t.Fatalf("transport asked for %+v", transport.asked)
	}
}

// cloudflaremesh.go:379-380 - EvictClient without a transport returns silently
// after consulting the registry (no panic, no work).
func TestEvictClientWithoutTransportIsSilent(t *testing.T) {
	var looked []string
	withConnectionLookup(t, func(id string) (plugin.Plugin, bool) {
		looked = append(looked, id)
		return nil, false
	})

	New().EvictClient(meshFacts())

	if len(looked) != 1 || looked[0] != "connection/ssh" {
		t.Fatalf("lookups = %v, want one connection/ssh lookup", looked)
	}
}

// cloudflaremesh.go:382-383 - an evictor transport is invoked once for the host.
func TestEvictClientDelegatesToTransportEvictor(t *testing.T) {
	transport := &evictingConnectionPlugin{}
	withConnectionLookup(t, func(string) (plugin.Plugin, bool) { return transport, true })

	New().EvictClient(meshFacts())

	if len(transport.evicted) != 1 || transport.evicted[0].NodeID != "node-1" {
		t.Fatalf("evicted = %+v, want one eviction for node-1", transport.evicted)
	}
}

// cloudflaremesh.go:392 - firstNonEmpty falls through blank values to "".
func TestFirstNonEmptyAllBlank(t *testing.T) {
	if got := firstNonEmpty("", "  ", "\t"); got != "" {
		t.Fatalf("firstNonEmpty = %q, want empty", got)
	}
}

// status.go:161 - a hostname-route list failure is aggregated into
// RoutesError while the node half of the snapshot survives.
func TestCollectMeshAPIStatusHostnameRouteFailureIsReported(t *testing.T) {
	srv := fakeMeshAPI{
		nodes:          []map[string]any{{"id": "node-1", "name": "web", "status": "healthy"}},
		routes:         []map[string]any{},
		hostnameStatus: http.StatusForbidden,
		hostnameRoutes: `{"success":false,"errors":[{"code":9109,"message":"no hostname routes permission"}]}`,
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	status, err := collectMeshAPIStatus(context.Background(), newAPIClient("token", "acct"), "web", "")
	if err != nil {
		t.Fatalf("collectMeshAPIStatus must keep the healthy node half: %v", err)
	}
	if !strings.Contains(status.RoutesError, "no hostname routes permission") {
		t.Fatalf("routesError = %q, want the hostname route failure", status.RoutesError)
	}
	if status.Node == nil || status.Node.ID != "node-1" {
		t.Fatalf("node = %+v", status.Node)
	}
}
