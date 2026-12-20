package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var adminPrincipal = Principal{Username: "root", Role: RoleAdmin, Method: MethodLocal}

func localPrincipal(name string, role Role) Principal {
	return Principal{Username: name, Role: role, Method: MethodLocal}
}

// serve calls a handler directly with an optional principal in the context.
func (e *coverEnv) serve(h http.HandlerFunc, method, path, body string, p *Principal) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if p != nil {
		r = r.WithContext(WithPrincipal(r.Context(), *p))
	}
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, want, rec.Body.String())
	}
}

func decodeView(t *testing.T, rec *httptest.ResponseRecorder) localUserView {
	t.Helper()
	var v localUserView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode view: %v (%s)", err, rec.Body.String())
	}
	return v
}

func TestRequireAdmin(t *testing.T) {
	cases := []struct {
		name   string
		p      *Principal
		ok     bool
		status int
	}{
		{"no principal", nil, false, http.StatusForbidden},
		{"viewer", &Principal{Role: RoleViewer}, false, http.StatusForbidden},
		{"admin", &adminPrincipal, true, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.p != nil {
				r = r.WithContext(WithPrincipal(r.Context(), *tc.p))
			}
			rec := httptest.NewRecorder()
			got, ok := requireAdmin(rec, r)
			if ok != tc.ok || rec.Code != tc.status || (ok && got.Role != RoleAdmin) {
				t.Fatalf("requireAdmin = %+v, %v, status %d", got, ok, rec.Code)
			}
		})
	}
}

func TestHandleUsersGet(t *testing.T) {
	t.Run("store error", func(t *testing.T) {
		env := newCoverEnv(t)
		env.store.listErr = errors.New("list boom")
		wantStatus(t, env.serve(env.api.handleUsers, http.MethodGet, "/api/auth/users", "", &adminPrincipal), http.StatusInternalServerError)
	})
	t.Run("view fields, UTC times and omitted display name", func(t *testing.T) {
		env := newCoverEnv(t)
		zone := time.FixedZone("UTC+2", 2*3600)
		created := time.Date(2026, 5, 4, 3, 2, 1, 0, zone)
		updated := created.Add(90 * time.Minute)
		seed := func(u LocalUser) {
			if err := env.mem.UpsertUser(t.Context(), u); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		seed(LocalUser{Username: "alice", PasswordHash: "secret-hash", Role: RoleOperator, DisplayName: "Alice A", CreatedAt: created, UpdatedAt: updated})
		seed(LocalUser{Username: "bob", PasswordHash: "h", Role: RoleViewer, CreatedAt: created, UpdatedAt: updated})
		rec := env.serve(env.api.handleUsers, http.MethodGet, "/api/auth/users", "", &adminPrincipal)
		wantStatus(t, rec, http.StatusOK)
		var views []localUserView
		if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil || len(views) != 2 {
			t.Fatalf("views = %v, %v (%s)", views, err, rec.Body.String())
		}
		v := views[0]
		if v.Username != "alice" || v.DisplayName != "Alice A" || v.Role != RoleOperator ||
			v.CreatedAt != created.UTC().Format(time.RFC3339) || v.UpdatedAt != updated.UTC().Format(time.RFC3339) {
			t.Fatalf("view = %+v", v)
		}
		var raw []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw: %v", err)
		}
		if _, has := raw[1]["displayName"]; has {
			t.Fatalf("empty displayName was serialized: %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "secret-hash") {
			t.Fatal("password hash leaked into the view")
		}
	})
}

func TestHandleUsersPost(t *testing.T) {
	const valid = `{"username":"bob","password":"a-long-enough-password"}`
	cases := []struct {
		name  string
		body  string
		setup func(*testing.T, *coverEnv)
		want  int
	}{
		{"invalid JSON", `{"username":`, nil, http.StatusBadRequest},
		{"invalid username", `{"username":"A!","password":"a-long-enough-password"}`, nil, http.StatusBadRequest},
		{"weak password", `{"username":"bob","password":"short"}`, nil, http.StatusBadRequest},
		{"duplicate", valid, func(t *testing.T, e *coverEnv) { seedUser(t, e.mem, "bob", RoleViewer) }, http.StatusConflict},
		{"hash error", valid, func(_ *testing.T, e *coverEnv) {
			e.api.hashPassword = func(string) (string, error) { return "", errors.New("hash boom") }
		}, http.StatusInternalServerError},
		{"upsert error", valid, func(_ *testing.T, e *coverEnv) { e.store.upsertErr = errors.New("upsert boom") }, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newCoverEnv(t)
			if tc.setup != nil {
				tc.setup(t, env)
			}
			wantStatus(t, env.serve(env.api.handleUsers, http.MethodPost, "/api/auth/users", tc.body, &adminPrincipal), tc.want)
		})
	}
	t.Run("default role is viewer", func(t *testing.T) {
		env := newCoverEnv(t)
		rec := env.serve(env.api.handleUsers, http.MethodPost, "/api/auth/users", `{"username":"Carol ","password":"a-long-enough-password","displayName":"  Carol  "}`, &adminPrincipal)
		wantStatus(t, rec, http.StatusCreated)
		if v := decodeView(t, rec); v.Username != "carol" || v.Role != RoleViewer || v.DisplayName != "Carol" {
			t.Fatalf("view = %+v", v)
		}
		stored, ok, _ := env.mem.GetUser(t.Context(), "carol")
		if !ok || stored.PasswordHash != "hash:a-long-enough-password" || !stored.CreatedAt.Equal(env.api.now()) {
			t.Fatalf("stored = %+v ok=%v", stored, ok)
		}
		rec = env.serve(env.api.handleUsers, http.MethodPost, "/api/auth/users", `{"username":"dave","password":"a-long-enough-password","role":" OPERATOR "}`, &adminPrincipal)
		wantStatus(t, rec, http.StatusCreated)
		if v := decodeView(t, rec); v.Role != RoleOperator {
			t.Fatalf("role = %q, want operator", v.Role)
		}
	})
	t.Run("method not allowed", func(t *testing.T) {
		env := newCoverEnv(t)
		wantStatus(t, env.serve(env.api.handleUsers, http.MethodPut, "/api/auth/users", "{}", &adminPrincipal), http.StatusMethodNotAllowed)
	})
}

