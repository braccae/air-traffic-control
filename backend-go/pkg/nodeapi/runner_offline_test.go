package nodeapi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ssh"
)

// recordingRunner records how often it was called and which node it saw.
type recordingRunner struct {
	calls    int
	lastNode *Object
	out      string
	err      error
}

func (r *recordingRunner) RunNodeCommand(_ context.Context, node *Object, _ string, _ time.Duration) (string, error) {
	r.calls++
	r.lastNode = node
	return r.out, r.err
}

func TestLocalRunnerExecutesInWorkingDir(t *testing.T) {
	dir := t.TempDir()
	runner := NewLocalRunner("", dir)

	out, err := runner.RunNodeCommand(context.Background(), nil, "pwd", time.Second)
	if err != nil {
		t.Fatalf("RunNodeCommand: %v", err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	got, _ := filepath.EvalSymlinks(strings.TrimSpace(out))
	if got != want {
		t.Fatalf("pwd = %q, want %q", got, want)
	}
}

func TestLocalRunnerPropagatesCommandFailure(t *testing.T) {
	runner := NewLocalRunner("sh", "")
	out, err := runner.RunNodeCommand(context.Background(), nil, "echo boom >&2; exit 3", 0)
	if err == nil {
		t.Fatal("expected a non-zero exit to be reported")
	}
	if !strings.Contains(err.Error(), "local execution failed") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error = %v, want wrapped exit error including stderr", err)
	}
	if !strings.Contains(out, "boom") {
		t.Fatalf("output = %q, want stderr captured", out)
	}
}

func TestLocalRunnerHonoursTimeout(t *testing.T) {
	runner := NewLocalRunner("", "")
	start := time.Now()
	_, err := runner.RunNodeCommand(context.Background(), nil, "sleep 5", 50*time.Millisecond)
	if err == nil {
		t.Fatal("expected the sleep to be killed by the timeout")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("command was not cancelled by the timeout (took %s)", elapsed)
	}
}

func TestLocalRunnerNilReceiverUsesDefaults(t *testing.T) {
	var runner *LocalRunner
	out, err := runner.RunNodeCommand(context.Background(), nil, "echo nil-receiver", 0)
	if err != nil {
		t.Fatalf("RunNodeCommand on nil receiver: %v", err)
	}
	if strings.TrimSpace(out) != "nil-receiver" {
		t.Fatalf("output = %q", out)
	}
}

func TestCompositeRunnerRoutesByLocality(t *testing.T) {
	local := &recordingRunner{out: "local"}
	remote := &recordingRunner{out: "remote"}
	runner := NewCompositeRunner(local, remote)

	localNode := NewObject()
	localNode.SetString("ip", "127.0.0.1")
	out, err := runner.RunNodeCommand(context.Background(), localNode, "true", 0)
	if err != nil || out != "local" || local.calls != 1 || remote.calls != 0 {
		t.Fatalf("local node: out=%q err=%v localCalls=%d remoteCalls=%d", out, err, local.calls, remote.calls)
	}

	remoteNode := NewObject()
	remoteNode.SetString("ip", "192.168.1.50")
	out, err = runner.RunNodeCommand(context.Background(), remoteNode, "true", 0)
	if err != nil || out != "remote" || remote.calls != 1 {
		t.Fatalf("remote node: out=%q err=%v remoteCalls=%d", out, err, remote.calls)
	}

	// A local node falls through to SSH when no local runner is configured.
	sshOnly := NewCompositeRunner(nil, remote)
	if out, err = sshOnly.RunNodeCommand(context.Background(), localNode, "true", 0); err != nil || out != "remote" {
		t.Fatalf("local node without local runner: out=%q err=%v", out, err)
	}

	// Neither runner configured is a loud error, never a silent success.
	none := NewCompositeRunner(nil, nil)
	if _, err := none.RunNodeCommand(context.Background(), remoteNode, "true", 0); err == nil {
		t.Fatal("expected an error when no runner is available")
	}
}

func TestSSHRunnerLocalShortcut(t *testing.T) {
	runner := &sshRunner{}
	node := NewObject()
	node.SetString("id", "node-loopback")
	node.SetString("ip", "127.0.0.1")

	out, err := runner.RunNodeCommand(context.Background(), node, "printf local-ok", time.Second)
	if err != nil {
		t.Fatalf("RunNodeCommand: %v", err)
	}
	if out != "local-ok" {
		t.Fatalf("output = %q", out)
	}
}

func TestSSHRunnerLocalShortcutFailure(t *testing.T) {
	runner := &sshRunner{}
	node := NewObject()
	node.SetString("ip", "127.0.0.1")

	_, err := runner.RunNodeCommand(context.Background(), node, "exit 7", 0)
	if err == nil || !strings.Contains(err.Error(), "local command failed") {
		t.Fatalf("error = %v, want local command failure", err)
	}
}

func TestSSHRunnerRemoteErrorsWithoutPool(t *testing.T) {
	runner := &sshRunner{}
	node := NewObject()
	node.SetString("id", "node-remote")
	node.SetString("ip", "192.168.1.60")
	node.SetJSON("port", 2222)
	node.SetString("privilegeMethod", "run0")

	_, err := runner.RunNodeCommand(context.Background(), node, "sudo -n true", time.Second)
	if err == nil || !strings.Contains(err.Error(), "ssh client pool is nil") {
		t.Fatalf("error = %v, want nil pool error", err)
	}
}

func TestSSHRunnerRemoteWithoutAddress(t *testing.T) {
	pool := ssh.NewClientPool(ssh.PoolConfig{})
	t.Cleanup(func() { _ = pool.Close() })
	runner := &sshRunner{pool: pool}

	node := NewObject()
	node.SetString("id", "node-addressless")

	_, err := runner.RunNodeCommand(context.Background(), node, "true", 0)
	if err == nil || !strings.Contains(err.Error(), "no host address") {
		t.Fatalf("error = %v, want no address error", err)
	}
}

func TestExtractConnectionOverride(t *testing.T) {
	if got := extractConnectionOverride(nil); got != "" {
		t.Fatalf("nil node = %q", got)
	}

	node := NewObject()
	if err := node.SetJSON("overrides", map[string]string{"connection": "connection/local"}); err != nil {
		t.Fatalf("SetJSON: %v", err)
	}
	if got := extractConnectionOverride(node); got != "connection/local" {
		t.Fatalf("overrides.connection = %q", got)
	}

	active := NewObject()
	active.SetString("activeConnection", " connection/ssh ")
	if got := extractConnectionOverride(active); got != "connection/ssh" {
		t.Fatalf("activeConnection = %q", got)
	}

	proto := NewObject()
	proto.SetString("connectionProtocol", "tailscale")
	if got := extractConnectionOverride(proto); got != "tailscale" {
		t.Fatalf("connectionProtocol = %q", got)
	}
}

var _ CommandRunner = (*recordingRunner)(nil)
