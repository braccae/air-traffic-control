package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

func TestBoundedContext_DefaultDeadline(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		ctx, cancel := boundedContext(Config{Timeout: timeout})
		deadline, ok := ctx.Deadline()
		if !ok {
			cancel()
			t.Fatalf("expected a deadline for Timeout=%s", timeout)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || remaining > defaultSSHTimeout {
			cancel()
			t.Fatalf("expected deadline within %s for Timeout=%s, got %s", defaultSSHTimeout, timeout, remaining)
		}
		cancel()
	}
}

func TestBoundedContext_HonorsConfigTimeout(t *testing.T) {
	configured := 20 * time.Millisecond
	ctx, cancel := boundedContext(Config{Timeout: configured})
	defer cancel()

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected a deadline")
	}
	if remaining := time.Until(deadline); remaining > 500*time.Millisecond {
		t.Fatalf("expected the configured %s timeout, got %s", configured, remaining)
	}

	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", ctx.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("context with the configured timeout did not expire")
	}
}

func TestResolveSSHAgentAuthMethod_ConnectsToAgentSocket(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "ssh-agent-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir in /tmp: %v", err)
	}
	defer os.RemoveAll(tmpDir)
	sockPath := filepath.Join(tmpDir, "ssh-agent.socket")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to listen on temp unix socket: %v", err)
	}
	defer ln.Close()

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

	resolved := resolveAgentSocketPath()
	if resolved != sockPath {
		t.Fatalf("expected resolved socket %q, got %q", sockPath, resolved)
	}

	authMethod, closer := getSSHAgentAuthMethod()
	if closer != nil {
		defer closer.Close()
	}
	if authMethod == nil {
		t.Fatalf("expected non-nil ssh.AuthMethod from ssh-agent socket %s", sockPath)
	}
}

func TestResolveSSHAgentSocketPath_FallbackToRunUserSocket(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	uid := os.Getuid()
	expected := fmt.Sprintf("/run/user/%d/ssh-agent.socket", uid)
	if _, err := os.Stat(expected); err != nil {
		t.Skipf("no live %s on this test runner", expected)
	}

	resolved := resolveAgentSocketPath()
	if resolved != expected {
		t.Fatalf("expected fallback socket %q, got %q", expected, resolved)
	}
}
