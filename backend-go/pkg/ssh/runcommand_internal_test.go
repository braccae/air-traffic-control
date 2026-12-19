package ssh

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/types"
)

func TestRunCommandOnceNilClient(t *testing.T) {
	p := newFakePool(t, newFakeDialer(t))
	cfg := Config{Host: "nil-client", Timeout: time.Second}
	key := poolKey(cfg, "agent")
	p.mu.Lock()
	p.clients[key] = &pooledClient{key: key}
	p.mu.Unlock()

	if _, err := p.runCommandOnce(context.Background(), cfg, "echo hi"); err == nil ||
		!strings.Contains(err.Error(), "failed to acquire ssh client") {
		t.Fatalf("expected a nil-client error, got %v", err)
	}
}

func TestRunCommandOnceSessionCreationError(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{})
	p := newFakePool(t, d)
	cfg := fakeConfig("session-error", d)

	client, err := p.GetClient(context.Background(), cfg)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	// The pool keeps handing out the entry after the transport is closed, so
	// NewSession fails inside runCommandOnce.
	_ = client.Close()
	if _, err := p.runCommandOnce(context.Background(), cfg, "echo hi"); err == nil {
		t.Fatal("expected a NewSession error on a closed transport")
	}
}

func TestRunCommandWindowsWrapsCommand(t *testing.T) {
	seen := make(chan string, 1)
	d := newFakeDialer(t, fakeBehavior{onExec: func(ch ssh.Channel, req *ssh.Request) {
		seen <- string(req.Payload[4:])
		req.Reply(true, nil)
		sendExitStatusOn(ch, 0)
	}})
	p := newFakePool(t, d)
	cfg := fakeConfig("windows", d)
	cfg.NodeType = types.NodeTypeWindows

	if _, err := p.RunCommand(context.Background(), cfg, "Get-Process"); err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	want := `powershell.exe -NoProfile -NonInteractive -Command "Get-Process"`
	if got := <-seen; got != want {
		t.Fatalf("exec command = %q, want %q", got, want)
	}
}

func TestRunCommandCombinesStdoutAndStderr(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{onExec: func(ch ssh.Channel, req *ssh.Request) {
		req.Reply(true, nil)
		_, _ = ch.Write([]byte("partial-out"))
		_, _ = ch.Stderr().Write([]byte("boom"))
		sendExitStatusOn(ch, 1)
	}})
	p := newFakePool(t, d)

	_, err := p.RunCommand(context.Background(), fakeConfig("stderr", d), "fail")
	if err == nil {
		t.Fatal("expected the remote command failure")
	}
	if !strings.Contains(err.Error(), "partial-out\nboom") {
		t.Fatalf("expected stdout and stderr joined by a newline, got %v", err)
	}
}
