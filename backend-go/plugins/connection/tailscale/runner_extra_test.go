package tailscale_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
	tsplugin "air-traffic-control/backend/plugins/connection/tailscale"
)

// startScriptedSSHServer starts an in-memory SSH server whose exec handler is
// controlled by mode: "block" keeps the command running until the client goes
// away, anything else writes output and exits with status 7.
func startScriptedSSHServer(t *testing.T, mode string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveScriptedSSHConn(conn, cfg, mode)
		}
	}()
	return ln.Addr().String()
}

func serveScriptedSSHConn(conn net.Conn, cfg *ssh.ServerConfig, mode string) {
	defer conn.Close()
	sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sconn.Close()
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range chReqs {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				if mode == "block" {
					// Keep the command running: stay in the request loop
					// without answering until the client closes the channel.
					continue
				}
				_, _ = ch.Write([]byte("scripted failure\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{7}))
				return
			}
		}()
	}
}

func newScriptedRunner(t *testing.T, addr string) plugin.Runner {
	t.Helper()
	t.Setenv("SSH_AUTH_SOCK", "")
	// The default accept-new policy records the mock server's key: isolate HOME
	// so it never reaches the real ~/.ssh/known_hosts.
	t.Setenv("HOME", t.TempDir())
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split addr: %v", err)
	}
	p := tsplugin.New()
	p.SetDialer(&mockDialer{})
	facts := plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{"port": port, "user": "root"},
	}
	runner, err := p.NewRunner(facts)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	t.Cleanup(func() { p.EvictClient(facts) })
	return runner
}

// TestRunCommandReturnsContextErrorWhileOutputBlocks covers the cancellation
// branch: a command that never produces output must be abandoned when the
// context expires instead of waiting forever.
func TestRunCommandReturnsContextErrorWhileOutputBlocks(t *testing.T) {
	runner := newScriptedRunner(t, startScriptedSSHServer(t, "block"))

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runner.RunCommand(ctx, "sleep forever")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunCommand error = %v, want the context deadline", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("RunCommand waited %v after the context expired", elapsed)
	}
}

// TestRunCommandReportsRemoteExitFailure covers the completed-with-error
// branch: remote output is preserved alongside the wrapped exit error.
func TestRunCommandReportsRemoteExitFailure(t *testing.T) {
	runner := newScriptedRunner(t, startScriptedSSHServer(t, "fail"))

	out, err := runner.RunCommand(context.Background(), "false")
	if err == nil || !strings.Contains(err.Error(), "tailscale ssh execution failed") {
		t.Fatalf("RunCommand error = %v", err)
	}
	if !strings.Contains(out, "scripted failure") {
		t.Fatalf("output = %q, want the remote output", out)
	}
}
