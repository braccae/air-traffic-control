package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// Store behaviour (shared by the memory and SQL implementations)

func exerciseTokenStore(t *testing.T, store TokenStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)

	hash := HashToken("atc_secret")
	tok := APIToken{ID: "id-1", Name: "ci", Role: RoleOperator, CreatedAt: now}
	if err := store.CreateToken(ctx, tok, hash); err != nil {
		t.Fatalf("create: %v", err)
	}

	// The hash is unique: a second row with the same hash is rejected.
	if err := store.CreateToken(ctx, APIToken{ID: "id-2", Name: "dup", Role: RoleViewer, CreatedAt: now}, hash); err == nil {
		t.Fatal("duplicate token hash must be rejected")
	}

	got, ok, err := store.GetToken(ctx, hash)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.ID != "id-1" || got.Name != "ci" || got.Role != RoleOperator {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if !got.LastUsedAt.IsZero() || !got.ExpiresAt.IsZero() {
		t.Fatalf("optional timestamps must round-trip as zero: %+v", got)
	}
	if _, ok, _ := store.GetToken(ctx, HashToken("missing")); ok {
		t.Fatal("unknown hash must not resolve")
	}

	touched := now.Add(time.Minute)
	if err := store.TouchToken(ctx, hash, touched); err != nil {
		t.Fatalf("touch: %v", err)
	}
	got, _, _ = store.GetToken(ctx, hash)
	if !got.LastUsedAt.Equal(touched) {
		t.Fatalf("last used = %v, want %v", got.LastUsedAt, touched)
	}

	// An explicit expiry round-trips.
	expiring := APIToken{ID: "id-exp", Name: "expiring", Role: RoleViewer, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := store.CreateToken(ctx, expiring, HashToken("atc_expiring")); err != nil {
		t.Fatalf("create expiring: %v", err)
	}
	if got, _, _ := store.GetToken(ctx, HashToken("atc_expiring")); !got.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("expiry = %v", got.ExpiresAt)
	}

	later := APIToken{ID: "id-later", Name: "later", Role: RoleViewer, CreatedAt: now.Add(time.Minute)}
	if err := store.CreateToken(ctx, later, HashToken("atc_later")); err != nil {
		t.Fatalf("create later: %v", err)
	}
	list, err := store.ListTokens(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %d, %v; want 3", len(list), err)
	}

	// Cleanup removes only expired tokens; never-expiring rows survive.
	expired := APIToken{ID: "id-old", Name: "old", Role: RoleViewer, CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour)}
	if err := store.CreateToken(ctx, expired, HashToken("atc_old")); err != nil {
		t.Fatalf("create expired: %v", err)
	}
	n, err := store.DeleteExpiredTokens(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("cleanup = %d, %v; want 1", n, err)
	}
	if _, ok, _ := store.GetToken(ctx, HashToken("atc_old")); ok {
		t.Fatal("expired token survived cleanup")
	}
	if _, ok, _ := store.GetToken(ctx, hash); !ok {
		t.Fatal("never-expiring token was removed")
	}

	if err := store.DeleteToken(ctx, "id-1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, _ := store.GetToken(ctx, hash); ok {
		t.Fatal("deleted token still resolves")
	}
	if err := store.DeleteToken(ctx, "does-not-exist"); err != nil {
		t.Fatalf("deleting an unknown id must be a no-op: %v", err)
	}
}

func TestMemoryTokenStore(t *testing.T) { exerciseTokenStore(t, NewMemoryTokenStore()) }

func TestSQLTokenStore(t *testing.T) {
	exerciseTokenStore(t, &SQLTokenStore{DB: testSQLDB(t)})
}

// HTTP helpers

type tokenEnv struct {
	api    *API
	users  *MemoryStore
	tokens TokenStore
	srv    *httptest.Server
	client *http.Client
}

