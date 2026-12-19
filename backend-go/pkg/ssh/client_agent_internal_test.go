package ssh

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/crypto/ssh/agent"
)

// agentTempDir returns a short-lived directory under /tmp: unix socket paths
// are limited to ~104 bytes and t.TempDir() can be longer than that on some
// runners.
func agentTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "atc-agent-*")
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestGetSSHAgentAuthMethodDialFailure(t *testing.T) {
	// A path that exists but is not a socket resolves as the agent path, yet
	// the dial fails; the helper must degrade to (nil, nil).
	notASocket := filepath.Join(agentTempDir(t), "not-a-socket")
	if err := os.WriteFile(notASocket, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	t.Setenv("SSH_AUTH_SOCK", notASocket)

	if got := resolveAgentSocketPath(); got != notASocket {
		t.Fatalf("resolveAgentSocketPath = %q, want %q", got, notASocket)
	}
	authMethod, closer := getSSHAgentAuthMethod()
	if authMethod != nil || closer != nil {
		t.Fatalf("expected (nil, nil) on dial failure, got (%v, %v)", authMethod, closer)
	}
}

func TestBuildClientConfigOffersAgent(t *testing.T) {
	dir := agentTempDir(t)
	sockPath := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen on agent socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	keyring := agent.NewKeyring()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go agent.ServeAgent(keyring, conn)
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sockPath)

	_, methods, err := buildClientConfig(Config{}, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}
	if !slices.Contains(methods, "ssh-agent") {
		t.Fatalf("methods = %v, want ssh-agent included", methods)
	}
}
