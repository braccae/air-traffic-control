package proxy_test

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/cmd/proxy"
)

// scriptedConn is a net.Conn whose reads and writes are supplied by the test.
// It keeps the stream-forwarding tests off real sockets while still exercising
// the io.Copy paths in ForwardStreams.
type scriptedConn struct {
	readFn  func([]byte) (int, error)
	writeFn func([]byte) (int, error)
	closed  chan struct{}
	once    sync.Once
}

func newScriptedConn(readFn, writeFn func([]byte) (int, error)) *scriptedConn {
	return &scriptedConn{
		readFn:  readFn,
		writeFn: writeFn,
		closed:  make(chan struct{}),
	}
}

// blockUntilClosed parks a Read until the connection is closed, which is what
// a peer that never sends data looks like.
func (c *scriptedConn) blockUntilClosed([]byte) (int, error) {
	<-c.closed
	return 0, io.EOF
}

func (c *scriptedConn) Read(b []byte) (int, error)  { return c.readFn(b) }
func (c *scriptedConn) Write(b []byte) (int, error) { return c.writeFn(b) }
func (c *scriptedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}
func (c *scriptedConn) LocalAddr() net.Addr              { return &net.IPAddr{} }
func (c *scriptedConn) RemoteAddr() net.Addr             { return &net.IPAddr{} }
func (c *scriptedConn) SetDeadline(time.Time) error      { return nil }
func (c *scriptedConn) SetReadDeadline(time.Time) error  { return nil }
func (c *scriptedConn) SetWriteDeadline(time.Time) error { return nil }

// blockingReader never produces input until release is closed, mimicking an
// idle stdin while the other direction is under test.
type blockingReader struct {
	release chan struct{}
}

func (r *blockingReader) Read([]byte) (int, error) {
	<-r.release
	return 0, io.EOF
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

type eofWriter struct{}

func (eofWriter) Write([]byte) (int, error) { return 0, io.EOF }

func dialerFor(conn net.Conn) *stubDialer {
	return &stubDialer{
		dialFn: func(context.Context, string, string) (net.Conn, error) {
			return conn, nil
		},
	}
}

func TestForwardStreamsDialError(t *testing.T) {
	dialErr := errors.New("connection refused")

	tests := []struct {
		name    string
		host    string
		port    string
		wantAdr string
	}{
		{name: "hostname", host: "node.example", port: "22", wantAdr: "node.example:22"},
		{name: "ipv6 literal is bracketed", host: "::1", port: "2222", wantAdr: "[::1]:2222"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotNetwork, gotAddress string
			dialer := &stubDialer{
				dialFn: func(_ context.Context, network, address string) (net.Conn, error) {
					gotNetwork, gotAddress = network, address
					return nil, dialErr
				},
			}

			err := proxy.ForwardStreams(context.Background(), dialer, tt.host, tt.port, strings.NewReader(""), io.Discard)
			if !errors.Is(err, dialErr) {
				t.Fatalf("error = %v, want wrapping %v", err, dialErr)
			}
			if want := "failed to dial target " + tt.wantAdr; !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q does not contain %q", err, want)
			}
			if gotNetwork != "tcp" {
				t.Fatalf("dial network = %q, want tcp", gotNetwork)
			}
			if gotAddress != tt.wantAdr {
				t.Fatalf("dial address = %q, want %q", gotAddress, tt.wantAdr)
			}
		})
	}
}

func TestForwardStreamsContextCanceled(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	conn := newScriptedConn(nil, func(b []byte) (int, error) { return len(b), nil })
	conn.readFn = conn.blockUntilClosed

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := proxy.ForwardStreams(ctx, dialerFor(conn), "node.example", "22", &blockingReader{release: release}, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestForwardStreamsInputCopyError(t *testing.T) {
	copyErr := errors.New("stdin exploded")

	conn := newScriptedConn(nil, func(b []byte) (int, error) { return len(b), nil })
	conn.readFn = conn.blockUntilClosed

	err := proxy.ForwardStreams(context.Background(), dialerFor(conn), "node.example", "22", errorReader{err: copyErr}, io.Discard)
	if !errors.Is(err, copyErr) {
		t.Fatalf("error = %v, want %v", err, copyErr)
	}
}

func TestForwardStreamsOutputCopyError(t *testing.T) {
	readErr := errors.New("remote hung up")
	release := make(chan struct{})
	defer close(release)

	conn := newScriptedConn(
		func([]byte) (int, error) { return 0, readErr },
		func(b []byte) (int, error) { return len(b), nil },
	)

	err := proxy.ForwardStreams(context.Background(), dialerFor(conn), "node.example", "22", &blockingReader{release: release}, io.Discard)
	if !errors.Is(err, readErr) {
		t.Fatalf("error = %v, want %v", err, readErr)
	}
}

func TestForwardStreamsOutputEOFIsSuccess(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	conn := newScriptedConn(
		func(b []byte) (int, error) { return copy(b, "data"), nil },
		func(b []byte) (int, error) { return len(b), nil },
	)

	err := proxy.ForwardStreams(context.Background(), dialerFor(conn), "node.example", "22", &blockingReader{release: release}, eofWriter{})
	if err != nil {
		t.Fatalf("error = %v, want nil for EOF on the output stream", err)
	}
}

func TestRunUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"node.example"}} {
		err := proxy.Run(args)
		if err == nil {
			t.Fatalf("Run(%v) = nil, want usage error", args)
		}
		if !strings.Contains(err.Error(), "usage: proxy <host> <port>") {
			t.Fatalf("Run(%v) error = %q, want usage message", args, err)
		}
	}
}

// TestRunDialFailure exercises the default standard-library dialer path: a
// loopback host reaches stdDialer, and an invalid port fails without any
// network traffic.
func TestRunDialFailure(t *testing.T) {
	err := proxy.Run([]string{"127.0.0.1", "not-a-port"})
	if err == nil {
		t.Fatal("Run = nil, want dial error")
	}
	if !strings.Contains(err.Error(), "failed to dial target 127.0.0.1:not-a-port") {
		t.Fatalf("error = %q, want dial failure for the target", err)
	}
}
