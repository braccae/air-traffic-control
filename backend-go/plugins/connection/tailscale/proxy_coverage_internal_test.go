package tailscale

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeProxyModeAliases(t *testing.T) {
	cases := map[string]string{
		"":          "auto",
		"auto":      "auto",
		"weird":     "auto",
		"OFF":       "off",
		"none":      "off",
		"disabled":  "off",
		"SOCKS5":    "socks",
		"socks":     "socks",
		"https":     "http",
		"all":       "both",
		"on":        "both",
		" enabled ": "both",
	}
	for in, want := range cases {
		if got := normalizeProxyMode(in); got != want {
			t.Errorf("normalizeProxyMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunningInContainerHonoursEnvMarkers(t *testing.T) {
	t.Setenv("container", "podman")
	if !runningInContainer() {
		t.Fatal("container env marker was not detected")
	}
	t.Setenv("container", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	if !runningInContainer() {
		t.Fatal("KUBERNETES_SERVICE_HOST was not detected")
	}

	// Ambient probe: exercises the marker/cgroup scan on the real host. Its
	// result is environment-dependent, so it is deliberately not asserted.
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	_ = runningInContainer()
}

func TestListenExposesBeyondLoopback(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:1055", false},
		{"[::1]:1055", false},
		{"localhost:1055", false},
		{"0.0.0.0:1055", true},
		{":1055", true},
		{"[::]:1055", true},
		{"192.168.1.5:1055", true},
		{"10.0.0.5:9000", true},
		{"not-an-address", true},
	}
	for _, tc := range cases {
		if got := listenExposesBeyondLoopback(tc.addr); got != tc.want {
			t.Errorf("listenExposesBeyondLoopback(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestProxyCredentialsPathFollowsStateDir(t *testing.T) {
	if got := proxyCredentialsPath(""); got != "" {
		t.Fatalf("proxyCredentialsPath(\"\") = %q", got)
	}
	if got := proxyCredentialsPath("/data/tsnet"); got != "/data/proxy-credentials.json" {
		t.Fatalf("proxyCredentialsPath = %q", got)
	}
}

func TestResolveProxyCredentialsPrefersOperatorValues(t *testing.T) {
	creds, path, err := resolveProxyCredentials(tsnetSettings{ProxyUsername: "u", ProxyPassword: "p"}, true)
	if err != nil {
		t.Fatalf("resolveProxyCredentials: %v", err)
	}
	if creds == nil || creds.Username != "u" || creds.Password != "p" {
		t.Fatalf("creds = %+v", creds)
	}
	if path != "" {
		t.Fatalf("path = %q, want empty for operator credentials", path)
	}
}

func TestResolveProxyCredentialsReusesStoredFile(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "tsnet")
	stored := `{"username":"atc-stored","password":"secret"}`
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	if err := os.WriteFile(proxyCredentialsPath(stateDir), []byte(stored), 0o600); err != nil {
		t.Fatalf("write stored credentials: %v", err)
	}

	creds, path, err := resolveProxyCredentials(tsnetSettings{StateDir: stateDir}, true)
	if err != nil {
		t.Fatalf("resolveProxyCredentials: %v", err)
	}
	if creds == nil || creds.Username != "atc-stored" || creds.Password != "secret" {
		t.Fatalf("creds = %+v, want the stored pair", creds)
	}
	if path != proxyCredentialsPath(stateDir) {
		t.Fatalf("path = %q", path)
	}
}

func TestResolveProxyCredentialsRegeneratesCorruptFile(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "tsnet")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	storedPath := proxyCredentialsPath(stateDir)
	if err := os.WriteFile(storedPath, []byte("not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt credentials: %v", err)
	}

	creds, path, err := resolveProxyCredentials(tsnetSettings{StateDir: stateDir}, true)
	if err != nil {
		t.Fatalf("resolveProxyCredentials: %v", err)
	}
	if creds == nil || creds.Username == "" || creds.Password == "" {
		t.Fatalf("creds = %+v", creds)
	}
	if path != storedPath {
		t.Fatalf("path = %q", path)
	}
	info, err := os.Stat(storedPath)
	if err != nil {
		t.Fatalf("stat regenerated file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("regenerated credentials mode = %o, want 600", info.Mode().Perm())
	}
}

func TestResolveProxyCredentialsWithoutStateDirIsProcessOnly(t *testing.T) {
	creds, path, err := resolveProxyCredentials(tsnetSettings{}, true)
	if err != nil {
		t.Fatalf("resolveProxyCredentials: %v", err)
	}
	if creds == nil || creds.Username == "" || creds.Password == "" {
		t.Fatalf("creds = %+v", creds)
	}
	if path != "" {
		t.Fatalf("path = %q, want empty without a state dir", path)
	}
}

func TestResolveProxyCredentialsReportsWriteFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	// The credentials path's parent is a regular file, so MkdirAll fails.
	if _, _, err := resolveProxyCredentials(tsnetSettings{StateDir: filepath.Join(blocker, "tsnet")}, true); err == nil {
		t.Fatal("resolveProxyCredentials succeeded although the state dir cannot be created")
	}
}

func TestHTTPProxyEnforcesCredentials(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "proxied-ok")
	}))
	defer backend.Close()

	h := newHTTPProxyHandler(directDialer{}.Dial, &proxyCredentials{Username: "u", Password: "p"})

	// Unauthenticated requests are rejected with a challenge.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, backend.URL, nil))
	if rec.Code != http.StatusProxyAuthRequired {
		t.Fatalf("unauthenticated status = %d, want 407", rec.Code)
	}
	if rec.Header().Get("Proxy-Authenticate") == "" {
		t.Fatal("407 response has no Proxy-Authenticate challenge")
	}

	// A wrong password is rejected too.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, backend.URL, nil)
	req.SetBasicAuth("u", "wrong")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusProxyAuthRequired {
		t.Fatalf("wrong-password status = %d, want 407", rec.Code)
	}

	// Correct credentials reach the target through the proxy.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, backend.URL, nil)
	req.SetBasicAuth("u", "p")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "proxied-ok" {
		t.Fatalf("authorized body = %q", rec.Body.String())
	}
}