func newTokenEnv(t *testing.T, tokens TokenStore, clock *time.Time) *tokenEnv {
	t.Helper()
	users := NewMemoryStore()
	api, err := New(Options{
		Settings: settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()),
		Now:      func() time.Time { return *clock },
		Sessions: users,
		Users:    users,
		Tokens:   tokens,
		HashPassword: func(pw string) (string, error) {
			return "hash:" + pw, nil
		},
		CheckPassword: func(hash, pw string) bool { return hash == "hash:"+pw },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// A local user makes authentication required.
	seedUser(t, users, "admin", RoleAdmin)
	seedSession(t, api, "admin-session", Principal{Username: "admin", Role: RoleAdmin, Method: MethodLocal}, clock.Add(time.Hour))

	mux := http.NewServeMux()
	api.Register(mux)
	// Stand-ins for a read route (viewer) and a mutation route (operator).
	mux.HandleFunc("/api/nodes", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/queue/execute", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/whoami", func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFromContext(r.Context())
		writeJSON(w, http.StatusOK, p)
	})

	srv := httptest.NewServer(api.Middleware(mux))
	t.Cleanup(srv.Close)
	return &tokenEnv{
		api: api, users: users, tokens: tokens, srv: srv,
		client: &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (e *tokenEnv) adminCookie() *http.Cookie {
	return &http.Cookie{Name: SessionCookieName, Value: "admin-session"}
}

// request performs a request with an optional raw Authorization header and an
// optional cookie.
func (e *tokenEnv) request(t *testing.T, method, path string, body any, authHeader string, cookie *http.Cookie) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rdr)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// createToken creates a token through the admin handler and returns the
// one-time response.
func createToken(t *testing.T, env *tokenEnv, name, role, expiresAt string) createdAPIToken {
	t.Helper()
	body := map[string]any{"name": name}
	if role != "" {
		body["role"] = role
	}
	if expiresAt != "" {
		body["expiresAt"] = expiresAt
	}
	resp := env.request(t, http.MethodPost, "/api/auth/tokens", body, "", env.adminCookie())
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create token = %d, want 201", resp.StatusCode)
	}
	var created createdAPIToken
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created token: %v", err)
	}
	return created
}

// Middleware round trip

func TestAPITokenMiddlewareRoundTrip(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	tokens := NewMemoryTokenStore()
	env := newTokenEnv(t, tokens, &clock)

	created := createToken(t, env, "deploy", "operator", "")
	if !strings.HasPrefix(created.Token, "atc_") || len(created.Token) <= len("atc_") {
		t.Fatalf("unexpected plaintext token %q", created.Token)
	}
	if created.Role != RoleOperator || created.ID == "" || created.ID == created.Token {
		t.Fatalf("unexpected token view: %+v", created.APIToken)
	}
	if !created.LastUsedAt.IsZero() || !created.ExpiresAt.IsZero() {
		t.Fatalf("fresh token must have zero optional timestamps: %+v", created.APIToken)
	}

	resp := env.request(t, http.MethodGet, "/api/nodes", nil, "Bearer "+created.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bearer read = %d, want 200", resp.StatusCode)
	}

	var p Principal
	if err := json.NewDecoder(env.request(t, http.MethodGet, "/api/whoami", nil, "Bearer "+created.Token, nil).Body).Decode(&p); err != nil {
		t.Fatalf("decode principal: %v", err)
	}
	if p.Username != "token:deploy" || p.DisplayName != "API token deploy" || p.Method != MethodToken || p.Role != RoleOperator {
		t.Fatalf("unexpected principal: %+v", p)
	}

	got, ok, err := tokens.GetToken(context.Background(), HashToken(created.Token))
	if err != nil || !ok {
		t.Fatalf("token lookup: ok=%v err=%v", ok, err)
	}
	if !got.LastUsedAt.Equal(clock) {
		t.Fatalf("last used = %v, want %v", got.LastUsedAt, clock)
	}

	// An empty role defaults to viewer.
	if def := createToken(t, env, "default", "", ""); def.Role != RoleViewer {
		t.Fatalf("default role = %q, want viewer", def.Role)
	}
}

// Storage secrecy

