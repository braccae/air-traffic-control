package websocket

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
)

// fakeSSHConn is an ssh.Conn whose channel opens always fail, so
// ssh.Client.NewSession fails without any network or credentials.
type fakeSSHConn struct{}

func (fakeSSHConn) User() string                                           { return "tester" }
func (fakeSSHConn) SessionID() []byte                                      { return nil }
func (fakeSSHConn) ClientVersion() []byte                                  { return []byte("test") }
func (fakeSSHConn) ServerVersion() []byte                                  { return []byte("test") }
func (fakeSSHConn) RemoteAddr() net.Addr                                   { return nil }
func (fakeSSHConn) LocalAddr() net.Addr                                    { return nil }
func (fakeSSHConn) SendRequest(string, bool, []byte) (bool, []byte, error) { return false, nil, nil }
func (fakeSSHConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	return nil, nil, errors.New("channel refused")
}
func (fakeSSHConn) Close() error { return nil }
func (fakeSSHConn) Wait() error  { return nil }

const fakeSSHPluginID = "connection/websocket-test-fake"

// testSSHPlugin is a connection plugin that hands out in-process SSH clients
// (or errors) and records evictions, so openPTY's connection-plugin branch runs
// without dialing a host. It is registered once per test process; every test
// reconfigures it.
var testSSHPlugin = &fakeSSHPlugin{}

func init() {
	if err := plugin.Register(testSSHPlugin); err != nil {
		panic(err)
	}
}

type fakeSSHPlugin struct {
	mu      sync.Mutex
	clients int // GetClient calls that succeed before err is returned
	err     error
	calls   int
	evicted int
}

func (*fakeSSHPlugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:    fakeSSHPluginID,
		Kind:  plugin.KindConnection,
		Name:  "websocket-test-fake",
		Label: "Websocket test fake",
	}
}

func (*fakeSSHPlugin) Compatible(plugin.HostFacts) bool { return true }

func (*fakeSSHPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (*fakeSSHPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}

func (p *fakeSSHPlugin) GetClient(plugin.HostFacts) (*ssh.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.calls <= p.clients {
		return &ssh.Client{Conn: fakeSSHConn{}}, nil
	}
	return nil, p.err
}

func (p *fakeSSHPlugin) EvictClient(plugin.HostFacts) {
	p.mu.Lock()
	p.evicted++
	p.mu.Unlock()
}

func (p *fakeSSHPlugin) configure(clients int, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clients = clients
	p.err = err
	p.calls = 0
	p.evicted = 0
}

func (p *fakeSSHPlugin) stats() (calls, evicted int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, p.evicted
}

func newPluginPTYTestClient() *Client {
	hub := NewHubWithOptions(HubOptions{
		Resolver: &stubTerminalResolver{node: objectWith(map[string]string{
			"id": "n1",
			"ip": "192.0.2.10",
		})},
		FactsResolver: stubFactsResolver{
			facts: plugin.HostFacts{ActiveConnection: fakeSSHPluginID},
			found: true,
		},
	})
	return newClientForTest(hub)
}

func TestOpenPTYPluginPathEvictsAndRetriesAfterSessionFailure(t *testing.T) {
	testSSHPlugin.configure(2, nil)
	c := newPluginPTYTestClient()

	res := c.openPTY(context.Background(), "s", "remote", 80, 24)

	if res.err == nil || !strings.Contains(res.err.Error(), "ssh new session failed") {
		t.Fatalf("openPTY error = %v, want an ssh new session failure", res.err)
	}
	calls, evicted := testSSHPlugin.stats()
	if calls != 2 || evicted != 1 {
		t.Fatalf("GetClient calls = %d, evictions = %d, want 2 and 1", calls, evicted)
	}
}

func TestOpenPTYPluginPathReportsRetryResolveError(t *testing.T) {
	testSSHPlugin.configure(1, errors.New("pool exhausted"))
	c := newPluginPTYTestClient()

	res := c.openPTY(context.Background(), "s", "remote", 80, 24)

	if res.err == nil || !strings.Contains(res.err.Error(), "pool exhausted") {
		t.Fatalf("openPTY error = %v, want the retry resolve error", res.err)
	}
	calls, evicted := testSSHPlugin.stats()
	if calls != 2 || evicted != 1 {
		t.Fatalf("GetClient calls = %d, evictions = %d, want 2 and 1", calls, evicted)
	}
}