func TestHandleUserRoutes(t *testing.T) {
	t.Run("guards", func(t *testing.T) {
		cases := []struct {
			name       string
			method     string
			path, body string
			p          *Principal
			seed       bool
			want       int
		}{
			{"requires admin", http.MethodGet, "/api/auth/users/alice", "", nil, true, http.StatusForbidden},
			{"missing username", http.MethodGet, "/api/auth/users/", "", &adminPrincipal, false, http.StatusNotFound},
			{"nested username", http.MethodGet, "/api/auth/users/a/b", "", &adminPrincipal, false, http.StatusNotFound},
			{"unknown user", http.MethodGet, "/api/auth/users/nobody", "", &adminPrincipal, false, http.StatusNotFound},
			{"invalid body", http.MethodPut, "/api/auth/users/alice", `{"role":`, &adminPrincipal, true, http.StatusBadRequest},
			{"invalid role", http.MethodPut, "/api/auth/users/alice", `{"role":"superuser"}`, &adminPrincipal, true, http.StatusBadRequest},
			{"weak password", http.MethodPut, "/api/auth/users/alice", `{"password":"short"}`, &adminPrincipal, true, http.StatusBadRequest},
			{"PATCH not allowed", http.MethodPatch, "/api/auth/users/alice", "", &adminPrincipal, true, http.StatusMethodNotAllowed},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newCoverEnv(t)
				if tc.seed {
					seedUser(t, env.mem, "alice", RoleOperator)
				}
				wantStatus(t, env.serve(env.api.handleUserRoutes, tc.method, tc.path, tc.body, tc.p), tc.want)
			})
		}
	})
	t.Run("lookup error", func(t *testing.T) {
		env := newCoverEnv(t)
		env.store.getErr = errors.New("get boom")
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodGet, "/api/auth/users/alice", "", &adminPrincipal), http.StatusInternalServerError)
	})
	t.Run("demotes the last admin", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "root", RoleAdmin)
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/root", `{"role":"viewer"}`, &adminPrincipal), http.StatusConflict)
		if u, _, _ := env.mem.GetUser(t.Context(), "root"); u.Role != RoleAdmin {
			t.Fatalf("last admin was demoted to %q", u.Role)
		}
	})
	t.Run("demotes when another admin exists", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "root", RoleAdmin)
		seedUser(t, env.mem, "root2", RoleAdmin)
		rec := env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/root", `{"role":"operator"}`, &adminPrincipal)
		wantStatus(t, rec, http.StatusOK)
		if v := decodeView(t, rec); v.Role != RoleOperator {
			t.Fatalf("view role = %q", v.Role)
		}
		if u, _, _ := env.mem.GetUser(t.Context(), "root"); u.Role != RoleOperator {
			t.Fatalf("stored role = %q", u.Role)
		}
	})
	t.Run("trims display name and bumps updatedAt", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "alice", RoleOperator)
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/alice", `{"displayName":"  Alice B  "}`, &adminPrincipal), http.StatusOK)
		if u, _, _ := env.mem.GetUser(t.Context(), "alice"); u.DisplayName != "Alice B" || !u.UpdatedAt.Equal(env.api.now()) {
			t.Fatalf("stored = %+v", u)
		}
	})
	t.Run("password change revokes sessions", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "alice", RoleOperator)
		seedSession(t, env.api, "alice-token", localPrincipal("alice", RoleOperator), env.api.now().Add(time.Hour))
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/alice", `{"password":"a-new-long-password"}`, &adminPrincipal), http.StatusOK)
		if u, _, _ := env.mem.GetUser(t.Context(), "alice"); u.PasswordHash != "hash:a-new-long-password" {
			t.Fatalf("hash = %q", u.PasswordHash)
		}
		if _, ok, _ := env.api.sessions.GetSession(t.Context(), HashToken("alice-token")); ok {
			t.Fatal("session survived the password change")
		}
	})
	t.Run("PUT upsert error", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "alice", RoleOperator)
		env.store.upsertErr = errors.New("upsert boom")
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/alice", `{"displayName":"X"}`, &adminPrincipal), http.StatusInternalServerError)
	})
	t.Run("DELETE last admin", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "root", RoleAdmin)
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodDelete, "/api/auth/users/root", "", &adminPrincipal), http.StatusConflict)
		if _, ok, _ := env.mem.GetUser(t.Context(), "root"); !ok {
			t.Fatal("last admin was deleted")
		}
	})
	t.Run("DELETE store error", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "alice", RoleViewer)
		env.store.deleteErr = errors.New("delete boom")
		wantStatus(t, env.serve(env.api.handleUserRoutes, http.MethodDelete, "/api/auth/users/alice", "", &adminPrincipal), http.StatusInternalServerError)
	})
	t.Run("DELETE revokes sessions", func(t *testing.T) {
		env := newCoverEnv(t)
		seedUser(t, env.mem, "alice", RoleViewer)
		seedSession(t, env.api, "alice-token", localPrincipal("alice", RoleViewer), env.api.now().Add(time.Hour))
		rec := env.serve(env.api.handleUserRoutes, http.MethodDelete, "/api/auth/users/alice", "", &adminPrincipal)
		wantStatus(t, rec, http.StatusOK)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["success"] != true {
			t.Fatalf("body = %s (%v)", rec.Body.String(), err)
		}
		if _, ok, _ := env.api.sessions.GetSession(t.Context(), HashToken("alice-token")); ok {
			t.Fatal("session survived the user deletion")
		}
		if _, ok, _ := env.mem.GetUser(t.Context(), "alice"); ok {
			t.Fatal("user was not deleted")
		}
	})
}