func TestAPITokenOnlyHashStored(t *testing.T) {
	db := testSQLDB(t)
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, &SQLTokenStore{DB: db}, &clock)
	created := createToken(t, env, "ci", "viewer", "")

	var (
		id, hash, name, role           string
		createdAt, lastUsed, expiresAt int64
	)
	if err := db.QueryRow(`SELECT id, token_hash, name, role, created_at, last_used_at, expires_at FROM api_tokens`).
		Scan(&id, &hash, &name, &role, &createdAt, &lastUsed, &expiresAt); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if hash != HashToken(created.Token) {
		t.Fatalf("stored hash = %q, want HashToken(plaintext)", hash)
	}
	for _, field := range []string{id, hash, name, role} {
		if strings.Contains(field, created.Token) {
			t.Fatalf("stored field %q contains the plaintext token", field)
		}
	}

	resp := env.request(t, http.MethodGet, "/api/auth/tokens", nil, "", env.adminCookie())
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read list: %v", err)
	}
	if strings.Contains(string(body), created.Token) {
		t.Fatalf("list endpoint leaked the plaintext token: %s", body)
	}
	if strings.Contains(string(body), hash) {
		t.Fatalf("list endpoint leaked the token hash: %s", body)
	}
	var list []APIToken
	if err := json.Unmarshal(body, &list); err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %v, %v", list, err)
	}
}

// Revocation, expiry and cleanup

func TestAPITokenRevoked(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, NewMemoryTokenStore(), &clock)
	created := createToken(t, env, "revoked", "viewer", "")

	resp := env.request(t, http.MethodDelete, "/api/auth/tokens/"+created.ID, nil, "", env.adminCookie())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", resp.StatusCode)
	}
	if resp := env.request(t, http.MethodGet, "/api/nodes", nil, "Bearer "+created.Token, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d, want 401", resp.StatusCode)
	}
}

func TestAPITokenExpiry(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	tokens := NewMemoryTokenStore()
	env := newTokenEnv(t, tokens, &clock)
	created := createToken(t, env, "short", "viewer", clock.Add(time.Hour).Format(time.RFC3339))

	clock = clock.Add(2 * time.Hour)
	if resp := env.request(t, http.MethodGet, "/api/nodes", nil, "Bearer "+created.Token, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired token = %d, want 401", resp.StatusCode)
	}
	if _, ok, _ := tokens.GetToken(context.Background(), HashToken(created.Token)); ok {
		t.Fatal("expired token was not removed on use")
	}

	// The hourly cleanup removes the rest.
	expired := APIToken{ID: "id-old", Name: "old", Role: RoleViewer, CreatedAt: clock.Add(-3 * time.Hour), ExpiresAt: clock.Add(-time.Hour)}
	if err := tokens.CreateToken(context.Background(), expired, HashToken("atc_old")); err != nil {
		t.Fatalf("seed expired: %v", err)
	}
	if n, err := tokens.DeleteExpiredTokens(context.Background(), clock); err != nil || n != 1 {
		t.Fatalf("cleanup = %d, %v; want 1", n, err)
	}
	if _, ok, _ := tokens.GetToken(context.Background(), HashToken("atc_old")); ok {
		t.Fatal("expired token survived cleanup")
	}
}

// Role scoping

func TestAPITokenRoleScoping(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, NewMemoryTokenStore(), &clock)
	viewer := createToken(t, env, "viewer", "viewer", "")
	operator := createToken(t, env, "operator", "operator", "")
	admin := createToken(t, env, "admin", "admin", "")

	cases := []struct {
		name   string
		method string
		path   string
		token  string
		want   int
	}{
		{"viewer read", http.MethodGet, "/api/nodes", viewer.Token, http.StatusOK},
		{"viewer mutation", http.MethodPost, "/api/queue/execute", viewer.Token, http.StatusForbidden},
		{"operator read", http.MethodGet, "/api/nodes", operator.Token, http.StatusOK},
		{"operator lists tokens", http.MethodGet, "/api/auth/tokens", operator.Token, http.StatusForbidden},
		{"admin lists tokens", http.MethodGet, "/api/auth/tokens", admin.Token, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := env.request(t, tc.method, tc.path, nil, "Bearer "+tc.token, nil)
			if resp.StatusCode != tc.want {
				t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
			}
		})
	}

	// An operator token cannot create either.
	if resp := env.request(t, http.MethodPost, "/api/auth/tokens", map[string]string{"name": "nope"}, "Bearer "+operator.Token, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("operator create = %d, want 403", resp.StatusCode)
	}
	// An admin token can.
	if resp := env.request(t, http.MethodPost, "/api/auth/tokens", map[string]string{"name": "from-admin"}, "Bearer "+admin.Token, nil); resp.StatusCode != http.StatusCreated {
		t.Fatalf("admin create = %d, want 201", resp.StatusCode)
	}
}

