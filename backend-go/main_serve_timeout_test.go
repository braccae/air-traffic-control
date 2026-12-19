package main

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// TestServeAndShutdown_BoundedWhenHandlerWedged covers the shutdown deadline:
// an in-flight handler that never returns keeps http.Server.Shutdown waiting,
// so serveAndShutdownListener must give up after shutdownTimeout, log the
// timeout, and still return cleanly instead of hanging the daemon.
func TestServeAndShutdown_BoundedWhenHandlerWedged(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveAndShutdownListener(ctx, srv, ln, nil, nil) }()

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, err := http.Get("http://" + ln.Addr().String())
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never started")
	}

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveAndShutdownListener returned %v, want nil", err)
		}
		if elapsed := time.Since(start); elapsed < shutdownTimeout {
			t.Fatalf("returned after %s, before the %s shutdown timeout", elapsed, shutdownTimeout)
		}
	case <-time.After(shutdownTimeout + 10*time.Second):
		t.Fatal("serveAndShutdownListener did not return after the shutdown timeout")
	}

	unblock()
	select {
	case <-clientDone:
	case <-time.After(5 * time.Second):
		t.Fatal("client request did not finish after the handler was released")
	}
}
