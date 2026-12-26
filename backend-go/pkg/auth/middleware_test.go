package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// newLocalTestAPI builds an API backed by memory stores, optionally with a
// local user so authentication becomes required.
func newLocalTestAPI(t *testing.T) (*API, *MemoryStore) {
	t.Helper()
	mem := NewMemoryStore()
	api, err := New(Options{
		Settings: settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()),
		Now:      func() time.Time { return time.Unix(1_800_000_000, 0) },
		Sessions: mem,
		Users:    mem,
		HashPassword: func(pw string) (string, error) {
			return "hash:" + pw, nil
		},
		CheckPassword: func(hash, pw string) bool {
			return hash == "hash:"+pw
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api, mem
}

func seedUser(t *testing.T, store *MemoryStore, username string, role Role) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	if err := store.UpsertUser(context.Background(), LocalUser{
		Username: username, PasswordHash: "hash:pw-" + username, Role: role,
		DisplayName: username, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}
}

func seedSession(t *testing.T, api *API, token string, p Principal, expires time.Time) {
	t.Helper()
	now := api.now()
	if err := api.sessions.CreateSession(context.Background(), Session{
		TokenHash: HashToken(token), Principal: p,
		CreatedAt: now, ExpiresAt: expires, LastSeenAt: now,
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
}

func TestMiddlewareOpenMode(t *testing.T) {
	api, _ := newLocalTestAPI(t)
	var seen Principal
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	handler := api.Middleware(next)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/queue/execute", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("open mode status = %d, want 200", rec.Code)
	}
	if seen.Role != RoleAdmin || seen.Method != MethodOpen {
		t.Fatalf("open mode principal = %+v", seen)
	}
}

func TestMiddlewareStaticAssetsAreNotGated(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	called := false
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !called || rec.Code != http.StatusOK {
		t.Fatalf("SPA asset request was blocked: called=%v status=%d", called, rec.Code)
	}
}

func TestMiddlewareRouteMatrix(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)

	now := api.now()
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "operator-token", Principal{Username: "o", Role: RoleOperator, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "expired-token", Principal{Username: "x", Role: RoleAdmin, Method: MethodLocal}, now.Add(-time.Minute))

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := api.Middleware(next)

	req := func(method, path, token string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		if token != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
		}
		return r
	}

	cases := []struct {
		name   string
		method string
		path   string
		token  string
		want   int
	}{
		{"anonymous read", http.MethodGet, "/api/nodes", "", http.StatusUnauthorized},
		{"anonymous health", http.MethodGet, "/api/health", "", http.StatusOK},
		{"anonymous session probe", http.MethodGet, "/api/auth/session", "", http.StatusOK},
		{"expired session", http.MethodGet, "/api/nodes", "expired-token", http.StatusUnauthorized},
		{"viewer read", http.MethodGet, "/api/nodes", "viewer-token", http.StatusOK},
		{"viewer mutation", http.MethodPost, "/api/queue/execute", "viewer-token", http.StatusForbidden},
		{"viewer settings", http.MethodGet, "/api/settings/pages", "viewer-token", http.StatusForbidden},
		{"operator mutation", http.MethodPost, "/api/queue/execute", "operator-token", http.StatusOK},
		{"operator settings", http.MethodGet, "/api/settings/pages", "operator-token", http.StatusForbidden},
		{"operator user management", http.MethodGet, "/api/auth/users", "operator-token", http.StatusForbidden},
		{"admin settings", http.MethodGet, "/api/settings/pages", "admin-token", http.StatusOK},
		{"admin mutation", http.MethodPost, "/api/queue/execute", "admin-token", http.StatusOK},
		{"admin user management", http.MethodGet, "/api/auth/users", "admin-token", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req(tc.method, tc.path, tc.token))
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d, want %d (%s)", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// An expired session is deleted, not merely ignored.
	if _, ok, _ := api.sessions.GetSession(context.Background(), HashToken("expired-token")); ok {
		t.Fatal("expired session was not deleted")
	}
}

func TestMiddlewareBearerToken(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	seedSession(t, api, "bearer-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, api.now().Add(time.Hour))

	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	req.Header.Set("Authorization", "Bearer bearer-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer auth = %d, want 200", rec.Code)
	}
}

func TestMiddlewareWebSocketRequiresSession(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, api.now().Add(time.Hour))

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := PrincipalFromContext(r.Context()); !ok {
			t.Error("ws principal missing from context")
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := api.Middleware(next)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous ws = %d, want 401", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "viewer-token"})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer ws = %d, want 200", rec.Code)
	}
}

