package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// getErrSessions fails every session lookup so loadSession's store-error arm
// is reachable offline.
type getErrSessions struct {
	SessionStore
	err error
}

func (s getErrSessions) GetSession(context.Context, string) (Session, bool, error) {
	return Session{}, false, s.err
}

// ---------------------------------------------------------------------------
// oidc.go
// ---------------------------------------------------------------------------

func TestNewOIDCClientDefaults(t *testing.T) {
	c := newOIDCClient(nil, nil)
	if c.httpClient == nil {
		t.Fatal("newOIDCClient(nil, nil) left the HTTP client nil")
	}
	if c.httpClient.Timeout != 15*time.Second {
		t.Fatalf("default HTTP timeout = %v, want 15s", c.httpClient.Timeout)
	}
	if c.now == nil || c.now().IsZero() {
		t.Fatalf("default clock = %v, want time.Now", c.now())
	}
}

func TestOIDCProviderRequiresIssuer(t *testing.T) {
	c := newOIDCClient(nil, nil)
	_, err := c.provider(context.Background(), "  ")
	if err == nil || err.Error() != "OIDC issuer URL is not configured" {
		t.Fatalf("provider error = %v, want the missing-issuer error", err)
	}
}

func TestOIDCExchangeProviderError(t *testing.T) {
	c := newOIDCClient(nil, nil)
	_, err := c.Exchange(context.Background(), Config{}, "", "", "code", "verifier")
	if err == nil || !strings.Contains(err.Error(), "OIDC issuer URL is not configured") {
		t.Fatalf("Exchange error = %v, want the provider error", err)
	}
}

// TestOIDCExchangeEmptyTokenResponse proves an empty token response is
// sanitized. oauth2 rejects a response without access_token before returning a
// token, so Exchange's nil/empty-token guard (oidc.go:113) is a ceiling.
func TestOIDCExchangeEmptyTokenResponse(t *testing.T) {
	issuer := newStubTokenIssuer(t, map[string]any{})
	c := newOIDCClient(nil, nil)
	_, err := c.Exchange(context.Background(), Config{IssuerURL: issuer, ClientID: "client"},
		"", "http://app.test/api/auth/oidc/callback", "code", "verifier")
	if err == nil {
		t.Fatal("Exchange accepted a token response without tokens")
	}
	if !strings.HasPrefix(err.Error(), "OIDC token exchange failed") {
		t.Fatalf("Exchange error = %q, want the sanitized exchange error", err)
	}
}

func TestSanitizeTokenError(t *testing.T) {
	retrieveErr := func(status int, body string) error {
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: status}, Body: []byte(body)}
	}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"short plain body becomes the code", retrieveErr(400, "invalid_request"),
			"OIDC token exchange failed (HTTP 400, invalid_request)"},
		{"json body is never echoed", retrieveErr(400, `{"error":"invalid_grant","access_token":"secret-token"}`),
			"OIDC token exchange failed (HTTP 400)"},
		{"long body is never echoed", retrieveErr(400, strings.Repeat("x", 65)),
			"OIDC token exchange failed (HTTP 400)"},
		{"no code and no body", retrieveErr(401, ""),
			"OIDC token exchange failed (HTTP 401)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeTokenError(tc.err)
			if got == nil || got.Error() != tc.want {
				t.Fatalf("sanitizeTokenError = %v, want %q", got, tc.want)
			}
			for _, leak := range []string{"secret-token", "access_token", strings.Repeat("x", 65)} {
				if strings.Contains(got.Error(), leak) {
					t.Fatalf("sanitized error leaks %q: %v", leak, got)
				}
			}
		})
	}

	t.Run("non retrieve error is wrapped", func(t *testing.T) {
		err := sanitizeTokenError(context.Canceled)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error %v does not wrap context.Canceled", err)
		}
		if !strings.HasPrefix(err.Error(), "OIDC token exchange failed: ") {
			t.Fatalf("error = %q, want the wrapped form", err)
		}
	})
}

func TestVerifyIDTokenProviderError(t *testing.T) {
	c := newOIDCClient(nil, nil)
	_, err := c.VerifyIDToken(context.Background(), Config{}, "raw-token", "nonce")
	if err == nil || !strings.Contains(err.Error(), "OIDC issuer URL is not configured") {
		t.Fatalf("VerifyIDToken error = %v, want the provider error", err)
	}
}

// TestVerifyIDTokenMissingSubject also exercises the sub-claims fallback: the
// same sub claim feeds tok.Subject, so both are empty and the fallback can
// never succeed (documented ceiling), but the fallback statement runs.
func TestVerifyIDTokenMissingSubject(t *testing.T) {
	provider := newFakeOIDC(t, "client", "")
	cfg := Config{IssuerURL: provider.issuer(), ClientID: "client"}
	c := newOIDCClient(nil, nil)
	raw := signRS256(t, provider.key, provider.kid, map[string]any{
		"iss":   provider.issuer(),
		"aud":   "client",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"nonce": "missing-sub-nonce",
	})
	_, err := c.VerifyIDToken(context.Background(), cfg, raw, "missing-sub-nonce")
	if err == nil || err.Error() != "ID token has no subject" {
		t.Fatalf("VerifyIDToken error = %v, want the missing-subject error", err)
	}
}

