package ansibleapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDocBinary installs a shell stub as ansible-doc and clears the module
// caches so every test starts from a cold cache.
func fakeDocBinary(t *testing.T, body string) string {
	t.Helper()
	ClearModuleCaches()
	t.Cleanup(ClearModuleCaches)
	path := filepath.Join(t.TempDir(), "ansible-doc")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("WriteFile ansible-doc: %v", err)
	}
	t.Setenv("ANSIBLE_DOC_PATH", path)
	return path
}

func TestParseModuleCatalog(t *testing.T) {
	out := "ping  Ping hosts\n" +
		"ansible.builtin.ping  Ping hosts\n" +
		"bad..name  Rejected by the safety check\n" +
		"single space line\n" +
		"\n" +
		"  command    Run a command\n"

	got := ParseModuleCatalog(out)
	want := []ModuleCatalogEntry{
		{Name: "ping", Description: "Ping hosts"},
		{Name: "ansible.builtin.ping", Description: "Ping hosts"},
		{Name: "command", Description: "Run a command"},
	}
	if len(got) != len(want) {
		t.Fatalf("ParseModuleCatalog() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if entries := ParseModuleCatalog(""); len(entries) != 0 {
		t.Errorf("ParseModuleCatalog(\"\") = %v, want empty", entries)
	}
}

func TestNormalizeModuleDoc(t *testing.T) {
	raw := `{"ping": {"doc": {
		"short_description": "Ping hosts",
		"collection": "ansible.builtin",
		"description": ["first line", "second line"],
		"options": {
			"data": {"type": "str", "required": true, "default": "pong",
				"choices": ["pong", "ping"], "aliases": ["d"],
				"description": ["option line"]},
			"flag": {"description": "simple"},
			"bare": "not-a-map"
		}
	}}}`

	spec, err := NormalizeModuleDoc("ping", []byte(raw))
	if err != nil {
		t.Fatalf("NormalizeModuleDoc: %v", err)
	}
	if spec.Name != "ping" || spec.RequestedName != "ping" || spec.Collection != "ansible.builtin" {
		t.Errorf("unexpected identity fields: %+v", spec)
	}
	if spec.ShortDescription != "Ping hosts" {
		t.Errorf("ShortDescription = %q", spec.ShortDescription)
	}
	if spec.Description != "first line\nsecond line" {
		t.Errorf("Description = %q", spec.Description)
	}
	opts := map[string]ModuleSpecOption{}
	for _, opt := range spec.Options {
		opts[opt.Name] = opt
	}
	if data := opts["data"]; data.Type != "str" || !data.Required || data.Default != "pong" ||
		len(data.Choices) != 2 || len(data.Aliases) != 1 || data.Description != "option line" {
		t.Errorf("data option = %+v", data)
	}
	if flag := opts["flag"]; flag.Type != "str" || flag.Required {
		t.Errorf("flag option = %+v", flag)
	}
	if bare := opts["bare"]; bare.Type != "str" {
		t.Errorf("bare option = %+v", bare)
	}

	spec, err = NormalizeModuleDoc("ping", []byte(`{"ping": {"doc": {"description": "single line"}}}`))
	if err != nil || spec.Description != "single line" {
		t.Errorf("string description: spec=%+v err=%v", spec, err)
	}

	for _, tc := range []struct{ name, raw string }{
		{"invalid json", `{`},
		{"empty object", `{}`},
		{"non-map root", `{"ping": "oops"}`},
		{"missing doc", `{"ping": {}}`},
	} {
		if _, err := NormalizeModuleDoc(tc.name, []byte(tc.raw)); err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
	}
}

func TestListAnsibleModulesCachesCatalog(t *testing.T) {
	bin := fakeDocBinary(t, `printf 'ping  Ping hosts\ncommand  Run a command\n'`)

	all, err := ListAnsibleModules(t.TempDir(), false)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListAnsibleModules() = %v, %v", all, err)
	}

	// The cached catalog is served without touching the binary again.
	if err := os.Remove(bin); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if again, err := ListAnsibleModules(t.TempDir(), false); err != nil || len(again) != 2 {
		t.Fatalf("cached ListAnsibleModules() = %v, %v", again, err)
	}
	if _, err := ListAnsibleModules(t.TempDir(), true); err == nil {
		t.Fatal("force refresh with a missing binary should fail")
	}
}

func TestListAnsibleModulesRejectsEmptyCatalog(t *testing.T) {
	fakeDocBinary(t, "exit 0\n")
	if _, err := ListAnsibleModules(t.TempDir(), false); err == nil || !strings.Contains(err.Error(), "no modules") {
		t.Fatalf("expected a no-modules error, got %v", err)
	}
}

func TestGetAnsibleDocBinaryMissing(t *testing.T) {
	ClearModuleCaches()
	t.Cleanup(ClearModuleCaches)
	t.Setenv("ANSIBLE_DOC_PATH", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	if _, err := ListAnsibleModules(t.TempDir(), false); err == nil || !strings.Contains(err.Error(), "ansible-doc not found") {
		t.Fatalf("expected ansible-doc not found, got %v", err)
	}
}

func TestGetAnsibleModuleSpecSuccessAndCache(t *testing.T) {
	bin := fakeDocBinary(t, `cat <<'EOF'
{"ping": {"doc": {"short_description": "Ping", "options": {"data": {"type": "str"}}}}}
EOF`)

	spec, err := GetAnsibleModuleSpec(t.TempDir(), "ping", false)
	if err != nil || spec.Name != "ping" || len(spec.Options) != 1 {
		t.Fatalf("GetAnsibleModuleSpec() = %+v, %v", spec, err)
	}

	if err := os.Remove(bin); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if cached, err := GetAnsibleModuleSpec(t.TempDir(), "ping", false); err != nil || cached.Name != "ping" {
		t.Fatalf("cached GetAnsibleModuleSpec() = %+v, %v", cached, err)
	}
	if _, err := GetAnsibleModuleSpec(t.TempDir(), "ping", true); err == nil {
		t.Fatal("force lookup with a missing binary should fail")
	}
	if _, err := GetAnsibleModuleSpec(t.TempDir(), "bad..name", false); err == nil {
		t.Fatal("unsafe module name should be rejected")
	}
}

func TestGetAnsibleModuleSpecPropagatesDocErrors(t *testing.T) {
	fakeDocBinary(t, `echo "ERROR! couldn't find module command" >&2; exit 1`)
	_, err := GetAnsibleModuleSpec(t.TempDir(), "command", false)
	if err == nil || !strings.Contains(err.Error(), "couldn't find module command") {
		t.Fatalf("expected the ansible-doc output as the error, got %v", err)
	}
}
