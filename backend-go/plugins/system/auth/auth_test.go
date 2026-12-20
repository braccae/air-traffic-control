package auth_test

import (
	"context"
	"reflect"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/plugins/system/auth"
)

// wantField is the expected schema of one settings field, in page order.
type wantField struct {
	name        string
	label       string
	typ         plugin.SettingsFieldType
	def         any
	placeholder string
}

func TestNewReturnsSettingsPlugin(t *testing.T) {
	p := auth.New()
	if p == nil {
		t.Fatal("New() returned nil")
	}
	// Compile-time interface guarantees, asserted here so a regression that
	// drops one of them fails this package's tests too.
	var _ plugin.Plugin = p
	var _ plugin.SettingsPageProvider = p
	var _ newapi.CategorizedSettingsProvider = p
}

func TestConstants(t *testing.T) {
	if auth.PluginID != "system/auth" {
		t.Errorf("PluginID = %q, want system/auth", auth.PluginID)
	}
	if auth.SettingsPageID != "auth/oidc" {
		t.Errorf("SettingsPageID = %q, want auth/oidc", auth.SettingsPageID)
	}
}

func TestMeta(t *testing.T) {
	want := plugin.Meta{
		ID:          "system/auth",
		Kind:        plugin.KindSystem,
		Name:        "auth",
		Label:       "Authentication & RBAC",
		Icon:        "admin_panel_settings",
		Order:       5,
		Description: "OIDC single sign-on, local login fallback and role mapping",
	}
	if got := auth.New().Meta(); got != want {
		t.Errorf("Meta() = %+v, want %+v", got, want)
	}
}

func TestCompatibleIsAlwaysFalse(t *testing.T) {
	p := auth.New()
	hosts := []plugin.HostFacts{
		{},
		{OSFamily: "linux"},
		{OSFamily: "windows", HostRoute: "100.64.0.10"},
		{OSFamily: "linux", ActiveConnection: "connection/ssh", ActiveElevation: "elevation/sudo", ActivePackage: "package/dnf"},
		{OSFamily: "freebsd", Overrides: map[string]string{"connection": "connection/tailscale"}},
	}
	for _, h := range hosts {
		if p.Compatible(h) {
			t.Errorf("Compatible(%+v) = true, want false for a controller-only settings provider", h)
		}
	}
}

func TestRequirementsIsEmpty(t *testing.T) {
	req := auth.New().Requirements()
	if len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Errorf("Requirements() = %+v, want no host packages and no controller collections", req)
	}
}

func TestProbeReportsController(t *testing.T) {
	det, err := auth.New().Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() unexpected error: %v", err)
	}
	want := plugin.Detection{
		Detected: false,
		Status:   "CONTROLLER",
		Details:  "Configured in Datacenter Settings → Authentication & RBAC",
	}
	if det != want {
		t.Errorf("Probe() = %+v, want %+v", det, want)
	}
}

func TestSettingsPageEqualsCategorizedPage(t *testing.T) {
	p := auth.New()
	legacy := p.SettingsPage()
	categorized := p.CategorizedSettingsPage().SettingsPage
	if !reflect.DeepEqual(legacy, categorized) {
		t.Errorf("SettingsPage() = %+v, want CategorizedSettingsPage().SettingsPage = %+v", legacy, categorized)
	}
}

func TestCategorizedSettingsPageMetadata(t *testing.T) {
	p := auth.New()
	meta := p.Meta()
	cat := p.CategorizedSettingsPage()

	if cat.ID != "auth/oidc" {
		t.Errorf("ID = %q, want auth/oidc", cat.ID)
	}
	if cat.ID != auth.SettingsPageID {
		t.Errorf("ID = %q, want SettingsPageID = %q", cat.ID, auth.SettingsPageID)
	}
	if cat.Title != "Authentication & RBAC" {
		t.Errorf("Title = %q, want Authentication & RBAC", cat.Title)
	}
	if cat.Icon != meta.Icon {
		t.Errorf("Icon = %q, want Meta().Icon = %q", cat.Icon, meta.Icon)
	}
	if cat.Category != "security" {
		t.Errorf("Category = %q, want security", cat.Category)
	}
	if cat.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("Scope = %q, want %q", cat.Scope, newapi.SettingsScopeDatacenter)
	}
	if cat.Order != meta.Order {
		t.Errorf("Order = %d, want Meta().Order = %d", cat.Order, meta.Order)
	}
	if cat.Description == "" {
		t.Error("Description is empty")
	}
	if err := settingsframework.ValidateSchema(cat.SettingsPage); err != nil {
		t.Errorf("ValidateSchema() = %v, want nil", err)
	}
	if err := newapi.ValidateCategorizedSettingsPage(cat); err != nil {
		t.Errorf("ValidateCategorizedSettingsPage() = %v, want nil", err)
	}
}

