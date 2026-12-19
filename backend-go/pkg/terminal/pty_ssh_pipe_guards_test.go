package terminal

import (
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestOpenSSHPTYWithClientClosedAfterPTY pins what the "session already
// closed" scenario actually produces: once the pty request has been accepted,
// closing the channel does not make StdinPipe or StdoutPipe fail, so the
// failure surfaces at Shell instead.
func TestOpenSSHPTYWithClientClosedAfterPTY(t *testing.T) {
	server := newFakeSSHServer(t, fakeSSHOptions{closeAfterPTY: true})
	client := dialFakeSSH(t, server)

	session, err := OpenSSHPTYWithClient(client, 80, 24)
	if session != nil {
		_ = session.Close()
	}
	if err == nil {
		t.Fatal("expected OpenSSHPTYWithClient to fail on a session closed after the pty request")
	}
	if !strings.Contains(err.Error(), "ssh shell failed") {
		t.Fatalf("error = %v, want the failure at the shell stage", err)
	}
}

// TestSSHSessionPipeGuardsNeedPreconfiguredSession records why the
// StdinPipe/StdoutPipe error bodies in OpenSSHPTYWithClient cannot be covered
// offline: x/crypto/ssh only rejects those calls when Session.Stdin/Stdout is
// already set or the process has started, and a session opened by
// client.NewSession() has neither - even after a successful pty request and a
// Close. If this test ever fails, the guards became reachable from outside and
// the error branches in pty.go should gain tests.
func TestSSHSessionPipeGuardsNeedPreconfiguredSession(t *testing.T) {
	server := newFakeSSHServer(t, fakeSSHOptions{})
	client := dialFakeSSH(t, server)

	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := session.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatalf("RequestPty: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := session.StdinPipe(); err != nil {
		t.Fatalf("StdinPipe after Close = %v; the guard is now reachable, cover it in pty.go", err)
	}
	if _, err := session.StdoutPipe(); err != nil {
		t.Fatalf("StdoutPipe after Close = %v; the guard is now reachable, cover it in pty.go", err)
	}
}
