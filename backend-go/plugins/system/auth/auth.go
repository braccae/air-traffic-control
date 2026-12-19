// Package auth contributes the datacenter-wide Authentication & RBAC settings
// page. It is a controller-only settings provider: it has no host capability,
// so it never appears as an actionable module on a node.
package auth

import (
	"context"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

const (
	// PluginID is the canonical plugin identifier.
	PluginID = "system/auth"
	// SettingsPageID is the settings page slug shared with pkg/auth.
	SettingsPageID = "auth/oidc"
)

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin contributes the auth settings page.
type Plugin struct{}

// New returns a new auth settings plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns plugin metadata.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "auth",
		Label:       "Authentication & RBAC",
		Icon:        "admin_panel_settings",
		Order:       5,
		Description: "OIDC single sign-on, local login fallback and role mapping",
	}
}

// Compatible reports whether a host can be managed by this plugin. It is a
// controller-only settings provider, so no host is ever targeted.
func (p *Plugin) Compatible(plugin.HostFacts) bool { return false }

// Requirements lists nothing: the plugin runs no host command.
func (p *Plugin) Requirements() plugin.Requirements { return plugin.Requirements{} }

// Probe reports that the plugin is not a host capability.
func (p *Plugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{
		Detected: false,
		Status:   "CONTROLLER",
		Details:  "Configured in Datacenter Settings → Authentication & RBAC",
	}, nil
}

// SettingsPage returns the page schema (datacenter scope).
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

// CategorizedSettingsPage declares the OIDC/RBAC configuration surface. Secret
// material is never a field here: the client secret is referenced by vault
// variable name and resolved by the daemon at login time.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(SettingsPageID, "Authentication & RBAC").
		WithIcon(meta.Icon).
		WithCategory("security").
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("OIDC single sign-on, the local login fallback, and how identity-provider claims map to roles.").
		BoolField("oidcEnabled", "Enable OIDC Login", false,
			settingsframework.WithDescription("Offer single sign-on through the issuer below. Local login remains available as a fallback.")).
		StringField("issuerURL", "OIDC Issuer URL", "",
			settingsframework.WithPlaceholder("https://id.example.com"),
			settingsframework.WithDescription("Issuer base URL; discovery is read from /.well-known/openid-configuration. ATC_OIDC_ISSUER overrides it.")).
		StringField("clientID", "Client ID", "",
			settingsframework.WithDescription("OIDC client identifier registered with the provider. ATC_OIDC_CLIENT_ID overrides it.")).
		StringField("clientSecretVaultVar", "Client Secret Vault Variable", "",
			settingsframework.WithPlaceholder("oidc_client_secret"),
			settingsframework.WithDescription("Name of the Ansible Vault variable holding the client secret. Never enter the secret itself. ATC_OIDC_CLIENT_SECRET overrides it.")).
		StringField("scopes", "Scopes", "openid profile email",
			settingsframework.WithDescription("Space-separated OAuth scopes. openid is always requested.")).
		StringField("roleClaim", "Role Claim", "groups",
			settingsframework.WithDescription("ID-token claim carrying group memberships (string or array).")).
		TextField("adminGroups", "Admin Groups", "",
			settingsframework.WithDescription("Comma-separated group names (wildcards allowed) mapped to admin. Admin can change settings, vault and users.")).
		TextField("operatorGroups", "Operator Groups", "",
			settingsframework.WithDescription("Comma-separated group names mapped to operator. Operator can mutate hosts and open terminals.")).
		TextField("viewerGroups", "Viewer Groups", "",
			settingsframework.WithDescription("Comma-separated group names mapped to viewer. Viewer is read-only.")).
		SelectField("defaultRole", "Default Role", "viewer", []plugin.SettingsFieldOption{
			{Value: "viewer", Label: "Viewer (read-only)"},
			{Value: "operator", Label: "Operator (mutations, terminal)"},
			{Value: "admin", Label: "Admin (full control)"},
		}, settingsframework.WithDescription("Role for authenticated users matching no group. Keep viewer unless every user is trusted.")).
		IntField("sessionTTLHours", "Session Lifetime (hours)", 12,
			settingsframework.WithMinMax(1, 720),
			settingsframework.WithDescription("How long a login lasts before re-authentication. 1–720 hours.")).
		BoolField("localLoginEnabled", "Enable Local Login Fallback", true,
			settingsframework.WithDescription("Keep username/password login available alongside OIDC so a broken identity provider cannot lock the owner out.")).
		StringField("redirectURL", "OIDC Redirect URL", "",
			settingsframework.WithPlaceholder("http://127.0.0.1:18090/api/auth/oidc/callback"),
			settingsframework.WithDescription("Optional explicit callback URL. Set it when running behind a reverse proxy.")).
		BuildCategorized()
}
