package tailscale

import (
	"os"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestMigrateLegacyStateDirReportsCopyFailure(t *testing.T) {
	withSettingsStore(t)
	legacy := legacyStateDir(t)
	locked := filepath.Join(legacy, "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	cfg := tsnetSettings{StateDir: legacy}
	New().migrateLegacyStateDir(&cfg)

	// A failed copy must not switch the node to a half-migrated directory.
	if cfg.StateDir != legacy {
		t.Fatalf("StateDir = %q, want the legacy %q after a failed copy", cfg.StateDir, legacy)
	}
}

func TestCopyDirReportsUnreadableFile(t *testing.T) {
	src := t.TempDir()
	locked := filepath.Join(src, "secret")
	if err := os.WriteFile(locked, []byte("x"), 0o000); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })

	if err := copyDir(src, filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Fatal("copyDir succeeded although a file could not be read")
	}
}

func TestCopyDirReportsUnwritableTarget(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The destination inherits the source directory mode, which is not
	// writable, so the copied file cannot be created inside it.
	if err := os.Chmod(src, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(src, 0o700) })

	if err := copyDir(src, filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Fatal("copyDir succeeded although the destination is not writable")
	}
}

func TestResetTsnetStateBlankDirIsNoop(t *testing.T) {
	if err := resetTsnetState("   "); err != nil {
		t.Fatalf("resetTsnetState(blank) = %v", err)
	}
}

func TestPersistStateDirWithoutStoreLogsFailure(t *testing.T) {
	previous := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(nil)
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(previous) })

	// No store: the failure is logged, not panicked.
	persistStateDir(t.TempDir())
}
