package dnf_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/package/dnf"
)

func readUpdates(t *testing.T, output string) map[string]any {
	t.Helper()
	p := dnf.New()
	got, err := p.Read(context.Background(), &fakeRunner{output: output}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read(%q) failed: %v", output, err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}
	return m
}

func TestDnfPlugin_ReadEmptyOutput(t *testing.T) {
	m := readUpdates(t, "")
	if m["updatesCount"] != 0 || m["rebootRequired"] != false {
		t.Errorf("expected no updates and no reboot for empty output, got %+v", m)
	}
	updates, ok := m["updates"].([]dnf.PackageUpdateEntry)
	if !ok || len(updates) != 0 {
		t.Errorf("expected empty update slice, got %#v", m["updates"])
	}
}

func TestDnfPlugin_ReadSkipsBlankAndShortLines(t *testing.T) {
	m := readUpdates(t, "\n   \n\t\njust-a-name\n\ncurl.x86_64 8.9.1-2.fc41 updates\n")

	updates, ok := m["updates"].([]dnf.PackageUpdateEntry)
	if !ok {
		t.Fatalf("expected []PackageUpdateEntry, got %T", m["updates"])
	}
	if len(updates) != 1 {
		t.Fatalf("expected only the well-formed line to be parsed, got %+v", updates)
	}
	if updates[0].Name != "curl" || updates[0].Arch != "x86_64" || updates[0].Repository != "updates" {
		t.Errorf("unexpected parsed entry: %+v", updates[0])
	}
}

func TestDnfPlugin_ReadLeadingIndentedLine(t *testing.T) {
	m := readUpdates(t, "  first-package.noarch 1.0-1 fedora\n")

	updates, ok := m["updates"].([]dnf.PackageUpdateEntry)
	if !ok || len(updates) != 1 {
		t.Fatalf("expected one parsed entry, got %#v", m["updates"])
	}
	if updates[0].Name != "first-package" || updates[0].Arch != "noarch" || updates[0].NewVersion != "1.0-1" {
		t.Errorf("unexpected parsed entry: %+v", updates[0])
	}
}

func TestDnfPlugin_ReadPackageWithoutArchSuffix(t *testing.T) {
	m := readUpdates(t, ".hidden 1.0 repo\ntrailing. 2.0 repo\nplain 3.0 repo\n")

	updates, ok := m["updates"].([]dnf.PackageUpdateEntry)
	if !ok || len(updates) != 3 {
		t.Fatalf("expected three parsed entries, got %#v", m["updates"])
	}
	want := []struct {
		name string
		arch string
	}{
		{".hidden", ""},
		{"trailing.", ""},
		{"plain", ""},
	}
	for i, w := range want {
		if updates[i].Name != w.name || updates[i].Arch != w.arch {
			t.Errorf("entry %d = %+v, want name %q arch %q", i, updates[i], w.name, w.arch)
		}
	}
}

func TestDnfPlugin_ReadIgnoresMetadataAndObsoleting(t *testing.T) {
	m := readUpdates(t, `Last metadata expiration check: 0:01:00 ago on Thu 22 Oct 2026 07:00:00 PM EDT.
Security: kernel-6.11.5-300.fc41.x86_64
curl.x86_64 8.9.1-2.fc41 updates
Obsoleting Packages
obsolete.x86_64 1.0-1.fc41 updates
`)

	updates, ok := m["updates"].([]dnf.PackageUpdateEntry)
	if !ok || len(updates) != 1 {
		t.Fatalf("expected only the update before the obsoleting section, got %#v", m["updates"])
	}
	if updates[0].Name != "curl" {
		t.Errorf("unexpected parsed entry: %+v", updates[0])
	}
	if m["rebootRequired"] != false {
		t.Errorf("expected no reboot requirement, got %v", m["rebootRequired"])
	}
}
