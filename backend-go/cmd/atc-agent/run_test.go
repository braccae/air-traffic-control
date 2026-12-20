package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/test/bufconn"
)

// Documented ceilings in run.go, deliberately left uncovered:
//
//   - run.go:33-35 (err == nil -> "control stream closed"): runSession returns
//     nil only when serve observes ctx.Err() != nil, and runAgent checks
//     ctx.Err() at run.go:27-29 before reaching this point, so the nil branch
//     is a defensive guard that no real session can reach.
//   - run.go:36-38 (reset attempt after a session longer than a minute):
//     requires a real wall-clock minute; runAgent has no injectable clock, so
//     no test sleeps that long just to cover an attempt reset.

// syncBuffer is a concurrency-safe log sink: runAgent logs from its own
// goroutine while the test reads the output.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// bufconnDialer routes gRPC dials to the in-process listener.
func bufconnDialer(lis *bufconn.Listener) func(context.Context, string) (net.Conn, error) {
	return func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }
}

// waitForResult waits for a background runAgent/session result, failing the
// test after a timeout instead of hanging.
func waitForResult(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

// TestRunAgentRejectsIncompleteConfig pins runAgent's validate guard: an empty
// config fails on the server address before any connection is attempted.
func TestRunAgentRejectsIncompleteConfig(t *testing.T) {
	err := runAgent(context.Background(), clientConfig{})
	if err == nil || err.Error() != "agent: --server (or ATC_AGENT_SERVER) is required" {
		t.Fatalf("runAgent(empty config) = %v, want the --server required error", err)
	}
}

// TestRunAgentReconnectsUntilCanceled drives the reconnect loop with a
// credential directory that does not exist, so every session ends
// immediately: two "session ended" lines prove the backoff timer fired
// (timer.C) and the loop started another attempt. Cancelling afterwards stops
// the agent.
func TestRunAgentReconnectsUntilCanceled(t *testing.T) {
	logs := &syncBuffer{}
	cfg := clientConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-reconnect",
		Executor:      &Executor{Shell: "/bin/sh"},
		Credentials:   resolveCredentialPaths(t.TempDir(), "", "", ""), // missing CA ends each session
		BackoffMin:    time.Millisecond,
		BackoffMax:    5 * time.Millisecond,
		Logger:        log.New(logs, "", 0),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runAgent(ctx, cfg) }()

	eventually(t, "two reconnect attempts", func() bool {
		return strings.Count(logs.String(), "session ended") >= 2
	})
	cancel()
	if err := waitForResult(t, "runAgent", done); err != nil {
		t.Fatalf("runAgent after cancel = %v, want nil", err)
	}
}

// TestRunAgentStopsWhileWaitingForBackoff pins the ctx.Done branch of the
// reconnect wait: with a one-hour backoff the loop is parked in the select when
// the context is canceled.
func TestRunAgentStopsWhileWaitingForBackoff(t *testing.T) {
	logs := &syncBuffer{}
	cfg := clientConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-backoff",
		Executor:      &Executor{Shell: "/bin/sh"},
		Credentials:   resolveCredentialPaths(t.TempDir(), "", "", ""),
		BackoffMin:    time.Hour,
		BackoffMax:    time.Hour,
		Logger:        log.New(logs, "", 0),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runAgent(ctx, cfg) }()

	// The log line is written just before the timer/select, and the timer
	// cannot fire for an hour, so the following cancel always lands in the
	// ctx.Done branch.
	eventually(t, "the first reconnect wait", func() bool {
		return strings.Contains(logs.String(), "session ended")
	})
	cancel()
	if err := waitForResult(t, "runAgent", done); err != nil {
		t.Fatalf("runAgent after cancel = %v, want nil", err)
	}
}