func TestHTTPProxyConnectWithoutHijackerFails(t *testing.T) {
	h := newHTTPProxyHandler(directDialer{}.Dial, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodConnect, "http://example.invalid", nil)
	req.Host = "example.invalid:443"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("CONNECT without a hijacker status = %d, want 500", rec.Code)
	}
}

func TestHTTPProxyConnectReportsDialFailure(t *testing.T) {
	h := newHTTPProxyHandler(directDialer{}.Dial, nil)
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	// Port 1 on loopback is refused, so the tunnel cannot be established.
	if _, err := io.WriteString(conn, "CONNECT 127.0.0.1:1 HTTP/1.1\r\nHost: 127.0.0.1:1\r\n\r\n"); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if !strings.Contains(string(raw), "502 Bad Gateway") {
		t.Fatalf("CONNECT response = %q, want 502", raw)
	}
}

func TestEnsureProxiesLockedReusesFingerprint(t *testing.T) {
	p := New()
	cfg := tsnetSettings{ProxyMode: "off"}

	p.mu.Lock()
	p.ensureProxiesLocked(cfg, directDialer{})
	firstFP := p.proxyFP
	p.ensureProxiesLocked(cfg, directDialer{}) // same config: early return
	sameFP := p.proxyFP
	p.mu.Unlock()

	if firstFP == "" || sameFP != firstFP {
		t.Fatalf("proxy fingerprint = %q -> %q", firstFP, sameFP)
	}
	if st := p.proxyStatus(); st.Mode != "off" {
		t.Fatalf("proxy status = %+v, want off", st)
	}
}

func TestEnsureProxiesLockedReportsListenerFailures(t *testing.T) {
	p := New()
	cfg := tsnetSettings{
		ProxyMode:        "both",
		ProxySocksListen: "invalid-address",
		ProxyHTTPListen:  "invalid-address-too",
	}
	p.mu.Lock()
	p.ensureProxiesLocked(cfg, directDialer{})
	p.mu.Unlock()
	st := p.proxyStatus()

	if st.Error == "" || !strings.Contains(st.Error, "SOCKS5 listener") {
		t.Fatalf("proxy error = %q, want the SOCKS5 listener failure", st.Error)
	}
	if st.Socks != "" || st.HTTP != "" {
		t.Fatalf("proxy bound despite invalid addresses: %+v", st)
	}
}

func TestEnsureProxiesLockedReportsCredentialFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	p := New()
	cfg := tsnetSettings{
		ProxyMode:        "socks",
		ProxySocksListen: "0.0.0.0:0",
		StateDir:         filepath.Join(blocker, "tsnet"),
	}
	p.mu.Lock()
	p.ensureProxiesLocked(cfg, directDialer{})
	p.mu.Unlock()
	st := p.proxyStatus()

	if !strings.Contains(st.Error, "proxy credentials unavailable") {
		t.Fatalf("proxy error = %q", st.Error)
	}
	if st.Socks != "" {
		t.Fatalf("proxy started without credentials: %+v", st)
	}
}

func TestCloseProxiesLockedClosesBareHTTPListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	p := New()
	p.proxyHTTPLn = ln

	p.mu.Lock()
	p.closeProxiesLocked()
	p.mu.Unlock()

	if _, err := ln.Accept(); err == nil {
		t.Fatal("HTTP listener still accepting after closeProxiesLocked")
	}
}

// The handler's auth helper is also exercised directly: a missing header, a
// matching pair, and the constant-time mismatch paths.
func TestHTTPProxyAuthorizedHelper(t *testing.T) {
	h := &httpProxyHandler{user: "u", pass: "p"}

	req := httptest.NewRequest(http.MethodGet, "http://example.invalid", nil)
	if h.authorized(req) {
		t.Fatal("request without basic auth was authorized")
	}
	req.SetBasicAuth("u", "p")
	if !h.authorized(req) {
		t.Fatal("matching credentials were rejected")
	}
	req.SetBasicAuth("u", "nope")
	if h.authorized(req) {
		t.Fatal("wrong password was authorized")
	}
}