func TestMiddlewareRejectsCrossOriginMutation(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, api.now().Add(time.Hour))

	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(http.MethodPost, "/api/queue/execute", nil)
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "admin-token"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin mutation = %d, want 403", rec.Code)
	}

	// Same-origin (hostname comparison ignores the dev proxy port) passes.
	req = httptest.NewRequest(http.MethodPost, "/api/queue/execute", nil)
	req.Host = "localhost:18090"
	req.Header.Set("Origin", "http://localhost:5173")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "admin-token"})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin mutation = %d, want 200", rec.Code)
	}
}

func TestMiddlewareErrorEnvelopeIsJSON(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("content type = %q, want JSON", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("unexpected error envelope: %v", body)
	}
}

func TestMiddlewareHardenedRBACAndPathNormalization(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)

	now := api.now()
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "operator-token", Principal{Username: "o", Role: RoleOperator, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, now.Add(time.Hour))

	var lastPath string
	var nextCalled bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		lastPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))

	newReq := func(method, rawPath, token string) *http.Request {
		r := httptest.NewRequest(method, "http://example.com"+rawPath, nil)
		if r.URL.Path != rawPath {
			t.Fatalf("test setup: r.URL.Path = %q, want %q", r.URL.Path, rawPath)
		}
		if token != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
		}
		return r
	}

	operatorForbiddenRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/nodes/"},
		{http.MethodDelete, "/api/nodes/node-1/"},
		{http.MethodPost, "/api/sshca/user-certificates"},
		{http.MethodPost, "/api/tlsca/rotate"},
		{http.MethodPost, "/api/agent/enrollment-tokens"},
		{http.MethodPost, "/api/agent/revoke"},
		{http.MethodPut, "/api/assistant/config"},
		{http.MethodPut, "/api/alerts/settings"},
		{http.MethodPost, "/api/./vault/decrypt"},
		{http.MethodGet, "/api/nodes/../vault/variables"},
	}

	for _, tc := range operatorForbiddenRoutes {
		t.Run("operator_forbidden_"+tc.method+"_"+tc.path, func(t *testing.T) {
			nextCalled = false
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, newReq(tc.method, tc.path, "operator-token"))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("operator %s %s = %d, want 403 (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if nextCalled {
				t.Fatalf("operator %s %s invoked next handler", tc.method, tc.path)
			}
		})

		t.Run("admin_allowed_"+tc.method+"_"+tc.path, func(t *testing.T) {
			nextCalled = false
			lastPath = ""
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, newReq(tc.method, tc.path, "admin-token"))
			if rec.Code != http.StatusOK {
				t.Fatalf("admin %s %s = %d, want 200 (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if !nextCalled {
				t.Fatalf("admin %s %s did not invoke next handler", tc.method, tc.path)
			}
			if lastPath != tc.path {
				t.Fatalf("forwarded r.URL.Path = %q, want unmutated %q", lastPath, tc.path)
			}
		})
	}

	unauthBypassPaths := []string{
		"//api/vault/variables",
		"//ws",
		"/api/./vault/decrypt",
		"/foo/../api/nodes",
	}
	for _, rawPath := range unauthBypassPaths {
		t.Run("unauthenticated_rejected_"+rawPath, func(t *testing.T) {
			nextCalled = false
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, newReq(http.MethodGet, rawPath, ""))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous GET %s = %d, want 401 (%s)", rawPath, rec.Code, rec.Body.String())
			}
			if nextCalled {
				t.Fatalf("anonymous GET %s bypassed auth to next handler", rawPath)
			}
		})

		t.Run("admin_allowed_bypass_path_"+rawPath, func(t *testing.T) {
			nextCalled = false
			lastPath = ""
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, newReq(http.MethodGet, rawPath, "admin-token"))
			if rec.Code != http.StatusOK {
				t.Fatalf("admin GET %s = %d, want 200 (%s)", rawPath, rec.Code, rec.Body.String())
			}
			if !nextCalled || lastPath != rawPath {
				t.Fatalf("admin GET %s nextCalled=%v lastPath=%q", rawPath, nextCalled, lastPath)
			}
		})
	}

	viewerReadRoutes := []string{
		"/api/assistant/config",
		"/api/alerts/settings",
		"/api/agent/status",
		"/api/agent/ca",
	}
	for _, rawPath := range viewerReadRoutes {
		t.Run("viewer_read_allowed_"+rawPath, func(t *testing.T) {
			nextCalled = false
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, newReq(http.MethodGet, rawPath, "viewer-token"))
			if rec.Code != http.StatusOK {
				t.Fatalf("viewer GET %s = %d, want 200 (%s)", rawPath, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestMiddlewareSOLConsoleAdminOnly(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)

	now := api.now()
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "operator-token", Principal{Username: "o", Role: RoleOperator, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, now.Add(time.Hour))

	var seen Principal
	var seenOK bool
	var nextCalled bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		seen, seenOK = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	newReq := func(method, rawPath, token string) *http.Request {
		r := httptest.NewRequest(method, "http://example.com"+rawPath, nil)
		if token != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
		}
		return r
	}

	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/ws/bmc/sol"},
		{http.MethodGet, "//ws/bmc/sol"},
		{http.MethodGet, "/ws/bmc/./sol"},
		{http.MethodGet, "/api/bmc/sol/sessions"},
		{http.MethodDelete, "/api/bmc/sol/sessions/sol-1"},
	}

	roles := []struct {
		name  string
		token string
		want  int
	}{
		{"anonymous", "", http.StatusUnauthorized},
		{"viewer", "viewer-token", http.StatusForbidden},
		{"operator", "operator-token", http.StatusForbidden},
		{"admin", "admin-token", http.StatusOK},
	}

	for _, rt := range routes {
		for _, rl := range roles {
			t.Run(rl.name+"_"+rt.method+"_"+rt.path, func(t *testing.T) {
				nextCalled, seenOK, seen = false, false, Principal{}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, newReq(rt.method, rt.path, rl.token))
				if rec.Code != rl.want {
					t.Fatalf("%s %s %s = %d, want %d (%s)", rl.name, rt.method, rt.path, rec.Code, rl.want, rec.Body.String())
				}
				if rl.want == http.StatusOK {
					if !nextCalled || !seenOK || seen.Role != RoleAdmin {
						t.Fatalf("%s %s %s nextCalled=%v seenOK=%v principal=%+v", rl.name, rt.method, rt.path, nextCalled, seenOK, seen)
					}
				} else if nextCalled {
					t.Fatalf("%s %s %s bypassed auth/RBAC", rl.name, rt.method, rt.path)
				}
			})
		}
	}
}