// TestRunAgentStopsWhenCanceledDuringSession pins the ctx.Err() check after a
// live session: cancelling while the agent is connected makes runAgent return
// nil instead of reconnecting.
func TestRunAgentStopsWhenCanceledDuringSession(t *testing.T) {
	srv, lis, dir := newAgentTestServer(t)
	// sessionConfig uses HostID "node-e2e", so enroll that identity.
	paths := enrollForTest(t, srv, lis, dir, "node-e2e")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runAgent(ctx, sessionConfig(paths, bufconnDialer(lis), &Executor{Shell: "/bin/sh"}))
	}()
	eventually(t, "agent session", func() bool { _, ok := srv.Registry().Get("node-e2e"); return ok })

	cancel()
	if err := waitForResult(t, "runAgent", done); err != nil {
		t.Fatalf("runAgent after cancel = %v, want nil", err)
	}
}

// TestRunAgentStopsOnRevocation pins that a revoked identity ends the
// reconnect loop with errRevoked instead of reconnecting.
func TestRunAgentStopsOnRevocation(t *testing.T) {
	srv, lis, dir := newAgentTestServer(t)
	paths := enrollForTest(t, srv, lis, dir, "node-e2e")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runAgent(ctx, sessionConfig(paths, bufconnDialer(lis), &Executor{Shell: "/bin/sh"}))
	}()
	eventually(t, "agent session", func() bool { _, ok := srv.Registry().Get("node-e2e"); return ok })

	if _, err := srv.RevokeHost(context.Background(), "node-e2e", "test revocation"); err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}
	err := waitForResult(t, "runAgent", done)
	if !errors.Is(err, errRevoked) {
		t.Fatalf("runAgent after revocation = %v, want errRevoked", err)
	}
}

// TestBackoffDelayEdgeCases pins the defaulting and clamping branches that the
// ordinary backoff table never reaches.
func TestBackoffDelayEdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		attempt int
		min     time.Duration
		max     time.Duration
		jitter  func(int64) int64
		want    time.Duration
	}{
		{"zero minimum defaults to a second", 0, 0, time.Minute, nil, time.Second},
		{"zero maximum defaults to a minute", 0, time.Second, 0, nil, time.Second},
		{"maximum below minimum is raised to minimum", 0, time.Minute, time.Second, nil, time.Minute},
		{"jitter cannot push below the minimum", 0, time.Second, time.Minute, func(int64) int64 { return 0 }, time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := backoffDelay(tc.attempt, tc.min, tc.max, tc.jitter); got != tc.want {
				t.Errorf("backoffDelay(%d, %s, %s) = %s, want %s", tc.attempt, tc.min, tc.max, got, tc.want)
			}
		})
	}
}

// TestEnrollValidationErrors pins the required-field guards, in order.
func TestEnrollValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		cfg  enrollConfig
		want string
	}{
		{"server address", enrollConfig{}, "agent: --server is required"},
		{"host id", enrollConfig{ServerAddress: "127.0.0.1:1"}, "agent: --host-id is required"},
		{"token", enrollConfig{ServerAddress: "127.0.0.1:1", HostID: "node-a"}, "agent: an enrollment token is required (--token-file or ATC_AGENT_ENROLLMENT_TOKEN)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := enroll(context.Background(), tc.cfg); err == nil || err.Error() != tc.want {
				t.Fatalf("enroll(%+v) = %v, want %q", tc.cfg, err, tc.want)
			}
		})
	}
}

// TestEnrollDefaultsServerName pins that an empty ServerName becomes
// "atc-agent", the name the test CA issues its certificate for.
func TestEnrollDefaultsServerName(t *testing.T) {
	srv, lis, dir := newAgentTestServer(t)
	token, _, err := srv.Enrollment().Create(context.Background(), "node-default-name", time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	resp, err := enroll(context.Background(), enrollConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-default-name",
		Token:         token,
		Credentials:   resolveCredentialPaths(filepath.Join(dir, "agent"), "", "", filepath.Join(dir, "ca", "ca.crt")),
		DialContext:   bufconnDialer(lis),
		// ServerName deliberately empty: enroll defaults it.
	})
	if err != nil {
		t.Fatalf("enroll with an empty server name: %v", err)
	}
	if resp.GetNotAfterUnix() == 0 {
		t.Fatal("enroll returned no certificate expiry")
	}
}

