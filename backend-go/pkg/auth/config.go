package auth

import (
	"os"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

const (
	// SettingsPageID is the settings page that owns OIDC/RBAC configuration.
	SettingsPageID = "auth/oidc"

	// DefaultSessionTTL bounds how long a login lasts when nothing else is
	// configured. Sessions are server-side rows, so lowering it takes effect
	// for new logins immediately.
	DefaultSessionTTL = 12 * time.Hour
	// MaxSessionTTL caps the configurable lifetime so a typo cannot create a
	// session that effectively never expires.
	MaxSessionTTL = 30 * 24 * time.Hour

	// DefaultRoleClaim is the claim most identity providers use for groups.
	DefaultRoleClaim = "groups"
	// DefaultScopes cover identity, profile and the groups/email claims.
	DefaultScopes = "openid profile email"

	// SessionCookieName is the HttpOnly session cookie.
	SessionCookieName = "atc_session"

	// EnvOIDCIssuer, EnvOIDCClientID and EnvOIDCClientSecret override the
	// persisted settings. The secret is read from the environment so an
	// operator can keep it out of SQLite entirely.
	EnvOIDCIssuer       = "ATC_OIDC_ISSUER"
	EnvOIDCClientID     = "ATC_OIDC_CLIENT_ID"
	EnvOIDCClientSecret = "ATC_OIDC_CLIENT_SECRET"
	// EnvAuthDisabled is the documented emergency override. When set to a
	// truthy value the daemon runs open exactly like before auth existed.
	EnvAuthDisabled = "ATC_AUTH_DISABLED"
	// EnvAdminPassword bootstraps the first local admin user (hashed on read,
	// never persisted in plaintext). EnvAdminPasswordFile reads it from a file
	// instead.
	EnvAdminPassword     = "ATC_ADMIN_PASSWORD"
	EnvAdminPasswordFile = "ATC_ADMIN_PASSWORD_FILE"
)

// Config is the effective authentication configuration.
type Config struct {
	OIDCEnabled          bool
	IssuerURL            string
	ClientID             string
	ClientSecretVaultVar string
	Scopes               string
	RoleClaim            string
	AdminGroups          []string
	OperatorGroups       []string
	ViewerGroups         []string
	DefaultRole          Role
	SessionTTL           time.Duration
	LocalLoginEnabled    bool
	RedirectURL          string
}

// OIDCReady reports whether OIDC login can actually be offered: the feature is
// enabled and the mandatory issuer/client id are present. Client secret
// presence is checked when the token exchange runs, because it may come from
// the vault at request time.
func (c Config) OIDCReady() bool {
	return c.OIDCEnabled && strings.TrimSpace(c.IssuerURL) != "" && strings.TrimSpace(c.ClientID) != ""
}

// ScopesList splits the configured scope string, always ensuring "openid".
func (c Config) ScopesList() []string {
	fields := strings.Fields(c.Scopes)
	if len(fields) == 0 {
		fields = strings.Fields(DefaultScopes)
	}
	for _, f := range fields {
		if f == "openid" {
			return fields
		}
	}
	return append([]string{"openid"}, fields...)
}

// Mapping returns the claim-to-role mapping.
func (c Config) Mapping() RoleMapping {
	return RoleMapping{
		Admin:    c.AdminGroups,
		Operator: c.OperatorGroups,
		Viewer:   c.ViewerGroups,
		Default:  c.DefaultRole,
	}
}

// EffectiveTTL returns the configured session lifetime inside the allowed
// bounds.
func (c Config) EffectiveTTL() time.Duration {
	ttl := c.SessionTTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	if ttl > MaxSessionTTL {
		ttl = MaxSessionTTL
	}
	return ttl
}

// Redacted returns a log-safe view: it contains no secret material at all (the
// client secret is only ever referenced by vault variable name).
func (c Config) Redacted() map[string]any {
	return map[string]any{
		"oidcEnabled":          c.OIDCEnabled,
		"issuerURL":            c.IssuerURL,
		"clientID":             c.ClientID,
		"clientSecretVaultVar": c.ClientSecretVaultVar,
		"scopes":               c.Scopes,
		"roleClaim":            c.RoleClaim,
		"defaultRole":          string(c.DefaultRole),
		"sessionTTL":           c.EffectiveTTL().String(),
		"localLoginEnabled":    c.LocalLoginEnabled,
	}
}

// LoadConfig reads the persisted settings page and applies environment
// overrides. A nil or unbacked store simply yields the defaults.
func LoadConfig(store *settingsframework.StoreAdapter) Config {
	cfg := Config{
		Scopes:            DefaultScopes,
		RoleClaim:         DefaultRoleClaim,
		DefaultRole:       RoleViewer,
		SessionTTL:        DefaultSessionTTL,
		LocalLoginEnabled: true,
	}
	if store != nil {
		cfg.OIDCEnabled = store.BoolOrDefault(SettingsPageID, "oidcEnabled", false)
		cfg.IssuerURL = store.StringOrDefault(SettingsPageID, "issuerURL", "")
		cfg.ClientID = store.StringOrDefault(SettingsPageID, "clientID", "")
		cfg.ClientSecretVaultVar = store.StringOrDefault(SettingsPageID, "clientSecretVaultVar", "")
		cfg.Scopes = store.StringOrDefault(SettingsPageID, "scopes", DefaultScopes)
		cfg.RoleClaim = store.StringOrDefault(SettingsPageID, "roleClaim", DefaultRoleClaim)
		cfg.AdminGroups = SplitGroupList(store.StringOrDefault(SettingsPageID, "adminGroups", ""))
		cfg.OperatorGroups = SplitGroupList(store.StringOrDefault(SettingsPageID, "operatorGroups", ""))
		cfg.ViewerGroups = SplitGroupList(store.StringOrDefault(SettingsPageID, "viewerGroups", ""))
		cfg.DefaultRole = NormalizeRole(store.StringOrDefault(SettingsPageID, "defaultRole", string(RoleViewer)), RoleViewer)
		cfg.SessionTTL = time.Duration(store.IntOrDefault(SettingsPageID, "sessionTTLHours", int(DefaultSessionTTL/time.Hour))) * time.Hour
		cfg.LocalLoginEnabled = store.BoolOrDefault(SettingsPageID, "localLoginEnabled", true)
		cfg.RedirectURL = store.StringOrDefault(SettingsPageID, "redirectURL", "")
	}
	if v := strings.TrimSpace(os.Getenv(EnvOIDCIssuer)); v != "" {
		cfg.IssuerURL = v
	}
	if v := strings.TrimSpace(os.Getenv(EnvOIDCClientID)); v != "" {
		cfg.ClientID = v
	}
	return cfg
}

// SplitGroupList splits a comma/newline separated group list.
func SplitGroupList(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == ';'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// authDisabledByEnv reports the emergency override.
func authDisabledByEnv() bool {
	v := strings.TrimSpace(os.Getenv(EnvAuthDisabled))
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	return err == nil && b
}

// envAdminPassword returns the bootstrap password from the environment or the
// file named by ATC_ADMIN_PASSWORD_FILE. The value is never logged.
func envAdminPassword() string {
	if v := os.Getenv(EnvAdminPassword); v != "" {
		return v
	}
	if path := strings.TrimSpace(os.Getenv(EnvAdminPasswordFile)); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return strings.TrimRight(string(data), "\r\n")
	}
	return ""
}
