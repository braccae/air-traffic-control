package ssh

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/types"
	"air-traffic-control/backend/pkg/winshell"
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

	if _, err := p.RunCommand(context.Background(), cfg, "Get-Process | Where-Object { $_.Name -eq 'vmms' }"); err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	got := <-seen
	decoded, err := winshell.DecodeCommand(got)
	if err != nil {
		t.Fatalf("Windows command is not an encoded PowerShell invocation: %v (%q)", err, got)
	}
	want := "Get-Process | Where-Object { $_.Name -eq 'vmms' }"
	if decoded != want {
		t.Fatalf("decoded command = %q, want %q", decoded, want)
	}
	if strings.Contains(got, "Where-Object") {
		t.Fatalf("raw script leaked into the command line: %q", got)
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
