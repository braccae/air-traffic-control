package sshca

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// authorityLineFor builds a trust line for pattern from a fresh CA.
func authorityLineFor(t *testing.T, pattern string) string {
	t.Helper()
	ca, _ := newCA(t, fixedOptions())
	return ca.KnownHostsAuthorityLine(pattern)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestEnsureKnownHostsLineCreatesFile(t *testing.T) {
	line := authorityLineFor(t, "*.home")
	file := filepath.Join(t.TempDir(), ".ssh", "known_hosts")

	added, err := EnsureKnownHostsLine(file, line)
	if err != nil || !added {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want true, nil", added, err)
	}
	if got := readFile(t, file); got != line+"\n" {
		t.Fatalf("file = %q, want %q", got, line+"\n")
	}
	dirInfo, err := os.Stat(filepath.Dir(file))
	if err != nil {
		t.Fatalf("stat directory: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %04o, want 0700", got)
	}
	fileInfo, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %04o, want 0600", got)
	}
}

func TestEnsureKnownHostsLineIsIdempotent(t *testing.T) {
	line := authorityLineFor(t, "*.home")
	file := filepath.Join(t.TempDir(), "known_hosts")
	for i, want := range []bool{true, false} {
		added, err := EnsureKnownHostsLine(file, line)
		if err != nil || added != want {
			t.Fatalf("call %d = added %v, err %v; want %v, nil", i+1, added, err, want)
		}
	}
	if got := strings.Count(readFile(t, file), "\n"); got != 1 {
		t.Fatalf("file has %d lines, want exactly 1", got)
	}
}

