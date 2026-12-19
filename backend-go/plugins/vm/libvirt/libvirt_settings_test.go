package libvirt_test

import (
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/plugins/vm/libvirt"
)

func TestLibvirtPlugin_SettingsPage(t *testing.T) {
	p, ok := plugin.Get("vm/libvirt")
	if !ok {
		t.Fatalf("vm/libvirt not registered")
	}

	sp, ok := p.(plugin.SettingsPageProvider)
	if !ok {
		t.Fatalf("vm/libvirt does not implement plugin.SettingsPageProvider")
	}
	page := sp.SettingsPage()
	if page.ID != libvirt.SettingsPageID {
		t.Errorf("expected settings page ID %q, got %q", libvirt.SettingsPageID, page.ID)
	}
	if err := settingsframework.ValidateSchema(page); err != nil {
		t.Fatalf("settings schema is invalid: %v", err)
	}
}

func TestLibvirtPlugin_ConnectURIAndDefaultBridge(t *testing.T) {
	old := plugin.GlobalSettingsStore()
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })
	plugin.SetGlobalSettingsStore(nil)

	if got := libvirt.ConnectURI(); got != libvirt.DefaultConnectURI {
		t.Errorf("expected default connect URI %q, got %q", libvirt.DefaultConnectURI, got)
	}
	if got := libvirt.DefaultBridge(); got != libvirt.DefaultNetworkBridge {
		t.Errorf("expected default bridge %q, got %q", libvirt.DefaultNetworkBridge, got)
	}

	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("failed to open settings store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Save(libvirt.SettingsPageID, map[string]any{
		libvirt.FieldConnectURI:    "qemu:///session",
		libvirt.FieldDefaultBridge: "br-test",
	}); err != nil {
		t.Fatalf("failed to persist settings: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)

	if got := libvirt.ConnectURI(); got != "qemu:///session" {
		t.Errorf("expected persisted connect URI, got %q", got)
	}
	if got := libvirt.DefaultBridge(); got != "br-test" {
		t.Errorf("expected persisted bridge, got %q", got)
	}
}
