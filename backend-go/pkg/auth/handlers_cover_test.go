package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// ---------------------------------------------------------------------------
// Local helpers for the handlers.go coverage cases
// ---------------------------------------------------------------------------

// coverSettings builds a settings adapter with the auth page saved as values.
func coverSettings(t *testing.T, values map[string]any) *settingsframework.StoreAdapter {
	t.Helper()
	mem := settingsframework.NewMemoryStore()
	if values != nil {
		if err := mem.Save(SettingsPageID, values); err != nil {
			t.Fatalf("save settings: %v", err)
		}
	}
	return settingsframework.NewStoreAdapter(mem)
}

// createFailSessions wraps a SessionStore and fails every CreateSession.
type createFailSessions struct {
	SessionStore
	err error
}

func (s createFailSessions) CreateSession(context.Context, Session) error { return s.err }

// withCreateSessionError makes the API's session store fail on create.
func withCreateSessionError(err error) func(*Options) {
	return func(o *Options) { o.Sessions = createFailSessions{SessionStore: o.Sessions, err: err} }
}

// newOIDCCoverEnv is a cover env with OIDC pointed at issuer.
func newOIDCCoverEnv(t *testing.T, issuer string, tune ...func(*Options)) *coverEnv {
	t.Helper()
	t.Setenv(EnvOIDCClientSecret, "")
	opts := append([]func(*Options){func(o *Options) {
		o.Settings = coverSettings(t, map[string]any{
			"oidcEnabled": true,
			"issuerURL":   issuer,
			"clientID":    "cover-client",
		})
	}}, tune...)
	return newCoverEnv(t, opts...)
}

// runHandler executes one request against a handler directly.
func runHandler(t *testing.T, h http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// jsonPost builds a POST request with a JSON body; remote overrides RemoteAddr.
func jsonPost(t *testing.T, target, body, remote string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if remote != "" {
		req.RemoteAddr = remote
	}
	return req
}

// apiError decodes the JSON error envelope and returns its message.
func apiError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %v (%q)", err, rec.Body.String())
	}
	if body.Success || body.Error == "" {
		t.Fatalf("not an error envelope: %q", rec.Body.String())
	}
	return body.Error
}

// authErrorRedirect extracts the authError query value from an error redirect.
func authErrorRedirect(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (%q)", rec.Code, rec.Body.String())
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	msg := u.Query().Get("authError")
	if msg == "" {
		t.Fatalf("redirect %q has no authError", rec.Header().Get("Location"))
	}
	return msg
}

// seedPendingState stores a pending OIDC login and returns its state.
func seedPendingState(t *testing.T, env *coverEnv, p pendingAuth) string {
	t.Helper()
	state, err := randomToken(16)
	if err != nil {
		t.Fatalf("randomToken: %v", err)
	}
	if !env.api.putState(state, p) {
		t.Fatal("putState refused a pending login")
	}
	return state
}

// callback runs handleOIDCCallback for a query.
func callback(t *testing.T, env *coverEnv, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?"+query.Encode(), nil)
	return runHandler(t, env.api.handleOIDCCallback, req)
}

// seedProviderCode registers a one-time authorization code with the fake OIDC
// provider so a hand-built callback completes the token exchange.
func seedProviderCode(provider *fakeOIDC, code, verifier, redirect, nonce string) {
	sum := sha256.Sum256([]byte(verifier))
	provider.mu.Lock()
	defer provider.mu.Unlock()
	provider.codes[code] = url.Values{
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"redirect_uri":   {redirect},
		"nonce":          {nonce},
	}
}

// newStubTokenIssuer serves a minimal discovery document and a token endpoint
// returning token, for responses the full fake provider cannot produce.
func newStubTokenIssuer(t *testing.T, token map[string]any) string {
	t.Helper()
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                 srv.URL,
			"authorization_endpoint": srv.URL + "/authorize",
			"token_endpoint":         srv.URL + "/token",
			"jwks_uri":               srv.URL + "/jwks",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, token)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// TestHandlerMethodNotAllowed covers the 405 arm of every auth handler.
func TestHandlerMethodNotAllowed(t *testing.T) {
	env := newCoverEnv(t)
	cases := []struct {
		name    string
		method  string
		handler http.HandlerFunc
	}{
		{"config", http.MethodPost, env.api.handleConfig},
		{"session", http.MethodPost, env.api.handleSession},
		{"local login", http.MethodGet, env.api.handleLocalLogin},
		{"local bootstrap", http.MethodGet, env.api.handleLocalBootstrap},
		{"logout", http.MethodGet, env.api.handleLogout},
		{"oidc login", http.MethodPost, env.api.handleOIDCLogin},
		{"oidc callback", http.MethodPost, env.api.handleOIDCCallback},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := runHandler(t, tc.handler, httptest.NewRequest(tc.method, "/", nil))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want 405", rec.Code)
			}
			if msg := apiError(t, rec); msg != "method not allowed" {
				t.Fatalf("error = %q", msg)
			}
		})
	}
}

