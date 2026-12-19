package ansibleapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRemoveGalaxyCollectionGuards covers the two defensive branches of the
// removal loop: a collection path equal to the filesystem root is skipped by
// the prefix guard, and a target whose parent is read-only surfaces a removal
// error instead of being silently ignored.
func TestRemoveGalaxyCollectionGuards(t *testing.T) {
	t.Run("root path is skipped", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		galaxyDir := writeFakeGalaxy(t, `if [ "$2" = "list" ]; then
  printf '%s' '{"/":{"acme.widgets":{"version":"1.0.0"}}}'
  exit 0
fi
exit 1`)
		t.Setenv("PATH", galaxyDir)

		if _, err := RemoveGalaxyCollection(t.TempDir(), "acme.widgets"); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Fatalf("RemoveGalaxyCollection() error = %v, want not-installed", err)
		}
	})

	t.Run("removal error surfaces", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		base := t.TempDir()
		galaxyDir := writeFakeGalaxy(t, fmt.Sprintf(`if [ "$2" = "list" ]; then
  printf '%%s' '{"%s":{"acme.widgets":{"version":"1.0.0"}}}'
  exit 0
fi
exit 1`, base))
		t.Setenv("PATH", galaxyDir)

		namespace := filepath.Join(base, "acme")
		if err := os.MkdirAll(filepath.Join(namespace, "widgets"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Chmod(namespace, 0o555); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(namespace, 0o755) })

		if _, err := RemoveGalaxyCollection(t.TempDir(), "acme.widgets"); err == nil || !strings.Contains(err.Error(), "failed to remove") {
			t.Fatalf("RemoveGalaxyCollection() error = %v, want a removal failure", err)
		}
	})
}