func TestHandleChangePassword(t *testing.T) {
	alice := localPrincipal("alice", RoleOperator)
	validBody := `{"currentPassword":"pw-alice","newPassword":"a-long-enough-password"}`
	cases := []struct {
		name   string
		method string
		body   string
		p      *Principal
		seed   bool
		tune   func(*coverEnv)
		want   int
	}{
		{"wrong method", http.MethodGet, "", &alice, false, nil, http.StatusMethodNotAllowed},
		{"no principal", http.MethodPost, `{}`, nil, false, nil, http.StatusUnauthorized},
		{"OIDC principal", http.MethodPost, `{}`, &Principal{Username: "alice", Method: MethodOIDC}, false, nil, http.StatusBadRequest},
		{"invalid body", http.MethodPost, `{bad`, &alice, false, nil, http.StatusBadRequest},
		{"user missing", http.MethodPost, validBody, &alice, false, nil, http.StatusNotFound},
		{"wrong current password", http.MethodPost, `{"currentPassword":"wrong","newPassword":"a-long-enough-password"}`, &alice, true, nil, http.StatusUnauthorized},
		{"weak new password", http.MethodPost, `{"currentPassword":"pw-alice","newPassword":"short"}`, &alice, true, nil, http.StatusBadRequest},
		{"hash error", http.MethodPost, validBody, &alice, true, func(e *coverEnv) {
			e.api.hashPassword = func(string) (string, error) { return "", errors.New("hash boom") }
		}, http.StatusInternalServerError},
		{"upsert error", http.MethodPost, validBody, &alice, true, func(e *coverEnv) {
			e.store.upsertErr = errors.New("upsert boom")
		}, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newCoverEnv(t)
			if tc.seed {
				seedUser(t, env.mem, "alice", RoleOperator)
			}
			if tc.tune != nil {
				tc.tune(env)
			}
			wantStatus(t, env.serve(env.api.handleChangePassword, tc.method, "/api/auth/password", tc.body, tc.p), tc.want)
		})
	}
	t.Run("success stores the new hash and updatedAt", func(t *testing.T) {
		env := newCoverEnv(t)
		old := env.api.now().Add(-time.Hour)
		if err := env.mem.UpsertUser(t.Context(), LocalUser{Username: "alice", PasswordHash: "hash:pw-alice", Role: RoleOperator, CreatedAt: old, UpdatedAt: old}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		wantStatus(t, env.serve(env.api.handleChangePassword, http.MethodPost, "/api/auth/password", validBody, &alice), http.StatusOK)
		u, _, _ := env.mem.GetUser(t.Context(), "alice")
		if u.PasswordHash != "hash:a-long-enough-password" || !u.UpdatedAt.Equal(env.api.now()) || !u.CreatedAt.Equal(old) {
			t.Fatalf("stored = %+v", u)
		}
	})
}

func TestCountAdminUsers(t *testing.T) {
	env := newCoverEnv(t)
	seedUser(t, env.mem, "root", RoleAdmin)
	seedUser(t, env.mem, "op", RoleOperator)
	seedUser(t, env.mem, "root2", RoleAdmin)
	if n, err := env.api.countAdminUsers(context.Background()); err != nil || n != 2 {
		t.Fatalf("countAdminUsers = %d, %v; want 2, nil", n, err)
	}
	env.store.listErr = errors.New("list boom")
	if _, err := env.api.countAdminUsers(context.Background()); err == nil {
		t.Fatal("store error was swallowed")
	}
}
