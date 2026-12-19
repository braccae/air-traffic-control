package tailscale

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyDirCopiesTree(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "nested", "deeper"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "top.txt"), []byte("top"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "nested", "deeper", "leaf.txt"), []byte("leaf"), 0o640); err != nil {
		t.Fatalf("write: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "copied")
	if err := copyDir(src, dst); err != nil {
		t.Fatalf("copyDir: %v", err)
	}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"top.txt", "top"},
		{"nested/deeper/leaf.txt", "leaf"},
	} {
		raw, err := os.ReadFile(filepath.Join(dst, tc.path))
		if err != nil {
			t.Fatalf("read copied %s: %v", tc.path, err)
		}
		if string(raw) != tc.want {
			t.Fatalf("copied %s = %q, want %q", tc.path, raw, tc.want)
		}
	}
}

func TestCopyDirReportsFailures(t *testing.T) {
	if err := copyDir(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Fatal("copyDir succeeded for a missing source")
	}

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	// The destination's parent is a regular file, so MkdirAll fails.
	if err := copyDir(src, filepath.Join(blocker, "dst")); err == nil {
		t.Fatal("copyDir succeeded with an uncreatable destination")
	}
}

func TestCopyDirReportsUnreadableSubdir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	src := t.TempDir()
	locked := filepath.Join(src, "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(locked, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	if err := copyDir(src, filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Fatal("copyDir succeeded although a subdirectory could not be read")
	}
}

// legacyStateDir creates a /tmp-based state directory with a registration file,
// the layout migrateLegacyStateDir exists to rescue.
func legacyStateDir(t *testing.T) string {
	t.Helper()
	if err := os.MkdirAll("/tmp/opencode", 0o700); err != nil {
		t.Fatalf("ensure /tmp/opencode: %v", err)
	}
	dir, err := os.MkdirTemp("/tmp/opencode", "atc-legacy-tsnet-")
	if err != nil {
		t.Fatalf("create legacy dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, "tailscaled.state"), []byte("node-state"), 0o600); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	return dir
}

func TestMigrateLegacyStateDirCopiesRegistration(t *testing.T) {
	store := withSettingsStore(t)
	legacy := legacyStateDir(t)

	cfg := tsnetSettings{StateDir: legacy}
	New().migrateLegacyStateDir(&cfg)

	want := filepath.Join(filepath.Dir(store.DBPath()), "tsnet")
	if cfg.StateDir != want {
		t.Fatalf("StateDir = %q, want %q", cfg.StateDir, want)
	}
	raw, err := os.ReadFile(filepath.Join(want, "tailscaled.state"))
	if err != nil {
		t.Fatalf("migrated state: %v", err)
	}
	if string(raw) != "node-state" {
		t.Fatalf("migrated state = %q", raw)
	}
	if persisted, _ := store.Value(SettingsPageID, FieldStateDir); persisted != want {
		t.Fatalf("persisted state dir = %q, want %q", persisted, want)
	}
	// The legacy directory is copied, never moved, so a failure cannot lose it.
	if _, err := os.Stat(filepath.Join(legacy, "tailscaled.state")); err != nil {
		t.Fatalf("legacy state was removed: %v", err)
	}
}

func TestMigrateLegacyStateDirSwitchesToExistingTarget(t *testing.T) {
	store := withSettingsStore(t)
	legacy := legacyStateDir(t)
	want := filepath.Join(filepath.Dir(store.DBPath()), "tsnet")
	if err := os.MkdirAll(want, 0o700); err != nil {
		t.Fatalf("seed target: %v", err)
	}

	cfg := tsnetSettings{StateDir: legacy}
	New().migrateLegacyStateDir(&cfg)

	if cfg.StateDir != want {
		t.Fatalf("StateDir = %q, want the existing %q", cfg.StateDir, want)
	}
	if persisted, _ := store.Value(SettingsPageID, FieldStateDir); persisted != want {
		t.Fatalf("persisted state dir = %q", persisted)
	}
}

func TestMigrateLegacyStateDirCreatesTargetWithoutSource(t *testing.T) {
	store := withSettingsStore(t)
	if err := os.MkdirAll("/tmp/opencode", 0o700); err != nil {
		t.Fatalf("ensure /tmp/opencode: %v", err)
	}
	missing, err := os.MkdirTemp("/tmp/opencode", "atc-legacy-missing-")
	if err != nil {
		t.Fatalf("create scratch: %v", err)
	}
	if err := os.RemoveAll(missing); err != nil {
		t.Fatalf("remove scratch: %v", err)
	}

	cfg := tsnetSettings{StateDir: missing}
	New().migrateLegacyStateDir(&cfg)

	want := filepath.Join(filepath.Dir(store.DBPath()), "tsnet")
	if cfg.StateDir != want {
		t.Fatalf("StateDir = %q, want %q", cfg.StateDir, want)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Fatalf("target was not created: %v", err)
	}
}

func TestMigrateLegacyStateDirPersistsNormalizedRelativePath(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldStateDir: "relative/tsnet"}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Normalization is asserted directly. Under go test the cwd is the package
	// directory, which may itself live under /tmp (a worktree or CI container),
	// and migrateLegacyStateDir treats every /tmp path as a legacy directory.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	absolute := filepath.Join(cwd, "relative", "tsnet")
	if got := absoluteStateDir("relative/tsnet"); got != absolute {
		t.Fatalf("absoluteStateDir(%q) = %q, want %q", "relative/tsnet", got, absolute)
	}

	// Persistence is exercised with an explicit non-/tmp absolute directory so
	// the legacy migration branch cannot rewrite it from any checkout location.
	stateDir := filepath.Join(string(filepath.Separator), "var", "lib", "atc", "tsnet")
	cfg := tsnetSettings{StateDir: stateDir}

	New().migrateLegacyStateDir(&cfg)

	if persisted, _ := store.Value(SettingsPageID, FieldStateDir); persisted != stateDir {
		t.Fatalf("persisted state dir = %q, want the normalized absolute %q", persisted, stateDir)
	}
	if cfg.StateDir != stateDir {
		t.Fatalf("StateDir = %q, want %q", cfg.StateDir, stateDir)
	}
}
