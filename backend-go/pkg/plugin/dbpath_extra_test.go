package plugin_test

import (
	"os"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// When no repo-root or explicit DB exists, resolution first accepts the
// CWD-relative inventory and only then walks upward to find it.
func TestResolveDBPathRelativeAndWalkUp(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "hosts-cache.sqlite"), nil, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("ATC_DB_PATH", "")

	t.Chdir(root)
	if got, want := plugin.ResolveDBPath(""), filepath.Join("data", "hosts-cache.sqlite"); got != want {
		t.Fatalf("ResolveDBPath() from root = %q, want %q", got, want)
	}

	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Chdir(sub)
	if got, want := plugin.ResolveDBPath(""), filepath.Join(root, "data", "hosts-cache.sqlite"); got != want {
		t.Fatalf("ResolveDBPath() from subdir = %q, want %q", got, want)
	}
}
