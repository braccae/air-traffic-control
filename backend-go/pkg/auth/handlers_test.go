package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// newLocalServer starts the API behind its middleware with memory stores.
func newLocalServer(t *testing.T) (*API, *MemoryStore, *httptest.Server, *http.Client) {
	t.Helper()
	api, store := newLocalTestAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(api.Middleware(mux))
	t.Cleanup(srv.Close)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	return api, store, srv, client
}

func postJSON(t *testing.T, client *http.Client, url string, body any, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func sessionCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestLocalLogin(t *testing.T) {
	_, store, srv, client := newLocalServer(t)
	seedUser(t, store, "alice", RoleOperator)

	// Unknown user and wrong password are indistinguishable.
	for _, body := range []map[string]string{
		{"username": "nobody", "password": "whatever-password"},
		{"username": "alice", "password": "wrong-password"},
	} {
		resp := postJSON(t, client, srv.URL+"/api/auth/local/login", body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("login %v = %d, want 401", body["username"], resp.StatusCode)
		}
		resp.Body.Close()
	}

	resp := postJSON(t, client, srv.URL+"/api/auth/local/login", map[string]string{
		"username": "Alice", "password": "pw-alice",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid login = %d", resp.StatusCode)
	}
	cookie := sessionCookie(resp)
	if cookie == nil {
		t.Fatal("login returned no session cookie")
	}
	if !cookie.HttpOnly {
		t.Fatal("session cookie must be HttpOnly")
	}

	// The cookie authenticates subsequent reads.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/auth/session", nil)
	req.AddCookie(cookie)
	got, err := client.Do(req)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	defer got.Body.Close()
	var body SessionResponse
	if err := json.NewDecoder(got.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Authenticated || body.User == nil || body.User.Username != "alice" || body.User.Role != RoleOperator {
		t.Fatalf("unexpected session: %+v", body)
	}
	if body.OIDCEnabled {
		t.Fatal("OIDC must not be reported enabled without configuration")
	}

	// Logout revokes it.
	logout := postJSON(t, client, srv.URL+"/api/auth/logout", map[string]string{}, cookie)
	logout.Body.Close()
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/api/auth/session", nil)
	req.AddCookie(cookie)
	got, _ = client.Do(req)
	var after SessionResponse
	_ = json.NewDecoder(got.Body).Decode(&after)
	got.Body.Close()
	if after.Authenticated {
		t.Fatal("session still authenticated after logout")
	}
}

func TestLocalLoginRateLimit(t *testing.T) {
	_, store, srv, client := newLocalServer(t)
	seedUser(t, store, "alice", RoleOperator)

	for i := 0; i < 8; i++ {
		resp := postJSON(t, client, srv.URL+"/api/auth/local/login", map[string]string{
			"username": "alice", "password": "wrong-password",
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i, resp.StatusCode)
		}
	}
	resp := postJSON(t, client, srv.URL+"/api/auth/local/login", map[string]string{
		"username": "alice", "password": "pw-alice",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("locked-out attempt = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("429 response must carry Retry-After")
	}
}

func TestLocalBootstrapLoopbackOnly(t *testing.T) {
	api, _, srv, client := newLocalServer(t)

	// httptest.Server connects over loopback, so the first-run form is allowed.
	resp := postJSON(t, client, srv.URL+"/api/auth/local/bootstrap", map[string]string{
		"username": "owner", "password": "short",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("weak password = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	resp = postJSON(t, client, srv.URL+"/api/auth/local/bootstrap", map[string]string{
		"username": "owner", "password": "a-long-enough-password",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("bootstrap = %d", resp.StatusCode)
	}
	if sessionCookie(resp) == nil {
		t.Fatal("bootstrap did not log the new admin in")
	}
	if !api.AuthRequired() {
		t.Fatal("auth must become required once a local user exists")
	}

	// A second bootstrap is refused.
	resp2 := postJSON(t, client, srv.URL+"/api/auth/local/bootstrap", map[string]string{
		"username": "owner2", "password": "another-long-password",
	})
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict {
		t.Fatalf("second bootstrap = %d, want 409", resp2.StatusCode)
	}
}

func TestLocalBootstrapRejectsRemoteAddress(t *testing.T) {
	api, _ := newLocalTestAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)

	body := strings.NewReader(`{"username":"owner","password":"a-long-enough-password"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/local/bootstrap", body)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	api.Middleware(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote bootstrap = %d, want 403", rec.Code)
	}
}

func TestUserManagementAndLastAdminGuard(t *testing.T) {
	_, store, srv, client := newLocalServer(t)
	seedUser(t, store, "root", RoleAdmin)
	login := postJSON(t, client, srv.URL+"/api/auth/local/login", map[string]string{
		"username": "root", "password": "pw-root",
	})
	adminCookie := sessionCookie(login)
	login.Body.Close()
	if adminCookie == nil {
		t.Fatal("admin login failed")
	}

	// Create.
	resp := postJSON(t, client, srv.URL+"/api/auth/users", map[string]string{
		"username": "bob", "password": "bob-long-password", "role": "viewer", "displayName": "Bob",
	}, adminCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Duplicate.
	resp = postJSON(t, client, srv.URL+"/api/auth/users", map[string]string{
		"username": "bob", "password": "bob-long-password",
	}, adminCookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate user = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()

	// List (admin only).
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/auth/users", nil)
	req.AddCookie(adminCookie)
	list, err := client.Do(req)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var users []localUserView
	_ = json.NewDecoder(list.Body).Decode(&users)
	list.Body.Close()
	if len(users) != 2 {
		t.Fatalf("users = %d, want 2", len(users))
	}
	for _, u := range users {
		if strings.Contains(u.DisplayName, "hash") {
			t.Fatal("password hash leaked into the view")
		}
	}

	// The last admin cannot be deleted or demoted.
	req, _ = http.NewRequest(http.MethodDelete, srv.URL+"/api/auth/users/root", nil)
	req.AddCookie(adminCookie)
	del, _ := client.Do(req)
	if del.StatusCode != http.StatusConflict {
		t.Fatalf("delete last admin = %d, want 409", del.StatusCode)
	}
	del.Body.Close()

	req, _ = http.NewRequest(http.MethodPut, srv.URL+"/api/auth/users/root", strings.NewReader(`{"role":"viewer"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(adminCookie)
	put, _ := client.Do(req)
	if put.StatusCode != http.StatusConflict {
		t.Fatalf("demote last admin = %d, want 409", put.StatusCode)
	}
	put.Body.Close()

	// Delete the secondary user.
	req, _ = http.NewRequest(http.MethodDelete, srv.URL+"/api/auth/users/bob", nil)
	req.AddCookie(adminCookie)
	del, _ = client.Do(req)
	if del.StatusCode != http.StatusOK {
		t.Fatalf("delete bob = %d", del.StatusCode)
	}
	del.Body.Close()
}

func TestChangePassword(t *testing.T) {
	_, store, srv, client := newLocalServer(t)
	seedUser(t, store, "alice", RoleOperator)
	login := postJSON(t, client, srv.URL+"/api/auth/local/login", map[string]string{
		"username": "alice", "password": "pw-alice",
	})
	cookie := sessionCookie(login)
	login.Body.Close()

	resp := postJSON(t, client, srv.URL+"/api/auth/password", map[string]string{
		"currentPassword": "wrong", "newPassword": "brand-new-password",
	}, cookie)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong current password = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = postJSON(t, client, srv.URL+"/api/auth/password", map[string]string{
		"currentPassword": "pw-alice", "newPassword": "brand-new-password",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("change password = %d", resp.StatusCode)
	}
	resp.Body.Close()

	user, _, _ := store.GetUser(t.Context(), "alice")
	if user.PasswordHash != "hash:brand-new-password" {
		t.Fatalf("new password was not persisted: %q", user.PasswordHash)
	}
}

func TestAuthConfigEndpoint(t *testing.T) {
	_, store, srv, client := newLocalServer(t)

	resp, err := client.Get(srv.URL + "/api/auth/config")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["authRequired"] != false {
		t.Fatalf("authRequired = %v, want false in open mode", body["authRequired"])
	}
	if body["oidcEnabled"] != false || body["localLoginEnabled"] != false {
		t.Fatalf("unexpected open-mode flags: %v", body)
	}

	seedUser(t, store, "admin", RoleAdmin)
	resp, err = client.Get(srv.URL + "/api/auth/config")
	if err != nil {
		t.Fatalf("config after user: %v", err)
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body["authRequired"] != true || body["localLoginEnabled"] != true {
		t.Fatalf("expected auth to be required: %v", body)
	}
}

func TestSessionCookieExpiryUsesConfiguredTTL(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	_, sess, err := api.createSession(t.Context(), Principal{Username: "admin", Role: RoleAdmin, Method: MethodLocal})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	want := api.now().Add(DefaultSessionTTL)
	if !sess.ExpiresAt.Equal(want) {
		t.Fatalf("expiry = %v, want %v", sess.ExpiresAt, want)
	}
}

func TestSafeReturnTo(t *testing.T) {
	cases := map[string]string{
		"":               "/",
		"/datacenter":    "/datacenter",
		"//evil.example": "/",
		"https://evil":   "/",
		"/\\evil":        "/",
		"/ok?x=1":        "/ok?x=1",
	}
	for in, want := range cases {
		if got := safeReturnTo(in); got != want {
			t.Errorf("safeReturnTo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv(EnvOIDCIssuer, "")
	t.Setenv(EnvOIDCClientID, "")
	mem := settingsframework.NewMemoryStore()
	store := settingsframework.NewStoreAdapter(mem)

	cfg := LoadConfig(store)
	if cfg.OIDCReady() || cfg.DefaultRole != RoleViewer || cfg.EffectiveTTL() != DefaultSessionTTL {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	_ = mem.Save(SettingsPageID, map[string]any{
		"oidcEnabled":     true,
		"issuerURL":       "https://id.example",
		"clientID":        "abc",
		"sessionTTLHours": 99999,
	})
	cfg = LoadConfig(store)
	if !cfg.OIDCReady() {
		t.Fatal("OIDC should be ready")
	}
	if cfg.EffectiveTTL() != MaxSessionTTL {
		t.Fatalf("TTL = %v, want cap %v", cfg.EffectiveTTL(), MaxSessionTTL)
	}

	t.Setenv(EnvOIDCIssuer, "https://env.example")
	if got := LoadConfig(store).IssuerURL; got != "https://env.example" {
		t.Fatalf("env issuer override = %q", got)
	}
}

func TestConfigRedactedContainsNoSecret(t *testing.T) {
	cfg := Config{ClientSecretVaultVar: "oidc_client_secret", OIDCEnabled: true}
	view := cfg.Redacted()
	for k, v := range view {
		if s, ok := v.(string); ok && strings.Contains(s, "super-secret") {
			t.Fatalf("redacted view leaked a secret at %s", k)
		}
	}
	if view["clientSecretVaultVar"] != "oidc_client_secret" {
		t.Fatalf("vault variable name should be visible: %v", view)
	}
}

func TestPendingStateIsSingleUse(t *testing.T) {
	api, _ := newLocalTestAPI(t)
	api.putState("state-1", pendingAuth{Nonce: "n", ExpiresAt: api.now().Add(time.Minute)})
	if _, ok := api.takeState("state-1"); !ok {
		t.Fatal("state not found")
	}
	if _, ok := api.takeState("state-1"); ok {
		t.Fatal("state was accepted twice")
	}
	if _, ok := api.takeState(""); ok {
		t.Fatal("empty state must not resolve")
	}
}