func TestCategorizedSettingsPageFields(t *testing.T) {
	fields := auth.New().CategorizedSettingsPage().Fields

	want := []wantField{
		{name: "oidcEnabled", label: "Enable OIDC Login", typ: plugin.SettingsFieldBool, def: false},
		{name: "issuerURL", label: "OIDC Issuer URL", typ: plugin.SettingsFieldString, def: nil, placeholder: "https://id.example.com"},
		{name: "clientID", label: "Client ID", typ: plugin.SettingsFieldString, def: nil},
		{name: "clientSecretVaultVar", label: "Client Secret Vault Variable", typ: plugin.SettingsFieldString, def: nil, placeholder: "oidc_client_secret"},
		{name: "scopes", label: "Scopes", typ: plugin.SettingsFieldString, def: "openid profile email"},
		{name: "roleClaim", label: "Role Claim", typ: plugin.SettingsFieldString, def: "groups"},
		{name: "adminGroups", label: "Admin Groups", typ: plugin.SettingsFieldText, def: nil},
		{name: "operatorGroups", label: "Operator Groups", typ: plugin.SettingsFieldText, def: nil},
		{name: "viewerGroups", label: "Viewer Groups", typ: plugin.SettingsFieldText, def: nil},
		{name: "defaultRole", label: "Default Role", typ: plugin.SettingsFieldSelect, def: "viewer"},
		{name: "sessionTTLHours", label: "Session Lifetime (hours)", typ: plugin.SettingsFieldInt, def: 12},
		{name: "localLoginEnabled", label: "Enable Local Login Fallback", typ: plugin.SettingsFieldBool, def: true},
		{name: "redirectURL", label: "OIDC Redirect URL", typ: plugin.SettingsFieldString, def: nil, placeholder: "http://127.0.0.1:18090/api/auth/oidc/callback"},
	}

	if len(fields) != len(want) {
		t.Fatalf("fields = %d, want %d: %+v", len(fields), len(want), fields)
	}
	for i, w := range want {
		f := fields[i]
		if f.Name != w.name {
			t.Errorf("fields[%d].Name = %q, want %q (page order)", i, f.Name, w.name)
			continue
		}
		if f.Label != w.label {
			t.Errorf("%s: Label = %q, want %q", w.name, f.Label, w.label)
		}
		if f.Type != w.typ {
			t.Errorf("%s: Type = %q, want %q", w.name, f.Type, w.typ)
		}
		if !reflect.DeepEqual(f.Default, w.def) {
			t.Errorf("%s: Default = %#v, want %#v", w.name, f.Default, w.def)
		}
		if f.Placeholder != w.placeholder {
			t.Errorf("%s: Placeholder = %q, want %q", w.name, f.Placeholder, w.placeholder)
		}
		if f.Description == "" {
			t.Errorf("%s: Description is empty", w.name)
		}
		if f.Required {
			t.Errorf("%s: Required = true, want every field optional", w.name)
		}
		if w.typ != plugin.SettingsFieldSelect && len(f.Options) != 0 {
			t.Errorf("%s: Options = %+v, want none for a non-select field", w.name, f.Options)
		}
	}
}

func TestCategorizedSettingsPageFieldConstraints(t *testing.T) {
	byName := make(map[string]plugin.SettingsField)
	for _, f := range auth.New().CategorizedSettingsPage().Fields {
		byName[f.Name] = f
	}

	ttl, ok := byName["sessionTTLHours"]
	if !ok {
		t.Fatal("sessionTTLHours field is missing")
	}
	if ttl.Min == nil || *ttl.Min != 1 {
		t.Errorf("sessionTTLHours Min = %v, want 1", ttl.Min)
	}
	if ttl.Max == nil || *ttl.Max != 720 {
		t.Errorf("sessionTTLHours Max = %v, want 720", ttl.Max)
	}

	role, ok := byName["defaultRole"]
	if !ok {
		t.Fatal("defaultRole field is missing")
	}
	wantOptions := []plugin.SettingsFieldOption{
		{Value: "viewer", Label: "Viewer (read-only)"},
		{Value: "operator", Label: "Operator (mutations, terminal)"},
		{Value: "admin", Label: "Admin (full control)"},
	}
	if !reflect.DeepEqual(role.Options, wantOptions) {
		t.Errorf("defaultRole Options = %+v, want %+v", role.Options, wantOptions)
	}
}

// TestNoSecretFieldAndVaultVariableReference enforces the Secret Protection
// Invariant for this page: the OIDC client secret is only ever referenced by
// the name of its vault variable, never carried as a secret field.
func TestNoSecretFieldAndVaultVariableReference(t *testing.T) {
	var found bool
	for _, f := range auth.New().SettingsPage().Fields {
		if plugin.IsSecretField(f) {
			t.Errorf("field %q stores secret material: %+v", f.Name, f)
		}
		if f.Name == "clientSecretVaultVar" {
			found = true
			if f.Type != plugin.SettingsFieldString {
				t.Errorf("clientSecretVaultVar Type = %q, want plain string", f.Type)
			}
			if f.Secret {
				t.Error("clientSecretVaultVar must not be flagged as a secret field")
			}
		}
	}
	if !found {
		t.Fatal("clientSecretVaultVar field is missing")
	}
}
