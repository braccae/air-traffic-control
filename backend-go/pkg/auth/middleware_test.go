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