func TestHandleLocalLoginErrorPaths(t *testing.T) {
	const target = "/api/auth/local/login"

	t.Run("malformed body", func(t *testing.T) {
		env := newCoverEnv(t)
		rec := runHandler(t, env.api.handleLocalLogin, jsonPost(t, target, "{", ""))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if msg := apiError(t, rec); msg != "invalid request body" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("missing credentials", func(t *testing.T) {
		env := newCoverEnv(t)
		rec := runHandler(t, env.api.handleLocalLogin, jsonPost(t, target, `{"username":"alice"}`, ""))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if msg := apiError(t, rec); msg != "username and password are required" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("local login disabled", func(t *testing.T) {
		env := newCoverEnv(t, func(o *Options) {
			o.Settings = coverSettings(t, map[string]any{"localLoginEnabled": false})
		})
		rec := runHandler(t, env.api.handleLocalLogin, jsonPost(t, target, `{"username":"alice","password":"pw-alice"}`, ""))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if msg := apiError(t, rec); msg != "local login is disabled" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("user lookup failure", func(t *testing.T) {
		env := newCoverEnv(t)
		env.store.getErr = errors.New("lookup boom")
		rec := runHandler(t, env.api.handleLocalLogin, jsonPost(t, target, `{"username":"alice","password":"pw-alice"}`, ""))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if msg := apiError(t, rec); msg != "login failed" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("session creation failure", func(t *testing.T) {
		env := newCoverEnv(t, withCreateSessionError(errors.New("session boom")))
		seedUser(t, env.mem, "alice", RoleOperator)
		rec := runHandler(t, env.api.handleLocalLogin, jsonPost(t, target, `{"username":"alice","password":"pw-alice"}`, ""))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if msg := apiError(t, rec); msg != "login failed" {
			t.Fatalf("error = %q", msg)
		}
	})
}

func TestHandleLocalBootstrapErrorPaths(t *testing.T) {
	const (
		target       = "/api/auth/local/bootstrap"
		loopback     = "127.0.0.1:5555"
		goodPassword = "a-long-enough-password"
	)

	t.Run("malformed body", func(t *testing.T) {
		env := newCoverEnv(t)
		rec := runHandler(t, env.api.handleLocalBootstrap, jsonPost(t, target, "{", loopback))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if msg := apiError(t, rec); msg != "invalid request body" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("empty username defaults to admin", func(t *testing.T) {
		env := newCoverEnv(t)
		rec := runHandler(t, env.api.handleLocalBootstrap, jsonPost(t, target, `{"password":"`+goodPassword+`"}`, loopback))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (%s)", rec.Code, rec.Body.String())
		}
		if _, ok, _ := env.mem.GetUser(t.Context(), "admin"); !ok {
			t.Fatal("default admin user was not created")
		}
	})
	t.Run("invalid username", func(t *testing.T) {
		env := newCoverEnv(t)
		rec := runHandler(t, env.api.handleLocalBootstrap, jsonPost(t, target, `{"username":"A","password":"`+goodPassword+`"}`, loopback))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if msg := apiError(t, rec); !strings.Contains(msg, "username must be") {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("hash failure", func(t *testing.T) {
		env := newCoverEnv(t, func(o *Options) {
			o.HashPassword = func(string) (string, error) { return "", errors.New("hash boom") }
		})
		rec := runHandler(t, env.api.handleLocalBootstrap, jsonPost(t, target, `{"username":"owner","password":"`+goodPassword+`"}`, loopback))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if msg := apiError(t, rec); msg != "could not create the account" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("user upsert failure", func(t *testing.T) {
		env := newCoverEnv(t)
		env.store.upsertErr = errors.New("upsert boom")
		rec := runHandler(t, env.api.handleLocalBootstrap, jsonPost(t, target, `{"username":"owner","password":"`+goodPassword+`"}`, loopback))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if msg := apiError(t, rec); msg != "could not create the account" {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("session creation failure", func(t *testing.T) {
		env := newCoverEnv(t, withCreateSessionError(errors.New("session boom")))
		rec := runHandler(t, env.api.handleLocalBootstrap, jsonPost(t, target, `{"username":"owner","password":"`+goodPassword+`"}`, loopback))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if msg := apiError(t, rec); msg != "account created; log in again" {
			t.Fatalf("error = %q", msg)
		}
	})
}

func TestHandleOIDCLoginErrorPaths(t *testing.T) {
	target := "/api/auth/oidc/login"

	t.Run("too many pending states", func(t *testing.T) {
		provider := newFakeOIDC(t, "cover-client", "")
		env := newOIDCCoverEnv(t, provider.issuer())
		for i := 0; i < maxPendingStates; i++ {
			if !env.api.putState(strconv.Itoa(i), pendingAuth{ExpiresAt: env.api.now().Add(time.Hour)}) {
				t.Fatalf("putState %d refused", i)
			}
		}
		rec := runHandler(t, env.api.handleOIDCLogin, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		if msg := apiError(t, rec); !strings.Contains(msg, "too many pending logins") {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("client secret resolution failure", func(t *testing.T) {
		provider := newFakeOIDC(t, "cover-client", "")
		env := newOIDCCoverEnv(t, provider.issuer(), func(o *Options) {
			o.ResolveSecret = func(context.Context, string) (string, error) { return "", errors.New("vault sealed") }
			o.Settings = coverSettings(t, map[string]any{
				"oidcEnabled":          true,
				"issuerURL":            provider.issuer(),
				"clientID":             "cover-client",
				"clientSecretVaultVar": "oidc/client-secret",
			})
		})
		rec := runHandler(t, env.api.handleOIDCLogin, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		msg := apiError(t, rec)
		if !strings.Contains(msg, "oidc/client-secret") || !strings.Contains(msg, "vault sealed") {
			t.Fatalf("error = %q", msg)
		}
	})
	t.Run("discovery failure", func(t *testing.T) {
		dead := httptest.NewServer(http.NotFoundHandler())
		issuer := dead.URL
		dead.Close()
		env := newOIDCCoverEnv(t, issuer)
		rec := runHandler(t, env.api.handleOIDCLogin, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		if msg := apiError(t, rec); msg != "identity provider discovery failed" {
			t.Fatalf("error = %q", msg)
		}
	})
}

func TestHandleOIDCCallbackErrorPaths(t *testing.T) {
	valid := func(env *coverEnv) pendingAuth {
		return pendingAuth{ExpiresAt: env.api.now().Add(time.Minute)}
	}

	t.Run("provider error", func(t *testing.T) {
		env := newCoverEnv(t)
		query := url.Values{"error": {"access_denied"}, "error_description": {"user said no"}}
		rec := callback(t, env, query)
		if msg := authErrorRedirect(t, rec); msg != "identity provider returned access_denied: user said no" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("expired pending state", func(t *testing.T) {
		env := newCoverEnv(t)
		state := seedPendingState(t, env, pendingAuth{ExpiresAt: env.api.now().Add(-time.Second)})
		rec := callback(t, env, url.Values{"state": {state}, "code": {"x"}})
		if msg := authErrorRedirect(t, rec); msg != "login state expired; try again" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("missing code", func(t *testing.T) {
		env := newCoverEnv(t)
		state := seedPendingState(t, env, valid(env))
		rec := callback(t, env, url.Values{"state": {state}})
		if msg := authErrorRedirect(t, rec); msg != "identity provider returned no authorization code" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("oidc no longer configured", func(t *testing.T) {
		env := newCoverEnv(t)
		state := seedPendingState(t, env, valid(env))
		rec := callback(t, env, url.Values{"state": {state}, "code": {"x"}})
		if msg := authErrorRedirect(t, rec); msg != "OIDC login is no longer configured" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("client secret resolution failure", func(t *testing.T) {
		provider := newFakeOIDC(t, "cover-client", "")
		env := newOIDCCoverEnv(t, provider.issuer(), func(o *Options) {
			o.ResolveSecret = func(context.Context, string) (string, error) { return "", errors.New("vault sealed") }
			o.Settings = coverSettings(t, map[string]any{
				"oidcEnabled":          true,
				"issuerURL":            provider.issuer(),
				"clientID":             "cover-client",
				"clientSecretVaultVar": "oidc/client-secret",
			})
		})
		state := seedPendingState(t, env, valid(env))
		rec := callback(t, env, url.Values{"state": {state}, "code": {"x"}})
		msg := authErrorRedirect(t, rec)
		if !strings.Contains(msg, "oidc/client-secret") || !strings.Contains(msg, "vault sealed") {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("token exchange failure", func(t *testing.T) {
		provider := newFakeOIDC(t, "cover-client", "")
		env := newOIDCCoverEnv(t, provider.issuer())
		state := seedPendingState(t, env, valid(env))
		rec := callback(t, env, url.Values{"state": {state}, "code": {"unknown-code"}})
		if msg := authErrorRedirect(t, rec); msg != "token exchange with the identity provider failed" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("token response without id token", func(t *testing.T) {
		issuer := newStubTokenIssuer(t, map[string]any{"access_token": "a", "token_type": "Bearer"})
		env := newOIDCCoverEnv(t, issuer)
		state := seedPendingState(t, env, valid(env))
		rec := callback(t, env, url.Values{"state": {state}, "code": {"x"}})
		if msg := authErrorRedirect(t, rec); msg != "identity provider returned no ID token" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("id token verification failure", func(t *testing.T) {
		provider := newFakeOIDC(t, "cover-client", "")
		provider.setRawTokenOverride("not-a-jwt")
		env := newOIDCCoverEnv(t, provider.issuer())
		const redirect = "http://app.test/api/auth/oidc/callback"
		seedProviderCode(provider, "cover-code", "cover-verifier", redirect, "cover-nonce")
		state := seedPendingState(t, env, pendingAuth{
			Nonce: "cover-nonce", Verifier: "cover-verifier", RedirectURL: redirect,
			ExpiresAt: env.api.now().Add(time.Minute),
		})
		rec := callback(t, env, url.Values{"state": {state}, "code": {"cover-code"}})
		if msg := authErrorRedirect(t, rec); msg != "ID token validation failed" {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("session creation failure", func(t *testing.T) {
		provider := newFakeOIDC(t, "cover-client", "")
		env := newOIDCCoverEnv(t, provider.issuer(), withCreateSessionError(errors.New("session boom")))
		const redirect = "http://app.test/api/auth/oidc/callback"
		seedProviderCode(provider, "cover-code", "cover-verifier", redirect, "cover-nonce")
		state := seedPendingState(t, env, pendingAuth{
			Nonce: "cover-nonce", Verifier: "cover-verifier", RedirectURL: redirect,
			ExpiresAt: env.api.now().Add(time.Minute),
		})
		rec := callback(t, env, url.Values{"state": {state}, "code": {"cover-code"}})
		if msg := authErrorRedirect(t, rec); msg != "could not create a session" {
			t.Fatalf("message = %q", msg)
		}
	})
}

func TestSanitizeProviderError(t *testing.T) {
	cases := []struct {
		name, code, desc, want string
	}{
		{"code only", "access_denied", "", "access_denied"},
		{"code and description", "invalid_request", "bad scope", "invalid_request: bad scope"},
		{"control characters removed", "bad\x00code", "line\nbreak\x1f and \x7f", "badcode: linebreak and "},
		{"truncated to 200 bytes", "e", strings.Repeat("x", 250), "e: " + strings.Repeat("x", 197)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeProviderError(tc.code, tc.desc); got != tc.want {
				t.Fatalf("sanitizeProviderError(%q, %q) = %q, want %q", tc.code, tc.desc, got, tc.want)
			}
		})
	}
}

func TestPutStateDropsExpiredAndCapsPending(t *testing.T) {
	t.Run("expired entry is dropped", func(t *testing.T) {
		env := newCoverEnv(t)
		env.api.putState("stale", pendingAuth{ExpiresAt: env.api.now().Add(-time.Minute)})
		if !env.api.putState("fresh", pendingAuth{ExpiresAt: env.api.now().Add(time.Minute)}) {
			t.Fatal("putState refused a state below the cap")
		}
		if _, ok := env.api.takeState("stale"); ok {
			t.Fatal("expired state survived the next putState")
		}
	})
	t.Run("full table refuses", func(t *testing.T) {
		env := newCoverEnv(t)
		for i := 0; i < maxPendingStates; i++ {
			if !env.api.putState(strconv.Itoa(i), pendingAuth{ExpiresAt: env.api.now().Add(time.Hour)}) {
				t.Fatalf("putState %d refused", i)
			}
		}
		if env.api.putState("overflow", pendingAuth{ExpiresAt: env.api.now().Add(time.Hour)}) {
			t.Fatal("putState accepted a state beyond maxPendingStates")
		}
	})
}

func TestRetrySeconds(t *testing.T) {
	cases := map[time.Duration]string{
		0:                       "1",
		100 * time.Millisecond:  "1",
		1500 * time.Millisecond: "2",
		90 * time.Second:        "90",
	}
	for d, want := range cases {
		if got := retrySeconds(d); got != want {
			t.Errorf("retrySeconds(%v) = %q, want %q", d, got, want)
		}
	}
}
