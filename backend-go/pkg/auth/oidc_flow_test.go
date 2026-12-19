package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// ---------------------------------------------------------------------------
// Fake OIDC provider (offline, real signatures)
// ---------------------------------------------------------------------------

type fakeOIDC struct {
	t            *testing.T
	srv          *httptest.Server
	key          *rsa.PrivateKey
	otherKey     *rsa.PrivateKey
	kid          string
	clientID     string
	clientSecret string

	mu         sync.Mutex
	authParams url.Values
	codes      map[string]url.Values
	// claimOverrides mutates the ID token for negative tests.
	claimOverrides map[string]any
	// signWith replaces the signing key while keeping the published kid.
	signWith *rsa.PrivateKey
	// rawTokenOverride, when set, is returned as the id_token verbatim
	// (used to exercise malformed/unsigned tokens).
	rawTokenOverride string
}

func newFakeOIDC(t *testing.T, clientID, clientSecret string) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate second RSA key: %v", err)
	}
	f := &fakeOIDC{
		t:            t,
		key:          key,
		otherKey:     other,
		kid:          "test-key-1",
		clientID:     clientID,
		clientSecret: clientSecret,
		codes:        make(map[string]url.Values),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", f.handleDiscovery)
	mux.HandleFunc("/authorize", f.handleAuthorize)
	mux.HandleFunc("/token", f.handleToken)
	mux.HandleFunc("/jwks", f.handleJWKS)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOIDC) issuer() string { return f.srv.URL }

func (f *fakeOIDC) setClaims(overrides map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimOverrides = overrides
}

func (f *fakeOIDC) setSigningKey(key *rsa.PrivateKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signWith = key
}

func (f *fakeOIDC) setRawTokenOverride(raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rawTokenOverride = raw
}

func (f *fakeOIDC) lastAuthParams() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.authParams
}

func (f *fakeOIDC) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                f.srv.URL,
		"authorization_endpoint":                f.srv.URL + "/authorize",
		"token_endpoint":                        f.srv.URL + "/token",
		"jwks_uri":                              f.srv.URL + "/jwks",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"scopes_supported":                      []string{"openid", "profile", "email"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
	})
}

func (f *fakeOIDC) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != f.clientID {
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	if q.Get("response_type") != "code" {
		http.Error(w, "unsupported response type", http.StatusBadRequest)
		return
	}
	if !strings.Contains(q.Get("scope"), "openid") {
		http.Error(w, "openid scope required", http.StatusBadRequest)
		return
	}
	if q.Get("state") == "" || q.Get("nonce") == "" {
		http.Error(w, "state and nonce required", http.StatusBadRequest)
		return
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		http.Error(w, "PKCE S256 required", http.StatusBadRequest)
		return
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" {
		http.Error(w, "redirect_uri required", http.StatusBadRequest)
		return
	}

	code := fmt.Sprintf("code-%d", time.Now().UnixNano())
	f.mu.Lock()
	f.authParams = q
	f.codes[code] = q
	f.mu.Unlock()

	u, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "bad redirect", http.StatusBadRequest)
		return
	}
	rq := u.Query()
	rq.Set("code", code)
	rq.Set("state", q.Get("state"))
	u.RawQuery = rq.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (f *fakeOIDC) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	clientID, clientSecret := r.Form.Get("client_id"), r.Form.Get("client_secret")
	if user, pass, ok := r.BasicAuth(); ok {
		clientID, clientSecret = user, pass
	}
	if clientID != f.clientID || clientSecret != f.clientSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}
	if r.Form.Get("grant_type") != "authorization_code" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	code := r.Form.Get("code")

	f.mu.Lock()
	params, ok := f.codes[code]
	delete(f.codes, code) // one-time use
	signWith := f.signWith
	overrides := f.claimOverrides
	rawOverride := f.rawTokenOverride
	f.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
		return
	}

	// PKCE: SHA-256(verifier) must equal the stored challenge.
	sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != params.Get("code_challenge") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "PKCE verification failed"})
		return
	}
	if r.Form.Get("redirect_uri") != params.Get("redirect_uri") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "redirect_uri mismatch"})
		return
	}

	now := time.Now()
	claims := map[string]any{
		"iss":                f.srv.URL,
		"sub":                "subject-123",
		"aud":                f.clientID,
		"exp":                now.Add(time.Hour).Unix(),
		"iat":                now.Unix(),
		"nonce":              params.Get("nonce"),
		"preferred_username": "alice",
		"email":              "alice@example.com",
		"name":               "Alice Example",
		"groups":             []string{"atc-operators"},
	}
	for k, v := range overrides {
		claims[k] = v
	}
	if signWith == nil {
		signWith = f.key
	}
	raw := rawOverride
	if raw == "" {
		raw = signRS256(f.t, signWith, f.kid, claims)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": "access-token-value",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     raw,
	})
}

