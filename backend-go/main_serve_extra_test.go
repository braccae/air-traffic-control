package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// closeErrorListener accepts until closed, and reports an error from Close so
// the shutdown sequence sees a non-nil http.Server.Shutdown result.
type closeErrorListener struct {
	accepted  chan struct{}
	closed    chan struct{}
	acceptOne sync.Once
	closeOnce sync.Once
}

func newCloseErrorListener() *closeErrorListener {
	return &closeErrorListener{accepted: make(chan struct{}), closed: make(chan struct{})}
}

func (l *closeErrorListener) Accept() (net.Conn, error) {
	l.acceptOne.Do(func() { close(l.accepted) })
	<-l.closed
	return nil, net.ErrClosed
}

func (l *closeErrorListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return errors.New("listener close failed")
}

func (l *closeErrorListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}
}

// TestServeAndShutdown_LogsHTTPShutdownError covers the shutdown branch where
// draining the HTTP server reports an error: it is logged, the daemon still
// returns a clean nil, and the already-closed serve goroutine is drained.
func TestServeAndShutdown_LogsHTTPShutdownError(t *testing.T) {
	ln := newCloseErrorListener()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- serveAndShutdownListener(ctx, &http.Server{}, ln, nil, nil) }()

	select {
	case <-ln.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("http server never started accepting")
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveAndShutdownListener returned %v, want nil despite the drain error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveAndShutdownListener did not return after cancellation")
	}
}
