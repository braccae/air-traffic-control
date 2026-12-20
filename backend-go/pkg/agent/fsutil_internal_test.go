package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFileAtomicWritesContentAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-state.json")
	data := []byte(`{"host":"node-a"}`)

	if err := writeFileAtomic(path, data, 0o600); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("content = %q, want %q", got, data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %o, want 600", perm)
	}
	// The temporary file is renamed, never left behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "agent-state.json" {
		t.Fatalf("directory entries = %v, want only the target file", entries)
	}
}

func TestWriteFileAtomicMissingParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "file")
	err := writeFileAtomic(path, []byte("data"), 0o600)
	if err == nil || !strings.Contains(err.Error(), "create temp file") {
		t.Fatalf("writeFileAtomic into a missing directory = %v, want the CreateTemp error", err)
	}
}

func TestWriteFileAtomicRenameOntoDirectory(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	err := writeFileAtomic(target, []byte("data"), 0o600)
	if err == nil || !strings.Contains(err.Error(), "rename") {
		t.Fatalf("writeFileAtomic onto a directory = %v, want the rename error", err)
	}
	// The failed write must not leave its temporary file behind.
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("read dir: %v", readErr)
	}
	if len(entries) != 1 || entries[0].Name() != "target" {
		t.Fatalf("directory entries = %v, want only the target directory", entries)
	}
}

func TestReadFileIfExists(t *testing.T) {
	dir := t.TempDir()

	data, ok, err := readFileIfExists(filepath.Join(dir, "missing"))
	if data != nil || ok || err != nil {
		t.Fatalf("missing file = (%q, %v, %v), want (nil, false, nil)", data, ok, err)
	}

	path := filepath.Join(dir, "present")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	data, ok, err = readFileIfExists(path)
	if err != nil || !ok || string(data) != "payload" {
		t.Fatalf("present file = (%q, %v, %v), want (payload, true, nil)", data, ok, err)
	}

	// readFileIfExists only tolerates "not exist"; a directory is a real error.
	if _, ok, err := readFileIfExists(dir); ok || err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("directory = (%v, %v), want ok=false and an is-a-directory error", ok, err)
	}
}
