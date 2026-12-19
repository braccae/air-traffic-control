package ssh_test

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
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

// startExecSSHServer starts an in-memory SSH server whose exec handler is
// supplied by the test. The handler runs after the exec request has been
// acknowledged and owns the channel until it returns.
func startExecSSHServer(t *testing.T, handle func(cmd string, ch ssh.Channel, reqs <-chan *ssh.Request)) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("failed to create signer: %v", err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				srvConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer srvConn.Close()
				go ssh.DiscardRequests(reqs)
				for newChannel := range chans {
					if newChannel.ChannelType() != "session" {
						_ = newChannel.Reject(ssh.UnknownChannelType, "only session channels are supported")
						continue
					}
					ch, chReqs, err := newChannel.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range chReqs {
							if req.Type != "exec" {
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
								continue
							}
							cmd := string(req.Payload[4:]) // 4-byte uint32 length prefix
							_ = req.Reply(true, nil)
							handle(cmd, ch, chReqs)
							return
						}
					}()
				}
			}(conn)
		}
	}()

	return ln.Addr().String()
}

func runnerForAddr(t *testing.T, addr string) plugin.Runner {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("failed to split address %q: %v", addr, err)
	}
	runner, err := sshplugin.New().NewRunner(plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{"port": port},
	})
	if err != nil {
		t.Fatalf("failed to create runner: %v", err)
	}
	return runner
}

func TestRunner_RunCommandNilClient(t *testing.T) {
	r := &sshplugin.Runner{}
	if _, err := r.RunCommand(context.Background(), "true"); err == nil || !strings.Contains(err.Error(), "ssh client is nil") {
		t.Fatalf("expected nil-client error, got %v", err)
	}
}

func TestRunner_RunCommandSessionError(t *testing.T) {
	addr := startExecSSHServer(t, func(string, ssh.Channel, <-chan *ssh.Request) {})
	p := sshplugin.New()
	host, port, _ := net.SplitHostPort(addr)
	facts := plugin.HostFacts{HostRoute: host, Overrides: map[string]string{"port": port}}
	runner, err := p.NewRunner(facts)
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}
	client, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient failed: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("failed to close client: %v", err)
	}

	if _, err := runner.RunCommand(context.Background(), "echo hi"); err == nil || !strings.Contains(err.Error(), "failed to create ssh session") {
		t.Fatalf("expected session creation error, got %v", err)
	}
}

func TestRunner_RunCommandReportsFailureOutput(t *testing.T) {
	addr := startExecSSHServer(t, func(_ string, ch ssh.Channel, _ <-chan *ssh.Request) {
		_, _ = ch.Write([]byte("boom"))
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
	})
	runner := runnerForAddr(t, addr)

	out, err := runner.RunCommand(context.Background(), "false")
	if err == nil {
		t.Fatal("expected command failure")
	}
	if !strings.Contains(err.Error(), "ssh command execution failed") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected wrapped failure with output, got %v", err)
	}
	if out != "boom" {
		t.Errorf("expected output %q, got %q", "boom", out)
	}
}

func TestRunner_RunCommandContextCancelled(t *testing.T) {
	addr := startExecSSHServer(t, func(_ string, _ ssh.Channel, reqs <-chan *ssh.Request) {
		// Block until the client closes the session after canceling.
		for range reqs {
		}
	})
	runner := runnerForAddr(t, addr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)

	start := time.Now()
	_, err := runner.RunCommand(ctx, "sleep forever")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("RunCommand took too long to honor cancellation: %v", elapsed)
	}
}