func TestEnsureKnownHostsLinePreservesExistingContent(t *testing.T) {
	line := authorityLineFor(t, "*.home")
	file := filepath.Join(t.TempDir(), "known_hosts")
	existing := "host.example ssh-ed25519 AAAA\r\n# an operator comment"
	if err := os.WriteFile(file, []byte(existing), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	added, err := EnsureKnownHostsLine(file, line)
	if err != nil || !added {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want true, nil", added, err)
	}
	if got, want := readFile(t, file), existing+"\n"+line+"\n"; got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

func TestEnsureKnownHostsLineTrustsAnotherPattern(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	first, second := ca.KnownHostsAuthorityLine("*.home"), ca.KnownHostsAuthorityLine("*.lab")
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(first+"\n"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	added, err := EnsureKnownHostsLine(file, second)
	if err != nil || !added {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want true, nil", added, err)
	}
	got := readFile(t, file)
	if !strings.Contains(got, first+"\n") || !strings.Contains(got, second+"\n") {
		t.Fatalf("file = %q, want both trust lines", got)
	}
}

func TestEnsureKnownHostsLineRefusesConflictingAuthority(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	other := authorityLineFor(t, "*.home")
	if err := os.WriteFile(file, []byte(other+"\n"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	line := authorityLineFor(t, "*.home")

	added, err := EnsureKnownHostsLine(file, line)
	if added || !errors.Is(err, ErrConflictingAuthority) {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, ErrConflictingAuthority", added, err)
	}
	if !strings.Contains(err.Error(), "*.home") {
		t.Fatalf("error %q does not name the pattern", err)
	}
	if got := readFile(t, file); got != other+"\n" {
		t.Fatalf("conflicting file changed to %q", got)
	}
}

func TestEnsureKnownHostsLineTrustsSameAuthority(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	line := ca.KnownHostsAuthorityLine("*.home")
	cases := []struct{ name, seed string }{
		{"trailing comment", line + " # managed by atc"},
		{"extra spaces", strings.ReplaceAll(line, " ", "   ")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "known_hosts")
			seed := tc.seed + "\n"
			if err := os.WriteFile(file, []byte(seed), 0o600); err != nil {
				t.Fatalf("seed file: %v", err)
			}

			added, err := EnsureKnownHostsLine(file, line)
			if err != nil || added {
				t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, nil", added, err)
			}
			if got := readFile(t, file); got != seed {
				t.Fatalf("file = %q, want unchanged %q", got, seed)
			}
		})
	}
}

func TestEnsureKnownHostsLineConflictWinsOverTrust(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	line := ca.KnownHostsAuthorityLine("*.home")
	other := authorityLineFor(t, "*.home")
	file := filepath.Join(t.TempDir(), "known_hosts")
	seed := line + "\n" + other + "\n"
	if err := os.WriteFile(file, []byte(seed), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	added, err := EnsureKnownHostsLine(file, line)
	if added || !errors.Is(err, ErrConflictingAuthority) {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, ErrConflictingAuthority", added, err)
	}
	if got := readFile(t, file); got != seed {
		t.Fatalf("conflicting file changed to %q", got)
	}
}

func TestEnsureKnownHostsLineRefusesMalformedAuthority(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	line := ca.KnownHostsAuthorityLine("*.home")
	file := filepath.Join(t.TempDir(), "known_hosts")
	seed := "@cert-authority *.home\n"
	if err := os.WriteFile(file, []byte(seed), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	added, err := EnsureKnownHostsLine(file, line)
	if added || !errors.Is(err, ErrConflictingAuthority) {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, ErrConflictingAuthority", added, err)
	}
	if got := readFile(t, file); got != seed {
		t.Fatalf("conflicting file changed to %q", got)
	}
}

func TestEnsureKnownHostsLineRejectsLineWithoutKey(t *testing.T) {
	line := "@cert-authority *.home"
	cases := []struct{ name, seed string }{
		{"empty file", ""},
		{"existing content", "host.example ssh-ed25519 AAAA\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "known_hosts")
			if tc.seed != "" {
				if err := os.WriteFile(file, []byte(tc.seed), 0o600); err != nil {
					t.Fatalf("seed file: %v", err)
				}
			}

			added, err := EnsureKnownHostsLine(file, line)
			if added || err == nil {
				t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, an error", added, err)
			}
			if tc.seed == "" {
				if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("an invalid line created the file: %v", err)
				}
			} else if got := readFile(t, file); got != tc.seed {
				t.Fatalf("file = %q, want unchanged %q", got, tc.seed)
			}
		})
	}
}

func TestEnsureKnownHostsLineRejectsInvalidInput(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	line := authorityLineFor(t, "*")
	cases := []struct{ name, file, line string }{
		{"empty file", "", line},
		{"empty line", file, ""},
		{"foreign line", file, "host.example ssh-ed25519 AAAA"},
		{"trailing newline", file, line + "\n"},
		{"carriage return", file, line + "\r"},
		{"no pattern", file, "@cert-authority "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			added, err := EnsureKnownHostsLine(tc.file, tc.line)
			if added || err == nil {
				t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, an error", added, err)
			}
		})
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an invalid line created the file: %v", err)
	}
}

func TestEnsureKnownHostsLineReadError(t *testing.T) {
	line := authorityLineFor(t, "*")
	added, err := EnsureKnownHostsLine(t.TempDir(), line) // a directory is not readable as a file
	if added || err == nil {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, an error", added, err)
	}
}

func TestEnsureKnownHostsLineMkdirError(t *testing.T) {
	line := authorityLineFor(t, "*")
	dir := filepath.Join(t.TempDir(), "read-only")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	// The missing subdirectory cannot be created under a read-only parent.
	added, err := EnsureKnownHostsLine(filepath.Join(dir, "missing", "known_hosts"), line)
	if added || err == nil {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, an error", added, err)
	}
}

func TestEnsureKnownHostsLineOpenError(t *testing.T) {
	line := authorityLineFor(t, "*")
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("existing\n"), 0o400); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	added, err := EnsureKnownHostsLine(file, line)
	if added || err == nil {
		t.Fatalf("EnsureKnownHostsLine = added %v, err %v; want false, an error", added, err)
	}
	if got := readFile(t, file); got != "existing\n" {
		t.Fatalf("file changed to %q", got)
	}
}

// Ceiling: the f.WriteString error arm (knownhosts.go:75) and the f.Close
// error arm (knownhosts.go:79) are not reachable without an injected failing
// *os.File; every reachable failure is covered above.

func TestEnsureKnownHostsLineSerializesAppends(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	file := filepath.Join(t.TempDir(), "known_hosts")
	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		line := ca.KnownHostsAuthorityLine(fmt.Sprintf("host%d.home", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if added, err := EnsureKnownHostsLine(file, line); err != nil || !added {
				errs <- fmt.Errorf("writer %q: added %v, err %v", line, added, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(readFile(t, file), "\n"), "\n")
	if len(lines) != writers {
		t.Fatalf("file has %d lines, want %d", len(lines), writers)
	}
	for _, entry := range lines {
		if !strings.HasPrefix(entry, "@cert-authority host") || !strings.Contains(entry, " ssh-ed25519 ") {
			t.Fatalf("interleaved or malformed line %q", entry)
		}
	}
}

func TestDefaultKnownHostsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := defaultKnownHostsFile()
	if err != nil {
		t.Fatalf("defaultKnownHostsFile: %v", err)
	}
	if want := filepath.Join(home, ".ssh", "known_hosts"); got != want {
		t.Fatalf("defaultKnownHostsFile = %q, want %q", got, want)
	}

	t.Setenv("HOME", "")
	if _, err := defaultKnownHostsFile(); err == nil {
		t.Fatal("defaultKnownHostsFile without HOME = nil error, want one")
	}
}