func TestIdentityFromClaimsDefaultRole(t *testing.T) {
	p := IdentityFromClaims(Config{DefaultRole: RoleOperator}, map[string]any{"sub": "subject-1"})
	if p.Role != RoleOperator {
		t.Fatalf("role = %q, want the configured default %q", p.Role, RoleOperator)
	}
	if p.Subject != "subject-1" || p.Method != MethodOIDC {
		t.Fatalf("principal = %+v", p)
	}
}

func TestFirstStringNoMatch(t *testing.T) {
	claims := map[string]any{"number": 42, "blank": "   ", "list": []string{"admin"}}
	if got := firstString(claims, "number", "blank", "list", "missing"); got != "" {
		t.Fatalf("firstString = %q, want empty when no key holds a non-blank string", got)
	}
}

// ---------------------------------------------------------------------------
// http.go
// ---------------------------------------------------------------------------

func TestMiddlewareWebSocketRejectsBelowViewer(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	seedSession(t, api, "no-role-token", Principal{Username: "x", Method: MethodLocal}, api.now().Add(time.Hour))

	handler := api.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a below-viewer session reached the websocket handler")
	}))
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "no-role-token"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ws status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "forbidden") {
		t.Fatalf("ws body = %q, want the forbidden message", rec.Body.String())
	}
}

func TestLoadSessionStoreError(t *testing.T) {
	env := newCoverEnv(t, func(o *Options) {
		o.Sessions = getErrSessions{SessionStore: o.Sessions, err: errors.New("session lookup boom")}
	})
	req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "any-token"})
	if _, ok := env.api.loadSession(req); ok {
		t.Fatal("loadSession honoured a session whose lookup failed")
	}
}

