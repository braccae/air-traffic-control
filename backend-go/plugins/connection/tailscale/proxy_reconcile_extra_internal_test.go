package tailscale

import (
	"io"
	"net"
	"testing"
)

// TestEnsureProxiesLockedHTTPOnlyMode covers the http-only branch of the mode
// switch: with SOCKS disabled the reported mode must still be "http".
func TestEnsureProxiesLockedHTTPOnlyMode(t *testing.T) {
	p := New()
	cfg := tsnetSettings{
		ProxyMode:       "http",
		ProxyHTTPListen: "127.0.0.1:0",
	}
	p.mu.Lock()
	p.ensureProxiesLocked(cfg, directDialer{})
	p.mu.Unlock()
	t.Cleanup(func() {
		p.mu.Lock()
		p.closeProxiesLocked()
		p.mu.Unlock()
	})

	st := p.proxyStatus()
	if st.Mode != "http" {
		t.Fatalf("Mode = %q, want http", st.Mode)
	}
	if st.HTTP == "" || st.Socks != "" {
		t.Fatalf("listeners = %+v, want only the HTTP one", st)
	}
}

// TestSocksProxyLogsRejectedClient covers the SOCKS server's Logf hook: a
// client offering only an auth method the server does not accept makes the
// connection handler fail and report through the hook.
func TestSocksProxyLogsRejectedClient(t *testing.T) {
	p := New()
	cfg := tsnetSettings{
		ProxyMode:        "socks",
		ProxySocksListen: "127.0.0.1:0",
	}
	p.mu.Lock()
	p.ensureProxiesLocked(cfg, directDialer{})
	p.mu.Unlock()
	t.Cleanup(func() {
		p.mu.Lock()
		p.closeProxiesLocked()
		p.mu.Unlock()
	})

	st := p.proxyStatus()
	if st.Socks == "" {
		t.Fatalf("proxy status = %+v, want a SOCKS listener", st)
	}

	conn, err := net.Dial("tcp", st.Socks)
	if err != nil {
		t.Fatalf("dial socks proxy: %v", err)
	}
	defer conn.Close()
	// Version 5 with a single offered method: username/password. The server
	// runs without credentials here, so it only accepts "no auth" and rejects
	// the greeting, which is logged.
	if _, err := conn.Write([]byte{5, 1, 1}); err != nil {
		t.Fatalf("write greeting: %v", err)
	}
	// Reading to EOF waits for the handler goroutine to log and close.
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatalf("read rejection: %v", err)
	}
}
