package collections

import (
	"context"
	"strings"
	"testing"
)

// TestRefreshReusesTheCachedInstalledSet covers the fast path in refresh: a
// second Ensure inside extraInstallTTL must not shell out to ansible-galaxy.
func TestRefreshReusesTheCachedInstalledSet(t *testing.T) {
	m := New(t.TempDir())
	listCalls := 0
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			listCalls++
			return `{"p":{"community.general":{"version":"13.5.0"}}}`, nil
		}
		return "", nil
	})

	if installed := m.Ensure(context.Background(), []string{CommunityGeneral}, "first"); len(installed) != 0 {
		t.Fatalf("general is already installed: %v", installed)
	}
	m.Ensure(context.Background(), []string{CommunityDocker}, "second")

	if listCalls != 1 {
		t.Fatalf("the installed set must be cached inside the TTL, got %d list calls", listCalls)
	}
}

// TestGalaxySurfacesAMissingBinary covers the galaxyBin error path inside
// galaxy() when no runner seam is installed.
func TestGalaxySurfacesAMissingBinary(t *testing.T) {
	t.Setenv("ANSIBLE_VENV_PATH", "")
	t.Setenv("PATH", t.TempDir())

	_, err := New(t.TempDir()).Installed(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ansible-galaxy not found") {
		t.Fatalf("Installed() error = %v, want the missing binary error", err)
	}
}
