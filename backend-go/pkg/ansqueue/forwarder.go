package ansqueue

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

const (
	// loopbackDialTimeout bounds a single upstream dial. It is applied on top
	// of the forwarder lifecycle context, so Close aborts a pending dial too.
	loopbackDialTimeout = 20 * time.Second
)

// loopbackForwarder exposes a target that is only reachable through a plugin
// transport (ATC's tsnet node) on 127.0.0.1, so an external process —
// ansible-playbook — can connect over plain TCP without needing a host-level
// tailscaled route or MagicDNS resolution.
type loopbackForwarder struct {
	listener net.Listener
	port     int
	target   string

	// ctx is the forwarder lifecycle context. Close cancels it, which aborts
	// pending dials and signals handlers to shut down.
	ctx    context.Context
	cancel context.CancelFunc

	closeOnce sync.Once
	mu        sync.Mutex
	closed    bool
	conns     map[net.Conn]struct{}
	wg        sync.WaitGroup
}

// startLoopbackForwarder opens an ephemeral loopback listener that forwards
// every accepted connection to target via dialer.
func startLoopbackForwarder(dialer plugin.Dialer, target string) (*loopbackForwarder, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return nil, fmt.Errorf("ansqueue: unexpected listener address %s", listener.Addr())
	}

	ctx, cancel := context.WithCancel(context.Background())
	f := &loopbackForwarder{
		listener: listener,
		port:     addr.Port,
		target:   target,
		ctx:      ctx,
		cancel:   cancel,
		conns:    make(map[net.Conn]struct{}),
	}
	f.wg.Add(1)
	go f.serve(dialer)
	return f, nil
}

func (f *loopbackForwarder) serve(dialer plugin.Dialer) {
	defer f.wg.Done()
	for {
		conn, err := f.listener.Accept()
		if err != nil {
			return
		}
		// Accept can race with Close: if shutdown already started, the
		// connection was never tracked and would otherwise leak, so close it
		// here instead.
		if !f.track(conn) {
			_ = conn.Close()
			continue
		}
		f.wg.Add(1)
		go f.forward(dialer, conn)
	}
}

// track registers an accepted client connection so Close can tear it down. It
// reports false once shutdown has begun, in which case conn is not tracked.
func (f *loopbackForwarder) track(conn net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	f.conns[conn] = struct{}{}
	return true
}

func (f *loopbackForwarder) untrack(conn net.Conn) {
	f.mu.Lock()
	delete(f.conns, conn)
	f.mu.Unlock()
}

// forward proxies one accepted client connection to the upstream target. It
// always releases the client connection, the upstream connection (when
// opened) and its wait-group slot.
func (f *loopbackForwarder) forward(dialer plugin.Dialer, conn net.Conn) {
	defer f.wg.Done()
	defer f.untrack(conn)
	defer conn.Close()

	dialCtx, cancel := context.WithTimeout(f.ctx, loopbackDialTimeout)
	upstream, err := dialer.Dial(dialCtx, "tcp", f.target)
	cancel()
	if err != nil {
		return
	}
	defer upstream.Close()

	// Both copy directions must end before the handler returns. Closing both
	// connections when either direction finishes unblocks the other one, so
	// an idle or half-open peer cannot pin this handler (or Close) forever.
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = conn.Close()
			_ = upstream.Close()
		})
	}

	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = io.Copy(upstream, conn)
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = io.Copy(conn, upstream)
	}()

	<-done
	closeBoth()
	<-done
}

// Close stops the forwarder: it closes the listener, cancels the lifecycle
// context (aborting pending dials) and closes every tracked client
// connection, which unblocks the copy handlers. It is idempotent and returns
// once all forwarder goroutines have exited.
func (f *loopbackForwarder) Close() {
	f.closeOnce.Do(func() {
		f.cancel()
		_ = f.listener.Close()

		f.mu.Lock()
		f.closed = true
		conns := make([]net.Conn, 0, len(f.conns))
		for conn := range f.conns {
			conns = append(conns, conn)
		}
		f.mu.Unlock()

		for _, conn := range conns {
			_ = conn.Close()
		}
		f.wg.Wait()
	})
}

// isTailnetAddress reports whether host is a Tailscale CGNAT address
// (100.64.0.0/10) or a MagicDNS name.
func isTailnetAddress(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.HasSuffix(host, ".ts.net") {
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) != 4 || parts[0] != "100" {
		return false
	}
	second, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return second >= 64 && second <= 127
}