// Cookie isolation and malformed credentials

func TestAPITokenCookieIsNotAccepted(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	tokens := NewMemoryTokenStore()
	env := newTokenEnv(t, tokens, &clock)
	created := createToken(t, env, "cookie", "viewer", "")

	// Unknown cookie value: the session lookup misses and the token path is
	// never consulted for a cookie.
	if resp := env.request(t, http.MethodGet, "/api/nodes", nil, "", &http.Cookie{Name: SessionCookieName, Value: "atc_unknown"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown cookie = %d, want 401", resp.StatusCode)
	}
	// Even a real token in the cookie is refused.
	if resp := env.request(t, http.MethodGet, "/api/nodes", nil, "", &http.Cookie{Name: SessionCookieName, Value: created.Token}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token in cookie = %d, want 401", resp.StatusCode)
	}
}

func TestAPITokenMalformedBearer(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, NewMemoryTokenStore(), &clock)

	for _, header := range []string{
		"",                   // no Authorization header
		"Bearer ",            // empty bearer
		"Bearer",             // no value
		"Bearer not-a-token", // unknown, no prefix
		"Bearer atc_unknown", // unknown token
		"Basic YWJjOmRlZg==", // wrong scheme
	} {
		resp := env.request(t, http.MethodGet, "/api/nodes", nil, header, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("header %q = %d, want 401", header, resp.StatusCode)
		}
		if resp.StatusCode == http.StatusInternalServerError {
			t.Fatalf("header %q produced a 500", header)
		}
	}
}

// failingTokenStore injects store errors to exercise the 500 (and 401 on the
// auth path) branches.
type failingTokenStore struct {
	TokenStore
	createErr, getErr, deleteErr, listErr error
}

func (f *failingTokenStore) CreateToken(ctx context.Context, t APIToken, hash string) error {
	if f.createErr != nil {
		return f.createErr
	}
	return f.TokenStore.CreateToken(ctx, t, hash)
}

func (f *failingTokenStore) GetToken(ctx context.Context, hash string) (APIToken, bool, error) {
	if f.getErr != nil {
		return APIToken{}, false, f.getErr
	}
	return f.TokenStore.GetToken(ctx, hash)
}

func (f *failingTokenStore) DeleteToken(ctx context.Context, id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.TokenStore.DeleteToken(ctx, id)
}

func (f *failingTokenStore) ListTokens(ctx context.Context) ([]APIToken, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.TokenStore.ListTokens(ctx)
}

func TestAPITokenStoreFailures(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	store := &failingTokenStore{TokenStore: NewMemoryTokenStore()}
	env := newTokenEnv(t, store, &clock)
	created := createToken(t, env, "resilient", "viewer", "")
	boom := context.DeadlineExceeded

	store.listErr = boom
	if resp := env.request(t, http.MethodGet, "/api/auth/tokens", nil, "", env.adminCookie()); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("list failure = %d, want 500", resp.StatusCode)
	}
	if resp := env.request(t, http.MethodDelete, "/api/auth/tokens/"+created.ID, nil, "", env.adminCookie()); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("delete list failure = %d, want 500", resp.StatusCode)
	}
	store.listErr = nil

	store.createErr = boom
	if resp := env.request(t, http.MethodPost, "/api/auth/tokens", map[string]string{"name": "x"}, "", env.adminCookie()); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("create failure = %d, want 500", resp.StatusCode)
	}
	store.createErr = nil

	store.deleteErr = boom
	if resp := env.request(t, http.MethodDelete, "/api/auth/tokens/"+created.ID, nil, "", env.adminCookie()); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("delete failure = %d, want 500", resp.StatusCode)
	}
	store.deleteErr = nil

	// A store failure on the auth path is a 401, never a 500.
	store.getErr = boom
	if resp := env.request(t, http.MethodGet, "/api/nodes", nil, "Bearer "+created.Token, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token lookup failure = %d, want 401", resp.StatusCode)
	}
	store.getErr = nil

	if resp := env.request(t, http.MethodDelete, "/api/auth/tokens/"+created.ID, nil, "", env.adminCookie()); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("healthy delete = %d, want 204", resp.StatusCode)
	}
}

