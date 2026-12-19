// Package auth implements authentication (OIDC authorization-code flow with a
// local-password fallback) and role-based access control for the Air Traffic
// Control daemon.
//
// Zero-Mock Invariant: every decision here is made from a real session, a real
// signed ID token, or a real password hash. There is no "trust the header"
// shortcut and no synthetic success path. When auth is not configured the
// daemon keeps its historical open behaviour, but as soon as OIDC is enabled or
// a local user exists every /api and /ws request is authenticated.
package auth

import (
	"path"
	"strconv"
	"strings"
)

// Role is an RBAC role. Roles are ordered: admin > operator > viewer.
type Role string

const (
	// RoleViewer can read every page but cannot mutate anything.
	RoleViewer Role = "viewer"
	// RoleOperator can perform day-to-day mutations (terminal, queue,
	// playbooks, node operations) but not security-sensitive administration.
	RoleOperator Role = "operator"
	// RoleAdmin can do everything, including settings, vault and user
	// management.
	RoleAdmin Role = "admin"
)

// rank orders roles from least to most privileged. An unknown role ranks
// below viewer so a bad mapping can never accidentally grant access.
func (r Role) rank() int {
	switch r {
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// Valid reports whether r is one of the three defined roles.
func (r Role) Valid() bool { return r.rank() > 0 }

// AtLeast reports whether r is at least as privileged as min. An invalid r
// never satisfies the check.
func (r Role) AtLeast(min Role) bool { return r.rank() >= min.rank() && r.Valid() }

// ParseRole parses a role name case-insensitively.
func ParseRole(s string) (Role, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(RoleAdmin):
		return RoleAdmin, true
	case string(RoleOperator):
		return RoleOperator, true
	case string(RoleViewer):
		return RoleViewer, true
	}
	return "", false
}

// NormalizeRole parses s and returns fallback when it is empty or unknown.
func NormalizeRole(s string, fallback Role) Role {
	if r, ok := ParseRole(s); ok {
		return r
	}
	return fallback
}

// RoleMapping maps OIDC claim values (typically group names) to roles. The
// most privileged matching role wins, so a user in both an operator and an
// admin group is an admin.
type RoleMapping struct {
	Admin    []string
	Operator []string
	Viewer   []string
	Default  Role
}

// matchPattern reports whether value matches pattern. Patterns support the
// shell-style wildcards understood by path.Match ("*", "?", "[...]"); a pattern
// without wildcards must match exactly (case-insensitively, because directory
// services are not consistent about group-name casing).
func matchPattern(pattern, value string) bool {
	pattern = strings.TrimSpace(pattern)
	value = strings.TrimSpace(value)
	if pattern == "" || value == "" {
		return false
	}
	p := strings.ToLower(pattern)
	v := strings.ToLower(value)
	if !strings.ContainsAny(p, "*?[") {
		return p == v
	}
	ok, err := path.Match(p, v)
	return err == nil && ok
}

// matchAny reports whether value matches any pattern.
func matchAny(patterns []string, value string) bool {
	for _, p := range patterns {
		if matchPattern(p, value) {
			return true
		}
	}
	return false
}

// MapRole resolves the effective role for a set of claim values. A value is
// matched against the admin, operator and viewer patterns in that order; the
// first (most privileged) match wins. When nothing matches, def is returned
// (normalized to viewer when empty or invalid).
func MapRole(values []string, mapping RoleMapping) Role {
	for _, v := range values {
		if matchAny(mapping.Admin, v) {
			return RoleAdmin
		}
	}
	for _, v := range values {
		if matchAny(mapping.Operator, v) {
			return RoleOperator
		}
	}
	for _, v := range values {
		if matchAny(mapping.Viewer, v) {
			return RoleViewer
		}
	}
	def := mapping.Default
	if !def.Valid() {
		def = RoleViewer
	}
	return def
}

// ClaimValues flattens an arbitrary ID-token claim into a list of strings.
// OIDC providers disagree on the shape of group claims: a space-separated
// string, a JSON array of strings, or (rarely) numbers. Every shape is handled
// without inventing values.
func ClaimValues(raw any) []string {
	switch v := raw.(type) {
	case nil:
		return nil
	case string:
		fields := strings.Fields(v)
		if len(fields) == 0 {
			return nil
		}
		return fields
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			switch s := item.(type) {
			case string:
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			case float64:
				out = append(out, strconv.FormatFloat(s, 'f', -1, 64))
			}
		}
		return out
	default:
		return nil
	}
}
