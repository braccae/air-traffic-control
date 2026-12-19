package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/test/bufconn"

	"air-traffic-control/backend/pkg/agent"
)

func newAgentTestServer(t *testing.T) (*agent.Server, *bufconn.Listener, string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := agent.NewServer(agent.Config{
		Listen:             "127.0.0.1:0",
		CADir:              filepath.Join(dir, "ca"),
		AuditLogPath:       filepath.Join(dir, "audit.jsonl"),
		ServerName:         "atc-agent",
		CertificateTTL:     time.Minute,
		EnrollmentTokenTTL: time.Minute,
	})
	if err != nil {
		t.Fatalf("agent.NewServer: %v", err)
	}
	lis := bufconn.Listen(1 << 20)
	if err := srv.ServeListener(lis); err != nil {
		t.Fatalf("ServeListener: %v", err)
	}
	t.Cleanup(srv.Stop)
	return srv, lis, dir
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

// enrollForTest runs the real enrollment exchange against the in-process
// server and returns the credential paths.
func enrollForTest(t *testing.T, srv *agent.Server, lis *bufconn.Listener, dir, hostID string) credentialPaths {
	t.Helper()
	dial := func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }
	caPath := filepath.Join(dir, "ca", "ca.crt")
	paths := resolveCredentialPaths(filepath.Join(dir, "agent"), "", "", caPath)
	token, _, err := srv.Enrollment().Create(context.Background(), hostID, time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	resp, err := enroll(context.Background(), enrollConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        hostID,
		ServerName:    "atc-agent",
		Token:         token,
		Credentials:   paths,
		DialContext:   dial,
	})
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if resp.GetNotAfterUnix() == 0 {
		t.Fatal("enroll returned no expiry")
	}
	return paths
}

func sessionConfig(paths credentialPaths, dial func(context.Context, string) (net.Conn, error), exec *Executor) clientConfig {
	return clientConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-e2e",
		ServerName:    "atc-agent",
		Credentials:   paths,
		Executor:      exec,
		DialContext:   dial,
		Logger:        discardLogger(),
	}
}

func TestEnrollAndServeEndToEnd(t *testing.T) {
	srv, lis, dir := newAgentTestServer(t)
	dial := func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }
	paths := enrollForTest(t, srv, lis, dir, "node-e2e")

	if info, err := os.Stat(paths.Key); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("agent key = %v, %v; want 0600", info, err)
	}
	if _, err := os.Stat(paths.Cert); err != nil {
		t.Fatalf("agent certificate missing: %v", err)
	}

	fileRoot := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runSession(ctx, sessionConfig(paths, dial, &Executor{
			Shell:          "/bin/sh",
			AllowFileWrite: true,
			FileRoot:       fileRoot,
			MaxOutputBytes: 1 << 20,
		}))
	}()

	eventually(t, "agent session", func() bool {
		select {
		case err := <-done:
			t.Fatalf("agent session ended before registering: %v", err)
		default:
		}
		_, ok := srv.Registry().Get("node-e2e")
		return ok
	})
	session, _ := srv.Registry().Get("node-e2e")

	out, err := session.RunCommand(ctx, "echo agent-e2e")
	if err != nil || strings.TrimSpace(out) != "agent-e2e" {
		var runErr error
		select {
		case runErr = <-done:
		default:
		}
		t.Fatalf("RunCommand = %q, %v (runSession error: %v; session info: %+v)", out, err, runErr, session.Info())
	}

	hostFile := filepath.Join(fileRoot, "written.txt")
	if _, err := session.WriteFile(ctx, hostFile, []byte("payload"), 0o600, false); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	content, err := session.ReadFile(ctx, hostFile, 0)
	if err != nil || string(content) != "payload" {
		t.Fatalf("ReadFile = %q, %v", content, err)
	}
	if onDisk, err := os.ReadFile(hostFile); err != nil || string(onDisk) != "payload" {
		t.Fatalf("file on disk = %q, %v", onDisk, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runSession after cancel = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runSession did not stop")
	}
}

func TestRunSessionStopsOnRevocation(t *testing.T) {
	srv, lis, dir := newAgentTestServer(t)
	dial := func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }
	paths := enrollForTest(t, srv, lis, dir, "node-e2e")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runSession(ctx, sessionConfig(paths, dial, &Executor{Shell: "/bin/sh"}))
	}()
	eventually(t, "agent session", func() bool { _, ok := srv.Registry().Get("node-e2e"); return ok })

	if _, err := srv.RevokeHost(context.Background(), "node-e2e", "test revocation"); err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errRevoked) {
			t.Fatalf("runSession = %v, want errRevoked", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runSession did not stop after revocation")
	}
}

