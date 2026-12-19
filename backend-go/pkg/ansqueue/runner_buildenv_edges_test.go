package ansqueue

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBuildEnvSetsCallbackDirWhenUnset covers the branch where the repo ships a
// callback plugin directory and the parent environment has no override.
func TestBuildEnvSetsCallbackDirWhenUnset(t *testing.T) {
	workdir := t.TempDir()
	callbackDir := filepath.Join(workdir, "ansible", "plugins", "callback")
	if err := os.MkdirAll(callbackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_CALLBACK_PLUGINS", "")

	env := buildEnv(workdir, Options{})
	if got := env["ANSIBLE_CALLBACK_PLUGINS"]; got != callbackDir {
		t.Fatalf("ANSIBLE_CALLBACK_PLUGINS = %q, want %q", got, callbackDir)
	}
	if got := env["ANSIBLE_STDOUT_CALLBACK"]; got != "json" {
		t.Fatalf("ANSIBLE_STDOUT_CALLBACK = %q, want json", got)
	}
}
