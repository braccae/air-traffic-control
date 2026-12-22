package nodeapi

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/ssh"
	_ "air-traffic-control/backend/plugins/all"
)

// runnerOfflineDialer refuses every connection so the tailnet transport never
// leaves the process.
type runnerOfflineDialer struct{}

func (runnerOfflineDialer) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("nodeapi test: network access disabled")
}

// TestSSHRunnerRemotePoolCall covers the remote SSH branch of sshRunner:
// building the ssh.Config, resolving the tsnet dialer for a tailnet route, and
// handing the command to the client pool. The dial fails offline, which is the
// expected transport error.
func TestSSHRunnerRemotePoolCall(t *testing.T) {
	// The node SSH path verifies host keys by default (accept-new against
	// ~/.ssh/known_hosts): keep this test from touching the real file.
	t.Setenv("HOME", t.TempDir())
	p, ok := plugin.Get("connection/tailscale")
	if !ok {
		t.Fatal("connection/tailscale plugin is not registered")
	}
	setter, ok := p.(interface{ SetDialer(plugin.Dialer) })
	if !ok {
		t.Fatal("connection/tailscale plugin does not expose SetDialer")
	}
	setter.SetDialer(runnerOfflineDialer{})
	t.Cleanup(func() { setter.SetDialer(nil) })

	pool := ssh.NewClientPool(ssh.PoolConfig{HeartbeatInterval: time.Hour})
	t.Cleanup(func() { _ = pool.Close() })
	runner := &sshRunner{pool: pool}

	node := NewObject()
	node.SetString("id", "node-tailnet")
	node.SetString("tailscaleIp", "100.64.0.9")
	node.SetString("sshUser", "core")

	_, err := runner.RunNodeCommand(context.Background(), node, "true", time.Second)
	if err == nil {
		t.Fatal("expected the offline dialer to fail the connection")
	}
}
