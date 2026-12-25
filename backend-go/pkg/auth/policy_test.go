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
		{http.MethodGet, "/api/sshca", RoleAdmin},
		{http.MethodPost, "/api/sshca/user-certificates", RoleAdmin},
		{http.MethodGet, "/api/tlsca", RoleAdmin},
		{http.MethodPost, "/api/tlsca/rotate", RoleAdmin},
		{http.MethodGet, "/api/agent/enrollment-tokens", RoleAdmin},
		{http.MethodPost, "/api/agent/enrollment-tokens", RoleAdmin},
		{http.MethodPost, "/api/agent/revoke", RoleAdmin},
		{http.MethodGet, "/api/agent/revoke", RoleAdmin},

		// Admin-only mutations whose reads remain viewer-accessible.
		{http.MethodGet, "/api/assistant/config", RoleViewer},
		{http.MethodHead, "/api/assistant/config", RoleViewer},
		{http.MethodPut, "/api/assistant/config", RoleAdmin},
		{http.MethodPost, "/api/assistant/config", RoleAdmin},
		{http.MethodGet, "/api/alerts/settings", RoleViewer},
		{http.MethodOptions, "/api/alerts/settings", RoleViewer},
		{http.MethodPut, "/api/alerts/settings", RoleAdmin},
		{http.MethodPatch, "/api/alerts/settings", RoleAdmin},

		// Public CA trust bundle and agent status remain readable by viewers.
		{http.MethodGet, "/api/agent/status", RoleViewer},
		{http.MethodGet, "/api/agent/ca", RoleViewer},

		// Node lifecycle.
		{http.MethodPost, "/api/nodes", RoleAdmin},
		{http.MethodDelete, "/api/nodes/node-1", RoleAdmin},
		{http.MethodPut, "/api/nodes/node-1", RoleAdmin},
		{http.MethodPatch, "/api/nodes/node-1", RoleAdmin},

		// Path canonicalization prevents trailing-slash, duplicate-slash, and dot-segment bypasses.
		{http.MethodPost, "/api/nodes/", RoleAdmin},
		{http.MethodPut, "/api/nodes/node-1/", RoleAdmin},
		{http.MethodPatch, "/api/nodes/node-1/", RoleAdmin},
		{http.MethodDelete, "/api/nodes/node-1/", RoleAdmin},
		{http.MethodPost, "/api/nodes/node-1/packages/apply/", RoleOperator},
		{http.MethodGet, "//api/vault/variables", RoleAdmin},
		{http.MethodPost, "/api/./vault/decrypt", RoleAdmin},
		{http.MethodGet, "/api/nodes/../vault/variables", RoleAdmin},
		{http.MethodPost, "/api/nodes/../sshca/user-certificates", RoleAdmin},
		{http.MethodPut, "/api/assistant/config/", RoleAdmin},
		{http.MethodPut, "/api/./alerts/settings", RoleAdmin},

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
	if !IsPublicRoute(http.MethodGet, "//api/health/") {
		t.Fatal("canonicalized health route must be public")
	}
	if IsPublicRoute(http.MethodGet, "/api/nodes") {
		t.Fatal("node listing must not be public")
	}
	if IsPublicRoute(http.MethodPost, "/api/auth/users") {
		t.Fatal("user management must not be public")
	}
	if IsPublicRoute(http.MethodGet, "/api/health/../vault/variables") {
		t.Fatal("dot-segment traversal out of health must not be public")
	}
}

func TestCleanAPIPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", "/"},
		{"/api/nodes/", "/api/nodes"},
		{"//api/vault/variables", "/api/vault/variables"},
		{"/api/./vault/decrypt", "/api/vault/decrypt"},
		{"/api/nodes/../vault/variables", "/api/vault/variables"},
		{"//ws", "/ws"},
	}
	for _, tc := range cases {
		if got := cleanAPIPath(tc.raw); got != tc.want {
			t.Errorf("cleanAPIPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
