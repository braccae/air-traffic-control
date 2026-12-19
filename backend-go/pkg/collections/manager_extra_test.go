package collections

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultManagerRoundTrip(t *testing.T) {
	old := Default()
	t.Cleanup(func() { SetDefault(old) })

	m := New(t.TempDir())
	SetDefault(m)
	if got := Default(); got != m {
		t.Fatalf("Default() = %p, want %p", got, m)
	}
	SetDefault(nil)
	if got := Default(); got != nil {
		t.Fatalf("Default() = %p after reset, want nil", got)
	}
}

func TestCatalogAndSortedNames(t *testing.T) {
	m := New(t.TempDir())
	got := m.Catalog()
	if len(got) != len(Catalog) {
		t.Fatalf("Catalog() len = %d, want %d", len(got), len(Catalog))
	}
	got[0].Name = "mutated"
	if Catalog[0].Name == "mutated" {
		t.Fatal("Catalog() must not expose the package slice")
	}

	names := SortedNames()
	if len(names) != len(Catalog) {
		t.Fatalf("SortedNames len = %d, want %d", len(names), len(Catalog))
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] > names[i] {
			t.Fatalf("SortedNames is not sorted: %v", names)
		}
	}
}

func TestInstalledParsesAndNormalisesGalaxyList(t *testing.T) {
	m := New(t.TempDir())
	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return `{
			"/usr/share/ansible/collections": {
				"ansible.builtin": {"version": "2.21.0"},
				"ansible._internal": {"version": "1.0.0"},
				"": {"version": "9.9.9"},
				"community.general": {"version": "13.5.0"},
				"community.docker": {"version": ""},
				"containers.podman": {"version": "*"}
			}
		}`, nil
	})

	got, err := m.Installed(context.Background())
	if err != nil {
		t.Fatalf("Installed: %v", err)
	}
	want := map[string]string{
		"community.general": "13.5.0",
		"community.docker":  "installed",
		"containers.podman": "installed",
	}
	if len(got) != len(want) {
		t.Fatalf("Installed() = %v, want %v", got, want)
	}
	for name, version := range want {
		if got[name] != version {
			t.Errorf("Installed()[%q] = %q, want %q", name, got[name], version)
		}
	}
}

func TestInstalledWrapsGalaxyAndParseFailures(t *testing.T) {
	m := New(t.TempDir())
	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "", errors.New("boom")
	})
	if _, err := m.Installed(context.Background()); err == nil || !strings.Contains(err.Error(), "ansible-galaxy collection list") {
		t.Fatalf("expected a wrapped list error, got %v", err)
	}

	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "not json", nil
	})
	if _, err := m.Installed(context.Background()); err == nil || !strings.Contains(err.Error(), "parse ansible-galaxy collection list") {
		t.Fatalf("expected a wrapped parse error, got %v", err)
	}
}

func TestEnsureContinuesWhenTheInstalledListFails(t *testing.T) {
	m := New(t.TempDir())
	var installs []string
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			return "", errors.New("galaxy down")
		}
		installs = append(installs, args[2])
		return "", nil
	})

	got := m.Ensure(context.Background(), []string{"", "ansible.builtin", CommunityGeneral}, "test")
	if len(got) != 1 || got[0] != CommunityGeneral {
		t.Fatalf("Ensure() = %v, want [%s]", got, CommunityGeneral)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %v, want exactly one", installs)
	}
}

func TestEnsureKeepsAnAlreadyPinnedVersion(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	m := New(t.TempDir())
	m.SetStateStore(store)

	var calls [][]string
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		if len(args) >= 2 && args[1] == "list" {
			return `{"path":{"community.general":{"version":"13.5.0"}}}`, nil
		}
		return "", nil
	})
	if _, err := m.Pin(context.Background(), CommunityGeneral, "13.5.0"); err != nil {
		t.Fatal(err)
	}

	if installed := m.Ensure(context.Background(), []string{CommunityGeneral}, "test"); len(installed) != 0 {
		t.Fatalf("a matching pin must not be reinstalled: %v", installed)
	}
	for _, args := range calls {
		if len(args) >= 2 && args[1] == "install" {
			t.Fatalf("unexpected install: %v", args)
		}
	}
}

