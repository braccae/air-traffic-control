package tailscale

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProxyEnabledHTTPOnly(t *testing.T) {
	socks, httpProxy := tsnetSettings{ProxyMode: "http"}.proxyEnabled()
	if socks || !httpProxy {
		t.Fatalf("http mode = (socks %v, http %v), want only the HTTP listener", socks, httpProxy)
	}
}

func TestResolveProxyCredentialsReportsWriteAndRenameFailures(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "tsnet")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	credPath := proxyCredentialsPath(stateDir)

	// The temporary file is a directory, so writing the credentials fails.
	if err := os.MkdirAll(credPath+".tmp", 0o700); err != nil {
		t.Fatalf("mkdir tmp blocker: %v", err)
	}
	if _, _, err := resolveProxyCredentials(tsnetSettings{StateDir: stateDir}, true); err == nil {
		t.Fatal("resolveProxyCredentials succeeded although the credentials file cannot be written")
	}
	if err := os.RemoveAll(credPath + ".tmp"); err != nil {
		t.Fatalf("remove tmp blocker: %v", err)
	}

	// The target is a non-empty directory, so the rename fails.
	if err := os.MkdirAll(filepath.Join(credPath, "locked"), 0o700); err != nil {
		t.Fatalf("mkdir target blocker: %v", err)
	}
	if _, _, err := resolveProxyCredentials(tsnetSettings{StateDir: stateDir}, true); err == nil {
		t.Fatal("resolveProxyCredentials succeeded although the credentials file cannot be renamed")
	}
}

func TestEnsureProxiesLockedReportsHTTPListenerFailure(t *testing.T) {
	p := New()
	p.mu.Lock()
	p.ensureProxiesLocked(tsnetSettings{
		ProxyMode:        "both",
		ProxySocksListen: "127.0.0.1:0",
		ProxyHTTPListen:  "invalid-address",
	}, directDialer{})
	p.mu.Unlock()
	t.Cleanup(func() {
		p.mu.Lock()
		p.closeProxiesLocked()
		p.mu.Unlock()
	})

	st := p.proxyStatus()
	if !strings.Contains(st.Error, "HTTP proxy listener") {
		t.Fatalf("proxy error = %q, want the HTTP listener failure", st.Error)
	}
	if st.Socks == "" {
		t.Fatalf("SOCKS listener did not start: %+v", st)
	}
}

func TestHTTPProxyHandlerForwardsRelativeRequest(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "backend:"+r.URL.Path)
	}))
	defer backend.Close()

	h := newHTTPProxyHandler(directDialer{}.Dial, nil)
	req := httptest.NewRequest(http.MethodGet, "/plain", nil)
	req.Host = backend.Listener.Addr().String()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "backend:/plain" {
		t.Fatalf("proxied response = %d %q", rec.Code, rec.Body.String())
	}
}

func TestHTTPProxyHandlerReportsDialFailure(t *testing.T) {
	h := newHTTPProxyHandler(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial boom")
	}, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://unreachable.invalid/x", nil))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
}

// hijackWriter is a ResponseWriter that can hand out an arbitrary connection.
type hijackWriter struct {
	http.ResponseWriter
	conn net.Conn
	rw   *bufio.ReadWriter
}

func (h hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, h.rw, nil
}

// hijackErrorWriter implements Hijack but always fails it.
type hijackErrorWriter struct{ http.ResponseWriter }

func (hijackErrorWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("hijack boom")
}

func newHijackWriter(w http.ResponseWriter, conn net.Conn) hijackWriter {
	return hijackWriter{
		ResponseWriter: w,
		conn:           conn,
		rw:             bufio.NewReadWriter(bufio.NewReader(strings.NewReader("")), bufio.NewWriter(io.Discard)),
	}
}

func TestHTTPProxyConnectReportsHijackFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	h := newHTTPProxyHandler(directDialer{}.Dial, nil)
	h.connect(hijackErrorWriter{rec}, httptest.NewRequest(http.MethodConnect, "http://example.invalid", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestHTTPProxyConnectDefaultsPort(t *testing.T) {
	dialed := ""
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		return nil, errors.New("refused")
	}
	h := newHTTPProxyHandler(dial, nil)
	req := httptest.NewRequest(http.MethodConnect, "http://127.0.0.1", nil)
	req.Host = "127.0.0.1"
	h.connect(newHijackWriter(httptest.NewRecorder(), &stubConn{}), req)

	if dialed != "127.0.0.1:443" {
		t.Fatalf("dialed %q, want the default CONNECT port", dialed)
	}
}

// failWriteConn accepts a hijack but cannot send the 200 response back.
type failWriteConn struct{ *stubConn }

func (failWriteConn) Write([]byte) (int, error) { return 0, errors.New("write boom") }

func TestHTTPProxyConnectReturnsWhenClientWriteFails(t *testing.T) {
	upstream := startEchoServer(t)
	h := newHTTPProxyHandler(directDialer{}.Dial, nil)
	req := httptest.NewRequest(http.MethodConnect, "http://"+upstream, nil)
	req.Host = upstream

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.connect(newHijackWriter(httptest.NewRecorder(), failWriteConn{&stubConn{}}), req)
	}()
	<-done // must not block on the unacknowledged tunnel
}