func TestMiddlewareSOLConsoleOpenMode(t *testing.T) {
	api, _ := newLocalTestAPI(t)
	var seen Principal
	var seenOK bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, seenOK = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws/bmc/sol", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("open mode GET /ws/bmc/sol = %d, want 200", rec.Code)
	}
	if !seenOK || seen.Username != "local" || seen.Role != RoleAdmin || seen.Method != MethodOpen {
		t.Fatalf("open mode principal = %+v (ok=%v), want local admin", seen, seenOK)
	}
}

func TestMiddlewareFederationAdminOnly(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	now := api.now()
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "operator-token", Principal{Username: "o", Role: RoleOperator, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, now.Add(time.Hour))

	var seen Principal
	var seenOK, nextCalled bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		seen, seenOK = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/federation/peers"},
		{http.MethodPost, "/api/federation/peers"},
		{http.MethodGet, "/api/federation/peers/peer-1"},
		{http.MethodPut, "/api/federation/peers/peer-1"},
		{http.MethodDelete, "/api/federation/peers/peer-1"},
		{http.MethodGet, "/api/federation/overview"},
		{http.MethodGet, "//api/federation/peers"},
		{http.MethodGet, "/api/federation/./overview"},
	}
	roles := []struct {
		name, token string
		want        int
	}{
		{"anonymous", "", http.StatusUnauthorized},
		{"viewer", "viewer-token", http.StatusForbidden},
		{"operator", "operator-token", http.StatusForbidden},
		{"admin", "admin-token", http.StatusOK},
	}
	for _, rt := range routes {
		for _, rl := range roles {
			t.Run(rl.name+"_"+rt.method+"_"+rt.path, func(t *testing.T) {
				nextCalled, seenOK, seen = false, false, Principal{}
				req := httptest.NewRequest(rt.method, "http://example.com"+rt.path, nil)
				if rl.token != "" {
					req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rl.token})
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != rl.want {
					t.Fatalf("%s %s %s = %d, want %d (%s)", rl.name, rt.method, rt.path, rec.Code, rl.want, rec.Body.String())
				}
				if rl.want == http.StatusOK && (!nextCalled || !seenOK || seen.Role != RoleAdmin) {
					t.Fatalf("%s %s %s nextCalled=%v seenOK=%v principal=%+v", rl.name, rt.method, rt.path, nextCalled, seenOK, seen)
				} else if rl.want != http.StatusOK && nextCalled {
					t.Fatalf("%s %s %s bypassed auth/RBAC", rl.name, rt.method, rt.path)
				}
			})
		}
	}
}

