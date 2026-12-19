package ansiblebin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunnableAcceptsExecutableWithoutShebang(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "ansible-native")
	writeScript(t, bin, "not a script\x00binary\n")

	if !Runnable(bin) {
		t.Fatalf("expected a native executable without a shebang to be usable")
	}
}

func TestRunnableShebangParsing(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, filepath.Join(dir, "sh"), "#!/bin/sh\n")
	t.Setenv("PATH", dir)

	interpDir := t.TempDir()
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"empty interpreter", "#!/\n", false},
		{"env without command", "#!/usr/bin/env\n", false},
		{"env command missing from PATH", "#!/usr/bin/env definitely-not-a-command\n", false},
		{"env command present on PATH", "#!/usr/bin/env sh\n", true},
		{"no trailing newline", "#!/bin/sh", true},
		{"interpreter is a directory", "#!" + interpDir + "\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "ansible-tool")
			writeScript(t, script, tc.content)
			if got := Runnable(script); got != tc.want {
				t.Fatalf("Runnable(%q) = %v, want %v", tc.content, got, tc.want)
			}
		})
	}
}

func TestRunnableUnreadableExecutable(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "ansible-vault")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o111); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(script, 0o755) })

	// An unprivileged process cannot open an execute-only file, so the
	// shebang cannot be inspected. root bypasses permission bits and can.
	want := os.Geteuid() == 0
	if got := Runnable(script); got != want {
		t.Fatalf("Runnable(execute-only) = %v, want %v", got, want)
	}
}
