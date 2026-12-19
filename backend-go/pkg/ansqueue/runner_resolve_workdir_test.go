package ansqueue

import (
	"os"
	"path/filepath"
	"testing"
)

// TestResolveWorkDirFindsRepoRoot walks up from a nested directory to the
// nearest ancestor carrying ansible/playbooks.
func TestResolveWorkDirFindsRepoRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "ansible", "playbooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)

	got := ResolveWorkDir()
	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	gotResolved, err := filepath.EvalSymlinks(got)
	if err != nil {
		t.Fatal(err)
	}
	if gotResolved != want {
		t.Fatalf("ResolveWorkDir() = %q, want %q", gotResolved, want)
	}
}

// TestResolveWorkDirWithoutAnsibleReturnsCwd covers the loop walking all the
// way to the filesystem root and falling back to the working directory.
func TestResolveWorkDirWithoutAnsibleReturnsCwd(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	got, err := filepath.EvalSymlinks(ResolveWorkDir())
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("ResolveWorkDir() = %q, want the working directory %q", got, want)
	}
}

// TestResolveWorkDirReportsGetwdError removes the working directory so
// os.Getwd fails and the documented "." fallback is returned.
func TestResolveWorkDirReportsGetwdError(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if got := ResolveWorkDir(); got != "." {
		t.Fatalf("ResolveWorkDir() with a deleted cwd = %q, want %q", got, ".")
	}
}
