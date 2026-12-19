package tailscale

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMigrateLegacyStateDirReportsUncreatableTarget covers the fallback to
// ResolveDBPath (no settings store) and the failure to create the new state
// directory: the legacy dir must be left in place so nothing is lost.
func TestMigrateLegacyStateDirReportsUncreatableTarget(t *testing.T) {
	root := t.TempDir()
	// The migration anchors the target next to the resolved database path.
	t.Setenv("ATC_DB_PATH", filepath.Join(root, "hosts-cache.sqlite"))
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	if err := os.MkdirAll("/tmp/opencode", 0o700); err != nil {
		t.Fatalf("ensure /tmp/opencode: %v", err)
	}
	legacy, err := os.MkdirTemp("/tmp/opencode", "atc-legacy-uncreatable-")
	if err != nil {
		t.Fatalf("create legacy dir: %v", err)
	}
	if err := os.RemoveAll(legacy); err != nil {
		t.Fatalf("remove legacy dir: %v", err)
	}

	cfg := tsnetSettings{StateDir: legacy}
	New().migrateLegacyStateDir(&cfg)

	if cfg.StateDir != legacy {
		t.Fatalf("StateDir = %q, want the untouched %q", cfg.StateDir, legacy)
	}
	if _, err := os.Stat(filepath.Join(root, "tsnet")); !os.IsNotExist(err) {
		t.Fatalf("target was created despite an unwritable parent (err=%v)", err)
	}
}
