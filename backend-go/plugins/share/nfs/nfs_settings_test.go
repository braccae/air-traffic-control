package nfs_test

import (
	"path/filepath"
	"reflect"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	nfs "air-traffic-control/backend/plugins/share/nfs"
)

// registeredPlugin returns the share/nfs instance held by the global plugin
// registry, which is the same instance the daemon resolves at runtime.
func registeredPlugin(t *testing.T) *nfs.Plugin {
	t.Helper()
	p, ok := plugin.Get(nfs.SettingsPageID)
	if !ok {
		t.Fatalf("%s plugin not registered", nfs.SettingsPageID)
	}
	typed, ok := p.(*nfs.Plugin)
	if !ok {
		t.Fatalf("registered %s plugin has type %T, want *nfs.Plugin", nfs.SettingsPageID, p)
	}
	return typed
}

func settingsField(t *testing.T, page plugin.SettingsPage, name string) plugin.SettingsField {
	t.Helper()
	for _, f := range page.Fields {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("settings field %q not declared on page %q", name, page.ID)
	return plugin.SettingsField{}
}

// installSettingsStore wires a temporary SQLite settings store as the
// process-wide store and restores the previous one when the test ends.
func installSettingsStore(t *testing.T) *plugin.SettingsStore {
	t.Helper()
	previous := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore() error = %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(previous)
		_ = store.Close()
	})
	return store
}

func TestSettingsPage_LegacyGetterMatchesCategorizedPage(t *testing.T) {
	p := registeredPlugin(t)

	legacy := p.SettingsPage()
	categorized := p.CategorizedSettingsPage().SettingsPage
	if !reflect.DeepEqual(legacy, categorized) {
		t.Errorf("SettingsPage() = %+v, want the categorized page %+v", legacy, categorized)
	}
	if legacy.ID != nfs.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", legacy.ID, nfs.SettingsPageID)
	}
}

func TestCategorizedSettingsPage_Defaults(t *testing.T) {
	p := registeredPlugin(t)
	page := p.CategorizedSettingsPage()

	if page.ID != nfs.SettingsPageID {
		t.Errorf("page ID = %q, want %q", page.ID, nfs.SettingsPageID)
	}
	if page.Title != "NFS Shares Defaults" {
		t.Errorf("page Title = %q, want %q", page.Title, "NFS Shares Defaults")
	}
	if page.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("page Scope = %q, want %q", page.Scope, newapi.SettingsScopeDatacenter)
	}
	if page.Category != string(plugin.KindShare) {
		t.Errorf("page Category = %q, want %q", page.Category, plugin.KindShare)
	}
	if page.Icon != p.Meta().Icon || page.Order != p.Meta().Order {
		t.Errorf("page icon/order = %q/%d, want %q/%d", page.Icon, page.Order, p.Meta().Icon, p.Meta().Order)
	}

	defaults := []struct {
		name string
		typ  plugin.SettingsFieldType
		def  any
	}{
		{"defaultPath", plugin.SettingsFieldString, nfs.DefaultExportPath},
		{"defaultClient", plugin.SettingsFieldString, nfs.DefaultExportClient},
		{"defaultOptions", plugin.SettingsFieldString, nfs.DefaultExportOptions},
		{"nfsVersion", plugin.SettingsFieldSelect, "4"},
		{"rootSquash", plugin.SettingsFieldBool, true},
	}
	for _, tc := range defaults {
		f := settingsField(t, page.SettingsPage, tc.name)
		if f.Type != tc.typ {
			t.Errorf("field %q type = %q, want %q", tc.name, f.Type, tc.typ)
		}
		if f.Default != tc.def {
			t.Errorf("field %q default = %v, want %v", tc.name, f.Default, tc.def)
		}
	}

	version := settingsField(t, page.SettingsPage, "nfsVersion")
	if len(version.Options) != 2 || version.Options[0].Value != "4" || version.Options[1].Value != "3" {
		t.Errorf("nfsVersion options = %+v, want values 4 and 3", version.Options)
	}
}

func TestCompile_UsesPersistedSettingsDefaults(t *testing.T) {
	store := installSettingsStore(t)
	p := registeredPlugin(t)

	if err := store.Save(nfs.SettingsPageID, map[string]any{
		"defaultPath":    "/srv/nfs",
		"defaultClient":  "10.0.0.0/8",
		"defaultOptions": "ro,async",
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	task, err := p.Compile(plugin.HostFacts{NodeID: "node1"}, "export", nil)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if got, want := task.Steps[0].Params["line"], "/srv/nfs 10.0.0.0/8(ro,async)"; got != want {
		t.Errorf("export line = %v, want %q from persisted settings", got, want)
	}

	// Whitespace-only stored values count as unset and fall back to constants.
	if err := store.Save(nfs.SettingsPageID, map[string]any{
		"defaultPath":    "   ",
		"defaultClient":  "\t",
		"defaultOptions": " ",
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	task, err = p.Compile(plugin.HostFacts{NodeID: "node1"}, "export", nil)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if got, want := task.Steps[0].Params["line"], "/export *(rw,sync,no_subtree_check)"; got != want {
		t.Errorf("export line = %v, want %q when stored settings are blank", got, want)
	}
}