func TestBackoffDelay(t *testing.T) {
	midJitter := func(bound int64) int64 { return bound / 2 }
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{0, time.Second},
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{6, time.Minute}, // capped
		{100, time.Minute},
	}
	for _, tc := range tests {
		if got := backoffDelay(tc.attempt, time.Second, time.Minute, midJitter); got != tc.want {
			t.Errorf("backoffDelay(%d) = %s, want %s", tc.attempt, got, tc.want)
		}
	}
	// Jitter stays within ±10%.
	for _, j := range []int64{0, 4} {
		jitter := func(int64) int64 { return j }
		got := backoffDelay(1, time.Second, time.Minute, jitter)
		if got < 1800*time.Millisecond || got > 2200*time.Millisecond {
			t.Errorf("jittered delay = %s, want within 1.8-2.2s", got)
		}
	}
}

func TestParseRunFlags(t *testing.T) {
	env := map[string]string{
		"ATC_AGENT_SERVER":            "atc.example:18091",
		"ATC_AGENT_HOST_ID":           "node-a",
		"ATC_AGENT_SERVER_NAME":       "atc.example.ts.net",
		"ATC_AGENT_WIREGUARD_ADDRESS": "10.99.0.2",
		"ATC_AGENT_ALLOWED_COMMANDS":  "uptime, df",
	}
	getenv := func(key string) string { return env[key] }

	cfg, err := parseRunFlags([]string{"--state-dir", "/tmp/atc-agent-test", "--allow-command", "systemctl", "--allow-file-write", "--file-root", "/var/log"}, getenv)
	if err != nil {
		t.Fatalf("parseRunFlags: %v", err)
	}
	if cfg.ServerAddress != "atc.example:18091" || cfg.HostID != "node-a" || cfg.ServerName != "atc.example.ts.net" || cfg.WireGuardAddress != "10.99.0.2" {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if len(cfg.Executor.AllowedCommands) != 3 || cfg.Executor.AllowedCommands[0] != "uptime" || cfg.Executor.AllowedCommands[2] != "systemctl" {
		t.Errorf("allowed commands = %v", cfg.Executor.AllowedCommands)
	}
	if !cfg.Executor.AllowFileWrite || cfg.Executor.FileRoot != "/var/log" {
		t.Errorf("executor config = %+v", cfg.Executor)
	}
	if cfg.Credentials.Cert != filepath.Join("/tmp/atc-agent-test", certFileName) {
		t.Errorf("cert path = %q", cfg.Credentials.Cert)
	}

	if _, err := parseRunFlags([]string{"--bogus"}, getenv); err == nil {
		t.Error("expected an error for an unknown flag")
	}
	if _, err := parseRunFlags([]string{"extra-arg"}, getenv); err == nil {
		t.Error("expected an error for positional arguments")
	}
}

func TestParseEnrollFlags(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("  file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(string) string { return "" }

	cfg, timeout, err := parseEnrollFlags([]string{"--server", "atc:18091", "--host-id", "node-a", "--token-file", tokenFile, "--timeout", "5s"}, getenv)
	if err != nil {
		t.Fatalf("parseEnrollFlags: %v", err)
	}
	if cfg.Token != "file-token" || cfg.HostID != "node-a" || cfg.ServerAddress != "atc:18091" || timeout != 5*time.Second {
		t.Errorf("unexpected enroll config: %+v timeout=%s", cfg, timeout)
	}

	env := map[string]string{"ATC_AGENT_ENROLLMENT_TOKEN": "env-token"}
	cfg, _, err = parseEnrollFlags(nil, func(key string) string { return env[key] })
	if err != nil || cfg.Token != "env-token" {
		t.Errorf("env token config = %+v, %v", cfg, err)
	}

	if _, _, err := parseEnrollFlags(nil, getenv); err == nil || !strings.Contains(err.Error(), "no enrollment token") {
		t.Errorf("missing token error = %v", err)
	}
	if _, _, err := parseEnrollFlags([]string{"--token-file", filepath.Join(dir, "missing")}, getenv); err == nil {
		t.Error("expected an error for a missing token file")
	}
}

func TestRunSubcommands(t *testing.T) {
	ctx := context.Background()
	var out bytes.Buffer

	if err := run(ctx, nil, nil, &out); err != nil || out.Len() == 0 {
		t.Fatalf("usage: err=%v out=%q", err, out.String())
	}
	out.Reset()
	if err := run(ctx, []string{"version"}, nil, &out); err != nil || strings.TrimSpace(out.String()) != agentVersion {
		t.Fatalf("version: err=%v out=%q", err, out.String())
	}
	if err := run(ctx, []string{"bogus"}, nil, &out); err == nil {
		t.Error("expected an error for an unknown subcommand")
	}
}