func TestLoadSessionTouchesStaleLastSeen(t *testing.T) {
	env := newCoverEnv(t)
	now := env.api.now()
	const token = "stale-token"
	if err := env.mem.CreateSession(t.Context(), Session{
		TokenHash:  HashToken(token),
		Principal:  Principal{Username: "alice", Role: RoleViewer, Method: MethodLocal},
		CreatedAt:  now.Add(-time.Hour),
		ExpiresAt:  now.Add(time.Hour),
		LastSeenAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
	if _, ok := env.api.loadSession(req); !ok {
		t.Fatal("loadSession rejected a live session")
	}
	got, _, _ := env.mem.GetSession(t.Context(), HashToken(token))
	if !got.LastSeenAt.Equal(now) {
		t.Fatalf("LastSeenAt = %v, want it touched to %v", got.LastSeenAt, now)
	}
}

func TestSetSessionCookieClampsExpiredTTL(t *testing.T) {
	env := newCoverEnv(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	env.api.setSessionCookie(rec, req, "token-value", env.api.now().Add(-time.Minute))

	header := rec.Header().Get("Set-Cookie")
	if strings.Contains(header, "Max-Age") {
		t.Fatalf("negative ttl leaked a Max-Age attribute (clamp not applied): %q", header)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].MaxAge != 0 || cookies[0].Value != "token-value" {
		t.Fatalf("cookie = %+v, want MaxAge 0", cookies)
	}
}

func TestSecureCookie(t *testing.T) {
	env := newCoverEnv(t)

	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	if !env.api.secureCookie(tlsReq) {
		t.Fatal("a TLS request must set a secure cookie")
	}

	t.Setenv("ATC_TRUST_PROXY", "1")
	proxyReq := httptest.NewRequest(http.MethodGet, "/", nil)
	proxyReq.Header.Set("X-Forwarded-Proto", "HTTPS")
	if !env.api.secureCookie(proxyReq) {
		t.Fatal("X-Forwarded-Proto: https from a trusted proxy must set a secure cookie")
	}

	t.Setenv("ATC_TRUST_PROXY", "")
	spoofed := httptest.NewRequest(http.MethodGet, "/", nil)
	spoofed.Header.Set("X-Forwarded-Proto", "https")
	if env.api.secureCookie(spoofed) {
		t.Fatal("untrusted forwarded headers must be ignored")
	}
}

func TestTrustProxy(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{"unparsable", "not-a-bool", false},
		{"one", "1", true},
		{"false", "false", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ATC_TRUST_PROXY", tc.value)
			if got := trustProxy(); got != tc.want {
				t.Fatalf("trustProxy with %q = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestRequestHostnameTrustsForwardedHost(t *testing.T) {
	t.Setenv("ATC_TRUST_PROXY", "1")
	req := httptest.NewRequest(http.MethodGet, "http://internal:18090/", nil)
	req.Header.Set("X-Forwarded-Host", "Public.Example:8443")
	if got := requestHostname(req); got != "public.example" {
		t.Fatalf("requestHostname = %q, want public.example", got)
	}
	req.Header.Set("X-Forwarded-Host", "")
	if got := requestHostname(req); got != "internal" {
		t.Fatalf("requestHostname without forwarded host = %q, want internal", got)
	}
}

func TestIsLoopbackName(t *testing.T) {
	cases := map[string]bool{
		"localhost":   true,
		"127.0.0.1":   true,
		"::1":         true,
		"example.com": false,
	}
	for name, want := range cases {
		if got := isLoopbackName(name); got != want {
			t.Errorf("isLoopbackName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSameOriginRejectsUnparsableOrigin(t *testing.T) {
	env := newCoverEnv(t)
	for _, origin := range []string{"%", "http://[::1"} {
		req := httptest.NewRequest(http.MethodPost, "/api/queue/execute", nil)
		req.Header.Set("Origin", origin)
		if env.api.sameOrigin(req) {
			t.Fatalf("origin %q was accepted", origin)
		}
	}
}

func TestIsLoopbackWithoutPort(t *testing.T) {
	cases := []struct {
		remote string
		want   bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"192.0.2.10", false},
	}
	for _, tc := range cases {
		if got := isLoopback(&http.Request{RemoteAddr: tc.remote}); got != tc.want {
			t.Errorf("isLoopback(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}
}

func TestCallbackURL(t *testing.T) {
	env := newCoverEnv(t, func(o *Options) {
		o.Settings = coverSettings(t, map[string]any{"redirectURL": "https://app.example/callback"})
	})
	req := httptest.NewRequest(http.MethodGet, "http://host/api/auth/oidc/login", nil)
	if got := env.api.callbackURL(req); got != "https://app.example/callback" {
		t.Fatalf("callbackURL = %q, want the configured redirect", got)
	}

	env = newCoverEnv(t)
	req = httptest.NewRequest(http.MethodGet, "http://app.example:8443/api/auth/oidc/login", nil)
	req.TLS = &tls.ConnectionState{}
	if got, want := env.api.callbackURL(req), "https://app.example:8443/api/auth/oidc/callback"; got != want {
		t.Fatalf("callbackURL = %q, want %q", got, want)
	}
}

func TestDecodeJSONBodyNilBody(t *testing.T) {
	var dst map[string]any
	if err := decodeJSONBody(&http.Request{Method: http.MethodPost}, &dst); err != nil {
		t.Fatalf("decodeJSONBody with a nil body = %v, want nil", err)
	}
	if dst != nil {
		t.Fatalf("dst = %v, want it untouched", dst)
	}
}

func TestRemoteIPWithoutPort(t *testing.T) {
	cases := map[string]string{
		"192.0.2.5":         "192.0.2.5",
		"[2001:db8::1]":     "2001:db8::1",
		"198.51.100.7:1234": "198.51.100.7",
	}
	for remote, want := range cases {
		if got := remoteIP(&http.Request{RemoteAddr: remote}); got != want {
			t.Errorf("remoteIP(%q) = %q, want %q", remote, got, want)
		}
	}
}

// ---------------------------------------------------------------------------
// config.go
// ---------------------------------------------------------------------------

func TestScopesList(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want []string
	}{
		{"defaults when empty", Config{}, []string{"openid", "profile", "email"}},
		{"openid is prepended", Config{Scopes: "email profile"}, []string{"openid", "email", "profile"}},
		{"openid already present", Config{Scopes: "profile openid email"}, []string{"profile", "openid", "email"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.cfg.ScopesList()
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Fatalf("ScopesList = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLoadConfigEnvOverridesClientID(t *testing.T) {
	t.Setenv(EnvOIDCClientID, "env-client")
	t.Setenv(EnvOIDCIssuer, "")
	cfg := LoadConfig(coverSettings(t, map[string]any{
		"clientID":  "store-client",
		"issuerURL": "https://store.example",
	}))
	if cfg.ClientID != "env-client" {
		t.Fatalf("ClientID = %q, want the environment override", cfg.ClientID)
	}
	if cfg.IssuerURL != "https://store.example" {
		t.Fatalf("IssuerURL = %q, want the stored value", cfg.IssuerURL)
	}
}

func TestEnvAdminPasswordFile(t *testing.T) {
	t.Setenv(EnvAdminPassword, "")
	dir := t.TempDir()

	t.Setenv(EnvAdminPasswordFile, filepath.Join(dir, "missing"))
	if got := envAdminPassword(); got != "" {
		t.Fatalf("envAdminPassword with a missing file = %q, want empty", got)
	}

	path := filepath.Join(dir, "admin-password")
	if err := os.WriteFile(path, []byte("secret\r\n"), 0o600); err != nil {
		t.Fatalf("write password file: %v", err)
	}
	t.Setenv(EnvAdminPasswordFile, path)
	if got := envAdminPassword(); got != "secret" {
		t.Fatalf("envAdminPassword = %q, want the CRLF-trimmed secret", got)
	}
}

// ---------------------------------------------------------------------------
// password.go
// ---------------------------------------------------------------------------

func TestPasswordResidualArms(t *testing.T) {
	if err := ValidatePassword(strings.Repeat(" ", MinPasswordLength)); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("ValidatePassword(whitespace) = %v, want ErrWeakPassword", err)
	}
	if _, err := HashPassword("short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("HashPassword(short) = %v, want ErrWeakPassword", err)
	}
}
