package auth

import (
	"net/http"
	"strings"
)

// publicRoute reports whether an /api route can be reached without a session.
// Only the login surface and the unauthenticated health probe are public;
// everything else fails closed.
func publicRoute(method, path string) bool {
	switch path {
	case "/api/health":
		return method == http.MethodGet || method == http.MethodHead
	case "/api/auth/config", "/api/auth/session":
		return method == http.MethodGet || method == http.MethodHead
	case "/api/auth/local/login", "/api/auth/local/bootstrap",
		"/api/auth/logout":
		return method == http.MethodPost
	case "/api/auth/oidc/login", "/api/auth/oidc/callback":
		return method == http.MethodGet || method == http.MethodHead
	}
	return false
}

// IsPublicRoute reports whether the method/path pair is reachable without a
// session.
func IsPublicRoute(method, path string) bool { return publicRoute(method, path) }

// adminPrefixes are route families that change the daemon's security posture
// or expose stored credentials. They stay admin-only for every method.
var adminPrefixes = []string{
	"/api/auth/users",
	"/api/auth/tokens",
	"/api/webhooks",
	"/api/settings",
	"/api/vault",
	"/api/ansible/config",
	"/api/ansible/collections",
}

// RequiredRole returns the minimum role for a /api request. An empty Role
// means the route is public. Unknown routes get the safe default (viewer for
// reads, operator for mutations) and are answered with 404 by the mux.
func RequiredRole(method, path string) Role {
	if publicRoute(method, path) {
		return ""
	}
	path = "/" + strings.TrimPrefix(path, "/")

	for _, prefix := range adminPrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			// Plugin/settings listings are still readable by viewers so the UI
			// can render, but any write or secret endpoint stays admin.
			if prefix == "/api/settings" && isReadMethod(method) {
				return RoleAdmin
			}
			if prefix == "/api/ansible/collections" && isReadMethod(method) {
				return RoleAdmin
			}
			return RoleAdmin
		}
	}

	// Node lifecycle: adding or removing a host is an admin action. Every
	// other node mutation (packages, services, containers, ...) is operator
	// work and falls through to the default below.
	if path == "/api/nodes" && !isReadMethod(method) {
		return RoleAdmin
	}
	if strings.HasPrefix(path, "/api/nodes/") {
		rest := strings.TrimPrefix(path, "/api/nodes/")
		if rest != "" && !strings.Contains(rest, "/") && !isReadMethod(method) {
			return RoleAdmin
		}
	}

	if isReadMethod(method) {
		return RoleViewer
	}
	return RoleOperator
}

// RequiredWebSocketRole is the minimum role to open /ws at all. Individual
// frames are checked again against the principal's permissions.
func RequiredWebSocketRole() Role { return RoleViewer }