func TestMiddlewareFederationOpenMode(t *testing.T) {
	api, _ := newLocalTestAPI(t)
	var seen Principal
	var seenOK bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, seenOK = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/federation/peers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("open mode GET /api/federation/peers = %d, want 200", rec.Code)
	}
	if !seenOK || seen.Username != "local" || seen.Role != RoleAdmin || seen.Method != MethodOpen {
		t.Fatalf("open mode principal = %+v (ok=%v), want local admin", seen, seenOK)
	}
}

func TestMiddlewareOnboardingAdminOnly(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	now := api.now()
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "operator-token", Principal{Username: "o", Role: RoleOperator, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, now.Add(time.Hour))

	var seen Principal
	var seenOK, nextCalled bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		seen, seenOK = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	routes := []struct{ method, path string }{
		{http.MethodPost, "/api/onboarding/plan"},
		{http.MethodPost, "/api/onboarding/ssh-key"},
		{http.MethodPost, "/api/onboarding/prerequisites"},
		{http.MethodPost, "/api/onboarding/register"},
		{http.MethodGet, "/api/onboarding/plan"},
		{http.MethodPost, "//api/onboarding/plan"},
		{http.MethodPost, "/api/onboarding/./register"},
	}
	roles := []struct {
		name, token string
		want        int
	}{
		{"anonymous", "", http.StatusUnauthorized},
		{"viewer", "viewer-token", http.StatusForbidden},
		{"operator", "operator-token", http.StatusForbidden},
		{"admin", "admin-token", http.StatusOK},
	}
	for _, rt := range routes {
		for _, rl := range roles {
			t.Run(rl.name+"_"+rt.method+"_"+rt.path, func(t *testing.T) {
				nextCalled, seenOK, seen = false, false, Principal{}
				req := httptest.NewRequest(rt.method, "http://example.com"+rt.path, nil)
				if rl.token != "" {
					req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rl.token})
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != rl.want {
					t.Fatalf("%s %s %s = %d, want %d (%s)", rl.name, rt.method, rt.path, rec.Code, rl.want, rec.Body.String())
				}
				if rl.want == http.StatusOK && (!nextCalled || !seenOK || seen.Role != RoleAdmin) {
					t.Fatalf("%s %s %s nextCalled=%v seenOK=%v principal=%+v", rl.name, rt.method, rt.path, nextCalled, seenOK, seen)
				} else if rl.want != http.StatusOK && nextCalled {
					t.Fatalf("%s %s %s bypassed auth/RBAC", rl.name, rt.method, rt.path)
				}
			})
		}
	}
}

