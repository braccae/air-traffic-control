package smart

import "testing"

func TestRequirements(t *testing.T) {
	req := New().Requirements()

	for _, mgr := range []string{"dnf", "apt", "apk"} {
		pkgs, ok := req.HostPackages[mgr]
		if !ok {
			t.Fatalf("expected host packages for %q, got %v", mgr, req.HostPackages)
		}
		if !containsString(pkgs, "smartmontools") || !containsString(pkgs, "util-linux") {
			t.Errorf("%q packages = %v, want smartmontools and util-linux", mgr, pkgs)
		}
	}
	if !containsString(req.ControllerCollections, "ansible.builtin") {
		t.Errorf("controller collections = %v, want ansible.builtin", req.ControllerCollections)
	}
}

func TestSettingsPage(t *testing.T) {
	page := New().SettingsPage()

	if page.ID != SettingsPageID {
		t.Errorf("settings page ID = %q, want %q", page.ID, SettingsPageID)
	}
	if page.Title == "" {
		t.Error("expected a non-empty settings page title")
	}
	fields := map[string]bool{}
	for _, f := range page.Fields {
		fields[f.Name] = true
	}
	for _, key := range []string{
		FieldDefaultTestType,
		FieldTempWarningCelsius,
		FieldTempCriticalCelsius,
		FieldPollSmartAttributes,
		FieldIgnoreLoopDevices,
	} {
		if !fields[key] {
			t.Errorf("expected settings field %q, got fields %v", key, fields)
		}
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