func TestInstallSpecRecordsAndClearsFailures(t *testing.T) {
	m := New(t.TempDir())
	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "", errors.New("install exploded")
	})
	if m.install(context.Background(), CommunityGeneral, "test") {
		t.Fatal("install must report failure")
	}
	m.mu.Lock()
	lastErr := m.lastErrs[CommunityGeneral]
	m.mu.Unlock()
	if lastErr == nil {
		t.Fatal("the failure must be remembered per collection")
	}

	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "ok", nil
	})
	if !m.install(context.Background(), CommunityGeneral, "test") {
		t.Fatal("install must report success")
	}
	m.mu.Lock()
	_, stillThere := m.lastErrs[CommunityGeneral]
	m.mu.Unlock()
	if stillThere {
		t.Fatal("a successful install must clear the remembered failure")
	}
}

func TestInstallSpecRefusesConcurrentInstallOfTheSameCollection(t *testing.T) {
	m := New(t.TempDir())
	nested := false
	m.SetGalaxyRunner(func(ctx context.Context, _ ...string) (string, error) {
		if !nested {
			nested = true
			if m.install(ctx, CommunityGeneral, "nested") {
				t.Error("a concurrent install of the same collection must be refused")
			}
		}
		return "ok", nil
	})

	if !m.install(context.Background(), CommunityGeneral, "outer") {
		t.Fatal("the outer install must succeed")
	}
	if !nested {
		t.Fatal("the nested install was never attempted")
	}
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestGalaxyBinPrefersTheManagedVenv(t *testing.T) {
	repo := t.TempDir()
	script := filepath.Join(repo, "data", "ansible-venv", "bin", "ansible-galaxy")
	writeExecutable(t, script, "#!/bin/sh\necho managed\n")

	got, err := galaxyBin(repo)
	if err != nil || got != script {
		t.Fatalf("galaxyBin = %q, %v; want %q", got, err, script)
	}
}

func TestGalaxyBinFallsBackToEnvAndPath(t *testing.T) {
	envDir := t.TempDir()
	envScript := filepath.Join(envDir, "bin", "ansible-galaxy")
	writeExecutable(t, envScript, "#!/bin/sh\n")
	t.Setenv("ANSIBLE_VENV_PATH", envDir)

	got, err := galaxyBin("")
	if err != nil || got != envScript {
		t.Fatalf("galaxyBin = %q, %v; want %q", got, err, envScript)
	}

	t.Setenv("ANSIBLE_VENV_PATH", "")
	pathDir := t.TempDir()
	pathScript := filepath.Join(pathDir, "ansible-galaxy")
	writeExecutable(t, pathScript, "#!/bin/sh\n")
	t.Setenv("PATH", pathDir)

	got, err = galaxyBin("")
	if err != nil || got != pathScript {
		t.Fatalf("galaxyBin = %q, %v; want PATH fallback %q", got, err, pathScript)
	}
}

func TestGalaxyBinReportsAMissingBinary(t *testing.T) {
	t.Setenv("ANSIBLE_VENV_PATH", "")
	t.Setenv("PATH", t.TempDir())

	if got, err := galaxyBin(""); err == nil || got != "" {
		t.Fatalf("galaxyBin = %q, %v; want an error", got, err)
	}
}

func TestGalaxyExecutesTheManagedBinary(t *testing.T) {
	repo := t.TempDir()
	script := filepath.Join(repo, "data", "ansible-venv", "bin", "ansible-galaxy")
	writeExecutable(t, script, "#!/bin/sh\nprintf 'args: %s' \"$*\"\n")

	out, err := New(repo).galaxy(context.Background(), "collection", "list")
	if err != nil {
		t.Fatalf("galaxy: %v", err)
	}
	if strings.TrimSpace(out) != "args: collection list" {
		t.Fatalf("galaxy output = %q", out)
	}

	writeExecutable(t, script, "#!/bin/sh\nexit 7\n")
	if _, err := New(repo).galaxy(context.Background(), "collection", "list"); err == nil {
		t.Fatal("a failing galaxy binary must surface its error")
	}
}