func TestSQLTokenStoreErrors(t *testing.T) {
	db := testSQLDB(t)
	store := &SQLTokenStore{DB: db}
	_ = db.Close()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)

	if err := store.CreateToken(ctx, APIToken{ID: "id", Name: "n", Role: RoleViewer, CreatedAt: now}, "hash"); err == nil {
		t.Fatal("create on a closed DB must fail")
	}
	if _, _, err := store.GetToken(ctx, "hash"); err == nil {
		t.Fatal("get on a closed DB must fail")
	}
	if err := store.TouchToken(ctx, "hash", now); err == nil {
		t.Fatal("touch on a closed DB must fail")
	}
	if err := store.DeleteToken(ctx, "id"); err == nil {
		t.Fatal("delete on a closed DB must fail")
	}
	if _, err := store.ListTokens(ctx); err == nil {
		t.Fatal("list on a closed DB must fail")
	}
	if _, err := store.DeleteExpiredTokens(ctx, now); err == nil {
		t.Fatal("cleanup on a closed DB must fail")
	}
}

func TestAPITokenListEmptyIsArray(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, &SQLTokenStore{DB: testSQLDB(t)}, &clock)
	resp := env.request(t, http.MethodGet, "/api/auth/tokens", nil, "", env.adminCookie())
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if got := strings.TrimSpace(string(body)); got != "[]" {
		t.Fatalf("empty list = %q, want []", got)
	}
}

// The middleware already enforces the admin policy, but a handler invoked
// without it must fail closed too.
func TestAPITokenHandlersRequireAdminDirectly(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, NewMemoryTokenStore(), &clock)
	ctx := WithPrincipal(context.Background(), Principal{Username: "v", Role: RoleViewer, Method: MethodLocal})
	for name, handler := range map[string]http.HandlerFunc{
		"collection": env.api.handleTokens,
		"item":       env.api.handleTokenRoutes,
	} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodGet, "/api/auth/tokens/x", nil).WithContext(ctx))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s without admin = %d, want 403", name, rec.Code)
		}
	}
}

// Handler validation

func TestAPITokenHandlerValidation(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	env := newTokenEnv(t, NewMemoryTokenStore(), &clock)

	badBodies := []map[string]any{
		{},                                // missing name
		{"name": "   "},                   // blank name
		{"name": strings.Repeat("a", 65)}, // too long
		{"name": "ok", "role": "root"},    // bad role
		{"name": "ok", "expiresAt": "not-a-timestamp"},                          // unparseable expiry
		{"name": "ok", "expiresAt": clock.Add(-time.Hour).Format(time.RFC3339)}, // past expiry
		{"name": "ok", "surprise": true},                                        // unknown field
	}
	for _, body := range badBodies {
		resp := env.request(t, http.MethodPost, "/api/auth/tokens", body, "", env.adminCookie())
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("body %v = %d, want 400", body, resp.StatusCode)
		}
	}

	if resp := env.request(t, http.MethodPut, "/api/auth/tokens", nil, "", env.adminCookie()); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("PUT collection = %d, want 405", resp.StatusCode)
	}
	if resp := env.request(t, http.MethodPost, "/api/auth/tokens/some-id", map[string]string{"name": "x"}, "", env.adminCookie()); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST item = %d, want 405", resp.StatusCode)
	}
	if resp := env.request(t, http.MethodDelete, "/api/auth/tokens/does-not-exist", nil, "", env.adminCookie()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE unknown = %d, want 404", resp.StatusCode)
	}
	if resp := env.request(t, http.MethodDelete, "/api/auth/tokens/", nil, "", env.adminCookie()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE empty id = %d, want 404", resp.StatusCode)
	}
	if resp := env.request(t, http.MethodDelete, "/api/auth/tokens/a/b", nil, "", env.adminCookie()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE nested id = %d, want 404", resp.StatusCode)
	}
}
