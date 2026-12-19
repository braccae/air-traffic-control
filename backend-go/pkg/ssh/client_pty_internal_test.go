package ssh

import (
	"io"
	"testing"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/types"
)

// OpenPTY selects the remote shell from NodeType and surfaces session setup
// errors. These subtests drive those branches through the in-process fake
// server instead of a real PTY.

func TestOpenPTYWindowsShell(t *testing.T) {
	execCmds := make(chan string, 1)
	d := newFakeDialer(t, fakeBehavior{onExec: func(ch ssh.Channel, req *ssh.Request) {
		execCmds <- string(req.Payload[4:])
		req.Reply(true, nil)
		sendExitStatusOn(ch, 0)
	}})
	m := NewClientManager()
	t.Cleanup(func() { _ = m.Pool().Close() })

	cfg := fakeConfig("pty-windows", d)
	cfg.NodeType = types.NodeTypeWindows
	if err := m.OpenPTY(cfg, "xterm", 24, 80, nil, io.Discard); err != nil {
		t.Fatalf("OpenPTY: %v", err)
	}
	if got := <-execCmds; got != "powershell.exe" {
		t.Fatalf("exec command = %q, want powershell.exe", got)
	}
}

func TestOpenPTYRouterSwitchShell(t *testing.T) {
	// A switch has no explicit shell: OpenPTY asks the server for its shell.
	// The fake rejects the "shell" request, which must surface as an error.
	d := newFakeDialer(t, fakeBehavior{})
	m := NewClientManager()
	t.Cleanup(func() { _ = m.Pool().Close() })

	cfg := fakeConfig("pty-switch", d)
	cfg.NodeType = types.NodeTypeRouterSwitch
	if err := m.OpenPTY(cfg, "xterm", 24, 80, nil, io.Discard); err == nil {
		t.Fatal("expected an error when the server rejects the shell request")
	}
}

func TestOpenPTYRejectedShellStart(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{onExec: func(_ ssh.Channel, req *ssh.Request) {
		req.Reply(false, nil)
	}})
	m := NewClientManager()
	t.Cleanup(func() { _ = m.Pool().Close() })

	cfg := fakeConfig("pty-start-rejected", d)
	cfg.NodeType = types.NodeTypeWindows
	if err := m.OpenPTY(cfg, "xterm", 24, 80, nil, io.Discard); err == nil {
		t.Fatal("expected an error when the exec request is rejected")
	}
}

func TestOpenPTYSessionCreationError(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{})
	m := NewClientManager()
	t.Cleanup(func() { _ = m.Pool().Close() })

	cfg := fakeConfig("pty-session-error", d)
	client, err := m.GetClient(cfg)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	// Close the transport underneath the pooled entry: the pool still hands
	// it out, so NewSession is what fails.
	_ = client.Close()
	if err := m.OpenPTY(cfg, "xterm", 24, 80, nil, io.Discard); err == nil {
		t.Fatal("expected an error when the pooled transport is already closed")
	}
}
