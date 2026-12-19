package ansiblebin

import (
	"path/filepath"
	"testing"
)

func TestResolvePrefersRunnableVenvBinary(t *testing.T) {
	dir := t.TempDir()
	venvBin := filepath.Join(dir, "venv", "bin")
	target := filepath.Join(venvBin, "ansible-playbook")
	writeScript(t, target, "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", filepath.Join(dir, "empty"))

	if got := Resolve(venvBin, "ansible-playbook"); got != target {
		t.Fatalf("Resolve() = %q, want venv binary %q", got, target)
	}
}

func TestResolveFallsBackToPath(t *testing.T) {
	dir := t.TempDir()
	pathBin := filepath.Join(dir, "pathbin")
	target := filepath.Join(pathBin, "ansible-vault")
	writeScript(t, target, "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", pathBin)

	missingVenv := filepath.Join(dir, "venv", "bin")
	if got := Resolve(missingVenv, "ansible-vault"); got != target {
		t.Fatalf("Resolve() = %q, want PATH binary %q", got, target)
	}
	if got := Resolve("", "ansible-vault"); got != target {
		t.Fatalf("Resolve() with empty venv = %q, want PATH binary %q", got, target)
	}
}

func TestResolveReturnsEmptyWhenBinaryMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	if got := Resolve(filepath.Join(dir, "venv", "bin"), "ansible-missing"); got != "" {
		t.Fatalf("Resolve() = %q, want empty string", got)
	}
}