func TestMiddlewareOnboardingOpenMode(t *testing.T) {
	api, _ := newLocalTestAPI(t)
	var seen Principal
	var seenOK bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, seenOK = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/onboarding/plan", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("open mode POST /api/onboarding/plan = %d, want 200", rec.Code)
	}
	if !seenOK || seen.Username != "local" || seen.Role != RoleAdmin || seen.Method != MethodOpen {
		t.Fatalf("open mode principal = %+v (ok=%v), want local admin", seen, seenOK)
	}
}

func TestMiddlewareApprovalsPolicyAdminMutationOnly(t *testing.T) {
	api, store := newLocalTestAPI(t)
	seedUser(t, store, "admin", RoleAdmin)
	now := api.now()
	seedSession(t, api, "viewer-token", Principal{Username: "v", Role: RoleViewer, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "operator-token", Principal{Username: "o", Role: RoleOperator, Method: MethodLocal}, now.Add(time.Hour))
	seedSession(t, api, "admin-token", Principal{Username: "a", Role: RoleAdmin, Method: MethodLocal}, now.Add(time.Hour))

	var nextCalled bool
	handler := api.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	cases := []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, "/api/approvals/policy", "viewer-token", http.StatusOK},
		{http.MethodGet, "/api/approvals/policy", "operator-token", http.StatusOK},
		{http.MethodGet, "/api/approvals/policy", "admin-token", http.StatusOK},
		{http.MethodPut, "/api/approvals/policy", "", http.StatusUnauthorized},
		{http.MethodPut, "/api/approvals/policy", "viewer-token", http.StatusForbidden},
		{http.MethodPut, "/api/approvals/policy", "operator-token", http.StatusForbidden},
		{http.MethodPut, "/api/approvals/policy", "admin-token", http.StatusOK},
		{http.MethodPut, "//api/approvals/policy", "", http.StatusUnauthorized},
		{http.MethodPut, "//api/approvals/policy", "viewer-token", http.StatusForbidden},
		{http.MethodPut, "//api/approvals/policy", "operator-token", http.StatusForbidden},
		{http.MethodPut, "//api/approvals/policy", "admin-token", http.StatusOK},
		{http.MethodPut, "/api/approvals/./policy", "", http.StatusUnauthorized},
		{http.MethodPut, "/api/approvals/./policy", "viewer-token", http.StatusForbidden},
		{http.MethodPut, "/api/approvals/./policy", "operator-token", http.StatusForbidden},
		{http.MethodPut, "/api/approvals/./policy", "admin-token", http.StatusOK},
		{http.MethodGet, "/api/approvals", "viewer-token", http.StatusOK},
		{http.MethodPost, "/api/approvals", "viewer-token", http.StatusForbidden},
		{http.MethodPost, "/api/approvals", "operator-token", http.StatusOK},
		{http.MethodPost, "/api/approvals", "admin-token", http.StatusOK},
	}
	for _, tc := range cases {
		nextCalled = false
		req := httptest.NewRequest(tc.method, "http://example.com"+tc.path, nil)
		if tc.token != "" {
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: tc.token})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s token=%q = %d, want %d (%s)", tc.method, tc.path, tc.token, rec.Code, tc.want, rec.Body.String())
		}
		if (tc.want == http.StatusOK) != nextCalled {
			t.Fatalf("%s %s token=%q nextCalled=%v, want %v", tc.method, tc.path, tc.token, nextCalled, tc.want == http.StatusOK)
		}
	}
}
