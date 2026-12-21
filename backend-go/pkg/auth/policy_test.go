package auth

import (
	"net/http"
	"testing"
)

func TestRequiredRoleMatrix(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   Role
	}{
		// Public login surface.
		{http.MethodGet, "/api/health", ""},
		{http.MethodGet, "/api/auth/config", ""},
		{http.MethodGet, "/api/auth/session", ""},
		{http.MethodPost, "/api/auth/local/login", ""},
		{http.MethodPost, "/api/auth/local/bootstrap", ""},
		{http.MethodPost, "/api/auth/logout", ""},
		{http.MethodGet, "/api/auth/oidc/login", ""},
		{http.MethodGet, "/api/auth/oidc/callback", ""},
		// Wrong method on a public path is not public.
		{http.MethodPut, "/api/auth/config", RoleOperator},

		// Reads are viewer work.
		{http.MethodGet, "/api/nodes", RoleViewer},
		{http.MethodGet, "/api/nodes/node-1/containers", RoleViewer},
		{http.MethodHead, "/api/plugins", RoleViewer},

		// Mutations are operator work.
		{http.MethodPost, "/api/queue/execute", RoleOperator},
		{http.MethodPost, "/api/nodes/node-1/packages/apply", RoleOperator},
		{http.MethodPost, "/api/terminal/exec", RoleOperator},
		{http.MethodPost, "/api/cron/schedules", RoleOperator},

		// Security-sensitive families are admin-only.
		{http.MethodGet, "/api/settings/pages", RoleAdmin},
		{http.MethodPut, "/api/settings/pages/auth/oidc", RoleAdmin},
		{http.MethodGet, "/api/vault/variables", RoleAdmin},
		{http.MethodPost, "/api/auth/users", RoleAdmin},
		{http.MethodDelete, "/api/auth/users/admin", RoleAdmin},
		{http.MethodGet, "/api/webhooks", RoleAdmin},
		{http.MethodPut, "/api/ansible/config", RoleAdmin},

		// Node lifecycle.
		{http.MethodPost, "/api/nodes", RoleAdmin},
		{http.MethodDelete, "/api/nodes/node-1", RoleAdmin},
		{http.MethodPut, "/api/nodes/node-1", RoleAdmin},

		// Unknown routes still get a safe default.
		{http.MethodGet, "/api/does-not-exist", RoleViewer},
		{http.MethodPost, "/api/does-not-exist", RoleOperator},
	}
	for _, tc := range cases {
		if got := RequiredRole(tc.method, tc.path); got != tc.want {
			t.Errorf("RequiredRole(%s %s) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestIsPublicRoute(t *testing.T) {
	if !IsPublicRoute(http.MethodPost, "/api/auth/local/login") {
		t.Fatal("local login must be public")
	}
	if IsPublicRoute(http.MethodGet, "/api/nodes") {
		t.Fatal("node listing must not be public")
	}
	if IsPublicRoute(http.MethodPost, "/api/auth/users") {
		t.Fatal("user management must not be public")
	}
}
