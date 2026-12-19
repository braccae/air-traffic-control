package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// failingListener fails every Accept with a fixed error so the serve loop can
// be driven into its error-return path without binding a port.
type failingListener struct {
	err error
}

func (l *failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l *failingListener) Close() error              { return nil }
func (l *failingListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// TestServeAndShutdown_ReturnsNilAfterContextCancel drives serveAndShutdown
// (the listener-less wrapper) and asserts a signal-driven stop is a clean nil.
func TestServeAndShutdown_ReturnsNilAfterContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := &http.Server{Addr: "127.0.0.1:0"}
	done := make(chan error, 1)
	go func() { done <- serveAndShutdown(ctx, srv, nil, nil) }()

	// Give ListenAndServe a moment to bind the ephemeral port so the happy
	// path, not just the pre-shutdown race, is exercised.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveAndShutdown returned %v, want nil after cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveAndShutdown did not return after cancellation")
	}
}

// TestServeAndShutdown_ReportsServeError covers the unexpected serve error
// path: the listener fails before the context is done and the error is
// returned instead of being treated as a clean stop.
func TestServeAndShutdown_ReportsServeError(t *testing.T) {
	acceptErr := errors.New("accept boom")
	err := serveAndShutdownListener(context.Background(), &http.Server{}, &failingListener{err: acceptErr}, nil, nil)
	if err == nil {
		t.Fatal("expected the listener error to be returned")
	}
	if !strings.Contains(err.Error(), "accept boom") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestServeAndShutdown_AlreadyClosedServerReturnsNil covers the ErrServerClosed
// branch: a server that was shut down before serving reports a clean stop.
func TestServeAndShutdown_AlreadyClosedServerReturnsNil(t *testing.T) {
	srv := &http.Server{}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("pre-shutdown: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	if err := serveAndShutdownListener(context.Background(), srv, ln, nil, nil); err != nil {
		t.Fatalf("already-shut-down server returned %v, want nil", err)
	}
}

// TestServeAndShutdown_ClosesNilServices proves the shutdown path tolerates a
// daemon with no services wired (nil receiver methods).
func TestServeAndShutdown_ClosesNilServices(t *testing.T) {
	ln := newShutdownTestListener()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- serveAndShutdownListener(ctx, &http.Server{}, ln, nil, nil) }()
	select {
	case <-ln.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("server never started accepting")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("nil services returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveAndShutdownListener did not return")
	}
}

// TestDaemonServicesStop_LogsCloserError covers the cleanup step error branch:
// a failing Close is logged and later steps still run.
func TestDaemonServicesStop_LogsCloserError(t *testing.T) {
	sshPool := &fakeServiceCloser{err: errors.New("ssh pool close failed")}
	hostStore := &fakeServiceCloser{}
	services := &daemonServices{sshPool: sshPool, hostStore: hostStore}

	services.Stop(context.Background())

	if got := sshPool.calls.Load(); got != 1 {
		t.Fatalf("ssh pool closed %d times, want 1", got)
	}
	if got := hostStore.calls.Load(); got != 1 {
		t.Fatalf("host store closed %d times after a failing step, want 1", got)
	}
}