// TestEnrollFailsWhenCAMissing pins the loadCA error path.
func TestEnrollFailsWhenCAMissing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-ca.crt")
	_, err := enroll(context.Background(), enrollConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-a",
		Token:         "one-time",
		Credentials:   credentialPaths{CA: missing},
	})
	if err == nil || !strings.Contains(err.Error(), "read CA certificate "+missing) {
		t.Fatalf("enroll with a missing CA = %v, want a read CA certificate error", err)
	}
}

// TestEnrollReportsUnusableServerAddress pins the dialAgent error path:
// grpc.NewClient rejects a target with an invalid URL escape before any
// connection is attempted (an actual dial failure surfaces on the RPC
// instead).
func TestEnrollReportsUnusableServerAddress(t *testing.T) {
	_, _, dir := newAgentTestServer(t)
	const address = "127.0.0.1:1%zz"
	_, err := enroll(context.Background(), enrollConfig{
		ServerAddress: address,
		HostID:        "node-a",
		Token:         "one-time",
		Credentials:   credentialPaths{CA: filepath.Join(dir, "ca", "ca.crt")},
	})
	if err == nil || !strings.Contains(err.Error(), "agent: dial "+address) {
		t.Fatalf("enroll with an unparseable address = %v, want a dial error naming %q", err, address)
	}
}

// TestEnrollReportsDialFailure pins that a failing dialer surfaces as a real
// error instead of a fabricated success.
func TestEnrollReportsDialFailure(t *testing.T) {
	_, _, dir := newAgentTestServer(t)
	_, err := enroll(context.Background(), enrollConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-a",
		Token:         "one-time",
		Credentials:   credentialPaths{CA: filepath.Join(dir, "ca", "ca.crt")},
		DialContext:   func(context.Context, string) (net.Conn, error) { return nil, errors.New("boom") },
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("enroll with a failing dialer = %v, want the dialer error", err)
	}
}

// TestEnrollRejectedByServer pins the Enroll RPC error path: the in-process
// server refuses an unknown enrollment token.
func TestEnrollRejectedByServer(t *testing.T) {
	_, lis, dir := newAgentTestServer(t)
	_, err := enroll(context.Background(), enrollConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-a",
		Token:         "not-a-real-token",
		Credentials:   credentialPaths{CA: filepath.Join(dir, "ca", "ca.crt")},
		DialContext:   bufconnDialer(lis),
	})
	if err == nil || !strings.Contains(err.Error(), "agent: enroll:") {
		t.Fatalf("enroll with a bogus token = %v, want an enroll error", err)
	}
}

// TestEnrollFailsToPersistIdentity pins the persist error path: the enrollment
// succeeds but the key cannot be written because its parent is a regular file.
func TestEnrollFailsToPersistIdentity(t *testing.T) {
	srv, lis, dir := newAgentTestServer(t)
	token, _, err := srv.Enrollment().Create(context.Background(), "node-persist", time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = enroll(context.Background(), enrollConfig{
		ServerAddress: "127.0.0.1:1",
		HostID:        "node-persist",
		Token:         token,
		Credentials: credentialPaths{
			Cert: filepath.Join(dir, "agent", "agent.crt"),
			Key:  filepath.Join(blocker, "agent.key"), // parent is a file: the write must fail
			CA:   filepath.Join(dir, "ca", "ca.crt"),
		},
		DialContext: bufconnDialer(lis),
	})
	if err == nil || !strings.Contains(err.Error(), "agent: persist enrolled identity:") {
		t.Fatalf("enroll with an unwritable key path = %v, want a persist error", err)
	}
}