func (f *fakeOIDC) handleJWKS(w http.ResponseWriter, r *http.Request) {
	pub := f.key.Public().(*rsa.PublicKey)
	writeJSON(w, http.StatusOK, map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": f.kid,
			"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}},
	})
}

func signRS256(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid}
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// ---------------------------------------------------------------------------
// Test harness for the login flow
// ---------------------------------------------------------------------------

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type authTestEnv struct {
	api      *API
	settings *settingsframework.MemoryStore
	server   *httptest.Server
	client   *http.Client
	clock    *testClock
	provider *fakeOIDC
}

const testClientID = "atc-test-client"
const testClientSecret = "atc-test-secret"

func newAuthTestEnv(t *testing.T) *authTestEnv {
	t.Helper()
	provider := newFakeOIDC(t, testClientID, testClientSecret)
	t.Setenv(EnvOIDCClientSecret, testClientSecret)
	t.Setenv(EnvAuthDisabled, "")
	t.Setenv(EnvAdminPassword, "")

	mem := settingsframework.NewMemoryStore()
	mustSave := func(values map[string]any) {
		if err := mem.Save(SettingsPageID, values); err != nil {
			t.Fatalf("save settings: %v", err)
		}
	}
	mustSave(map[string]any{
		"oidcEnabled":       true,
		"issuerURL":         provider.issuer(),
		"clientID":          testClientID,
		"roleClaim":         "groups",
		"adminGroups":       "atc-admins",
		"operatorGroups":    "atc-operators",
		"viewerGroups":      "atc-viewers",
		"defaultRole":       "viewer",
		"localLoginEnabled": true,
		"sessionTTLHours":   12,
	})

	clock := &testClock{now: time.Unix(1_800_000_000, 0)}
	api, err := New(Options{
		Settings: settingsframework.NewStoreAdapter(mem),
		Now:      clock.Now,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	mux := http.NewServeMux()
	api.Register(mux)
	mux.HandleFunc("/api/protected", func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFromContext(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"username": p.Username, "role": p.Role})
	})
	mux.HandleFunc("/api/settings/pages/x", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	srv := httptest.NewServer(api.Middleware(mux))
	t.Cleanup(srv.Close)

	return &authTestEnv{
		api:      api,
		settings: mem,
		server:   srv,
		clock:    clock,
		provider: provider,
		client: &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

func (e *authTestEnv) get(t *testing.T, target string, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	u := target
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		u = e.server.URL + target
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return resp
}

func (e *authTestEnv) do(t *testing.T, method, path string, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, e.server.URL+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// login walks the real authorization-code dance and returns the session
// cookie (nil when the callback rejected the login).
func (e *authTestEnv) login(t *testing.T) *http.Cookie {
	t.Helper()
	start := e.get(t, "/api/auth/oidc/login")
	if start.StatusCode != http.StatusFound {
		t.Fatalf("login start status = %d, want 302", start.StatusCode)
	}
	authorizeURL := start.Header.Get("Location")
	if !strings.HasPrefix(authorizeURL, e.provider.srv.URL) {
		t.Fatalf("authorize URL %q does not point at the fake provider", authorizeURL)
	}

	authorize := e.get(t, authorizeURL)
	if authorize.StatusCode != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", authorize.StatusCode)
	}
	callbackURL := authorize.Header.Get("Location")
	if !strings.Contains(callbackURL, "/api/auth/oidc/callback") {
		t.Fatalf("callback URL = %q", callbackURL)
	}

	callback := e.get(t, callbackURL)
	if callback.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", callback.StatusCode)
	}
	if loc := callback.Header.Get("Location"); strings.Contains(loc, "authError=") {
		t.Fatalf("callback reported an error redirect: %s", loc)
	}
	for _, c := range callback.Cookies() {
		if c.Name == SessionCookieName && c.Value != "" {
			return c
		}
	}
	return nil
}

func (e *authTestEnv) loginExpectError(t *testing.T) string {
	t.Helper()
	start := e.get(t, "/api/auth/oidc/login")
	if start.StatusCode != http.StatusFound {
		t.Fatalf("login start status = %d", start.StatusCode)
	}
	authorize := e.get(t, start.Header.Get("Location"))
	if authorize.StatusCode != http.StatusFound {
		t.Fatalf("authorize status = %d", authorize.StatusCode)
	}
	callback := e.get(t, authorize.Header.Get("Location"))
	if callback.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d", callback.StatusCode)
	}
	for _, c := range callback.Cookies() {
		if c.Name == SessionCookieName && c.Value != "" {
			t.Fatalf("rejected login still set a session cookie")
		}
	}
	loc := callback.Header.Get("Location")
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("parse redirect %q: %v", loc, err)
	}
	if msg := u.Query().Get("authError"); msg != "" {
		return msg
	}
	t.Fatalf("expected an authError redirect, got %q", loc)
	return ""
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestOIDCLoginFlow(t *testing.T) {
	env := newAuthTestEnv(t)

	paramsBefore := env.provider.lastAuthParams()
	if paramsBefore != nil {
		t.Fatal("authorize must not be called before login starts")
	}

	cookie := env.login(t)
	if cookie == nil {
		t.Fatal("successful login returned no session cookie")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie flags are wrong: httponly=%v samesite=%v", cookie.HttpOnly, cookie.SameSite)
	}

	params := env.provider.lastAuthParams()
	if params.Get("nonce") == "" || params.Get("state") == "" || params.Get("code_challenge") == "" {
		t.Fatalf("authorization request is missing state/nonce/PKCE: %v", params)
	}

	session := env.get(t, "/api/auth/session", cookie)
	var body SessionResponse
	if err := json.NewDecoder(session.Body).Decode(&body); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if !body.Authenticated || body.User == nil {
		t.Fatalf("session not authenticated: %+v", body)
	}
	if body.User.Username != "alice" || body.User.Role != RoleOperator || body.User.Method != string(MethodOIDC) {
		t.Fatalf("unexpected session user: %+v", body.User)
	}

	protected := env.get(t, "/api/protected", cookie)
	if protected.StatusCode != http.StatusOK {
		t.Fatalf("protected GET = %d, want 200", protected.StatusCode)
	}

	// Operator may mutate ordinary routes but not admin-only settings.
	if got := env.do(t, http.MethodPost, "/api/protected", cookie).StatusCode; got != http.StatusOK && got != http.StatusMethodNotAllowed {
		t.Fatalf("operator POST = %d", got)
	}
	if got := env.get(t, "/api/settings/pages/x", cookie).StatusCode; got != http.StatusForbidden {
		t.Fatalf("operator settings access = %d, want 403", got)
	}

	// Logout invalidates the server-side session.
	if got := env.do(t, http.MethodPost, "/api/auth/logout", cookie).StatusCode; got != http.StatusOK {
		t.Fatalf("logout = %d", got)
	}
	if got := env.get(t, "/api/protected", cookie).StatusCode; got != http.StatusUnauthorized {
		t.Fatalf("protected GET after logout = %d, want 401", got)
	}
}

func TestOIDCLoginMapsAdminRole(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setClaims(map[string]any{"groups": []string{"atc-admins"}})
	cookie := env.login(t)
	if cookie == nil {
		t.Fatal("admin login failed")
	}
	if got := env.get(t, "/api/settings/pages/x", cookie).StatusCode; got != http.StatusOK {
		t.Fatalf("admin settings access = %d, want 200", got)
	}
}

func TestOIDCLoginDefaultRoleWhenNoGroupMatches(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setClaims(map[string]any{"groups": []string{"unrelated"}})
	cookie := env.login(t)
	if cookie == nil {
		t.Fatal("login failed")
	}
	resp := env.get(t, "/api/protected", cookie)
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body["role"] != string(RoleViewer) {
		t.Fatalf("role = %v, want viewer", body["role"])
	}
	// Viewer is read-only on mutations.
	if got := env.do(t, http.MethodPost, "/api/protected", cookie).StatusCode; got != http.StatusForbidden {
		t.Fatalf("viewer POST = %d, want 403", got)
	}
}

func TestOIDCLoginRejectsExpiredToken(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setClaims(map[string]any{"exp": time.Now().Add(-10 * time.Minute).Unix()})
	msg := env.loginExpectError(t)
	if !strings.Contains(strings.ToLower(msg), "token") {
		t.Fatalf("unexpected error message: %q", msg)
	}
}

func TestOIDCLoginRejectsWrongAudience(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setClaims(map[string]any{"aud": "some-other-client"})
	env.loginExpectError(t)
}

func TestOIDCLoginRejectsWrongIssuer(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setClaims(map[string]any{"iss": "https://evil.example"})
	env.loginExpectError(t)
}

func TestOIDCLoginRejectsBadSignature(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setSigningKey(env.provider.otherKey)
	env.loginExpectError(t)
}

func TestOIDCLoginRejectsNonceMismatch(t *testing.T) {
	env := newAuthTestEnv(t)
	env.provider.setClaims(map[string]any{"nonce": "not-the-nonce"})
	msg := env.loginExpectError(t)
	if !strings.Contains(strings.ToLower(msg), "token") {
		t.Fatalf("unexpected error message: %q", msg)
	}
}

func TestOIDCLoginRejectsReplayedState(t *testing.T) {
	env := newAuthTestEnv(t)
	start := env.get(t, "/api/auth/oidc/login")
	authorize := env.get(t, strings.TrimPrefix(start.Header.Get("Location"), env.server.URL))
	callbackURL := authorize.Header.Get("Location")

	first := env.get(t, callbackURL)
	if first.StatusCode != http.StatusFound || strings.Contains(first.Header.Get("Location"), "authError=") {
		t.Fatalf("first callback failed: %d %s", first.StatusCode, first.Header.Get("Location"))
	}
	second := env.get(t, callbackURL)
	if !strings.Contains(second.Header.Get("Location"), "authError=") {
		t.Fatalf("replayed state was accepted: %q", second.Header.Get("Location"))
	}
}

func TestOIDCLoginRejectsExpiredState(t *testing.T) {
	env := newAuthTestEnv(t)
	start := env.get(t, "/api/auth/oidc/login")
	authorize := env.get(t, strings.TrimPrefix(start.Header.Get("Location"), env.server.URL))
	callbackURL := authorize.Header.Get("Location")

	env.clock.Advance(oidcStateTTL + time.Minute)
	callback := env.get(t, callbackURL)
	if !strings.Contains(callback.Header.Get("Location"), "authError=") {
		t.Fatalf("expired state was accepted: %q", callback.Header.Get("Location"))
	}
}

func TestOIDCLoginRejectsForgedState(t *testing.T) {
	env := newAuthTestEnv(t)
	resp := env.get(t, "/api/auth/oidc/callback?state=forged&code=whatever")
	if !strings.Contains(resp.Header.Get("Location"), "authError=") {
		t.Fatalf("forged state was accepted: %q", resp.Header.Get("Location"))
	}
}

func TestOIDCLoginRejectsUnsignedToken(t *testing.T) {
	env := newAuthTestEnv(t)
	// A hand-built "alg: none" token: header.payload. (empty signature)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"attacker","aud":"` + testClientID + `"}`))
	env.provider.setRawTokenOverride(header + "." + payload + ".")
	env.loginExpectError(t)
}

func TestOIDCLoginRequiresConfiguration(t *testing.T) {
	mem := settingsframework.NewMemoryStore()
	api, err := New(Options{Settings: settingsframework.NewStoreAdapter(mem)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/login", nil)
	rec := httptest.NewRecorder()
	api.Middleware(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestOIDCLoginRejectsOpenRedirect(t *testing.T) {
	env := newAuthTestEnv(t)
	start := env.get(t, "/api/auth/oidc/login?redirect="+url.QueryEscape("https://evil.example/steal"))
	authorize := env.get(t, strings.TrimPrefix(start.Header.Get("Location"), env.server.URL))
	callback := env.get(t, authorize.Header.Get("Location"))
	if loc := callback.Header.Get("Location"); loc != "/" {
		t.Fatalf("returnTo = %q, want / (open redirect blocked)", loc)
	}
}

func TestOIDCLoginHonoursSafeReturnTo(t *testing.T) {
	env := newAuthTestEnv(t)
	start := env.get(t, "/api/auth/oidc/login?redirect="+url.QueryEscape("/datacenter/settings"))
	authorize := env.get(t, strings.TrimPrefix(start.Header.Get("Location"), env.server.URL))
	callback := env.get(t, authorize.Header.Get("Location"))
	if loc := callback.Header.Get("Location"); loc != "/datacenter/settings" {
		t.Fatalf("returnTo = %q", loc)
	}
}
