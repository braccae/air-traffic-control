package ansqueue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// dialerFunc adapts a function to plugin.Dialer for offline forwarder tests.
type dialerFunc func(ctx context.Context, network, address string) (net.Conn, error)

func (fn dialerFunc) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	return fn(ctx, network, address)
}

func startTestForwarder(t *testing.T, dialer dialerFunc) *loopbackForwarder {
	t.Helper()
	f, err := startLoopbackForwarder(dialer, "upstream.ts.net:22")
	if err != nil {
		t.Fatalf("startLoopbackForwarder: %v", err)
	}
	t.Cleanup(f.Close)
	return f
}

func dialTestClient(t *testing.T, f *loopbackForwarder) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.port)), 5*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// assertNoForwarderGoroutines fails when a forwarder goroutine survives Close.
func assertNoForwarderGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		if !strings.Contains(string(buf[:n]), "loopbackForwarder") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("forwarder goroutines still running after Close:\n%s", buf[:n])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLoopbackForwarderForwardsBothDirections(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	t.Cleanup(func() { _ = upstream.Close() })

	var dialMu sync.Mutex
	var dialedTarget string
	dialer := dialerFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
		dialMu.Lock()
		dialedTarget = address
		dialMu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, upstream.Addr().String())
	})
	f := startTestForwarder(t, dialer)

	serverErr := make(chan error, 1)
	go func() {
		conn, err := upstream.Accept()
		if err != nil {
			serverErr <- fmt.Errorf("accept upstream: %w", err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		// client -> upstream
		got := make([]byte, 5)
		if _, err := io.ReadFull(conn, got); err != nil {
			serverErr <- fmt.Errorf("read from client: %w", err)
			return
		}
		if string(got) != "hello" {
			serverErr <- fmt.Errorf("read from client = %q, want %q", got, "hello")
			return
		}
		// upstream -> client
		if _, err := conn.Write([]byte("world")); err != nil {
			serverErr <- fmt.Errorf("write to client: %w", err)
			return
		}
		serverErr <- nil
	}()

	client := dialTestClient(t, f)
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := client.Write([]byte("hello")); err != nil {
		t.Fatalf("write to forwarder: %v", err)
	}
	reply := make([]byte, 5)
	if _, err := io.ReadFull(client, reply); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if string(reply) != "world" {
		t.Fatalf("reply = %q, want %q", reply, "world")
	}

	select {
	case err := <-serverErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upstream server did not finish")
	}

	dialMu.Lock()
	target := dialedTarget
	dialMu.Unlock()
	if target != "upstream.ts.net:22" {
		t.Fatalf("dial target = %q, want %q", target, "upstream.ts.net:22")
	}
}

// TestLoopbackForwarderCloseWithIdleClient is the regression test for Close
// hanging on an idle client connection. It hangs on the old implementation,
// which waited on the copy handlers without closing their connections.
func TestLoopbackForwarderCloseWithIdleClient(t *testing.T) {
	upstreamClient, upstreamServer := net.Pipe()
	t.Cleanup(func() { _ = upstreamServer.Close() })

	dialed := make(chan struct{}, 1)
	dialer := dialerFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
		select {
		case dialed <- struct{}{}:
		default:
		}
		return upstreamClient, nil
	})
	f, err := startLoopbackForwarder(dialer, "upstream.ts.net:22")
	if err != nil {
		t.Fatalf("startLoopbackForwarder: %v", err)
	}
	_ = dialTestClient(t, f)
	select {
	case <-dialed:
	case <-time.After(5 * time.Second):
		t.Fatal("forwarder did not dial upstream")
	}

	closed := make(chan struct{})
	go func() {
		f.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked with an idle client connection open")
	}
	assertNoForwarderGoroutines(t)
}

func TestLoopbackForwarderCloseCancelsPendingDial(t *testing.T) {
	dialStarted := make(chan struct{})
	dialErr := make(chan error, 1)
	dialer := dialerFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
		close(dialStarted)
		<-ctx.Done()
		dialErr <- ctx.Err()
		return nil, ctx.Err()
	})
	f, err := startLoopbackForwarder(dialer, "upstream.ts.net:22")
	if err != nil {
		t.Fatalf("startLoopbackForwarder: %v", err)
	}
	client := dialTestClient(t, f)

	select {
	case <-dialStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("forwarder did not start dialing upstream")
	}

	closed := make(chan struct{})
	go func() {
		f.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked while a dial was in flight")
	}

	select {
	case err := <-dialErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dial context error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dial did not observe context cancellation")
	}

	// The accepted client connection must be closed as part of shutdown.
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("client connection still open after Close")
	}
}

func TestLoopbackForwarderFailedDialClosesClient(t *testing.T) {
	dialed := make(chan struct{})
	dialer := dialerFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
		close(dialed)
		return nil, errors.New("upstream unreachable")
	})
	f, err := startLoopbackForwarder(dialer, "upstream.ts.net:22")
	if err != nil {
		t.Fatalf("startLoopbackForwarder: %v", err)
	}
	client := dialTestClient(t, f)

	select {
	case <-dialed:
	case <-time.After(5 * time.Second):
		t.Fatal("forwarder did not dial upstream")
	}

	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("client connection still open after failed dial")
	}

	// Close waits on the handler's wait-group slot, so it returning proves
	// the failed dial released the handler.
	closed := make(chan struct{})
	go func() {
		f.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked after failed dial")
	}
}

func TestLoopbackForwarderDoubleClose(t *testing.T) {
	dialer := dialerFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	f := startTestForwarder(t, dialer)

	var closers sync.WaitGroup
	for i := 0; i < 4; i++ {
		closers.Add(1)
		go func() {
			defer closers.Done()
			f.Close()
		}()
	}
	done := make(chan struct{})
	go func() {
		closers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent Close calls did not return")
	}

	// A later Close is a no-op.
	f.Close()
}
