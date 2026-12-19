package ansibleapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseAnsibleCfgBranches drives the INI parser's fallback and clamping
// paths: comment stripping, unknown keys, invalid numbers and booleans, and
// every become-method/stdout-callback spelling.
func TestParseAnsibleCfgBranches(t *testing.T) {
	if got := ParseAnsibleCfg(" \n\t"); got != DefaultConfigSettings() {
		t.Errorf("blank INI = %+v, want defaults", got)
	}

	ini := `
# full-line comment
; another comment
[defaults]
stdout_callback = YAML # trailing comment
forks = many
timeout = 0 ; clamped up to the minimum
host_key_checking = perhaps
pipelining = off
become_method = magic
vault_password_file = /run/secrets/vault-pass
a line without an equals sign
[privilege_escalation]
become_method = ansible.builtin.sudo
forks = 9999
`
	got := ParseAnsibleCfg(ini)
	if got.StdoutCallback != "yaml" {
		t.Errorf("StdoutCallback = %q, want yaml", got.StdoutCallback)
	}
	if got.Forks != 500 {
		t.Errorf("Forks = %d, want the 500 maximum", got.Forks)
	}
	if got.Timeout != 1 {
		t.Errorf("Timeout = %d, want the 1 minimum", got.Timeout)
	}
	if got.HostKeyChecking {
		t.Error("HostKeyChecking = true for an unparseable value, want the false fallback")
	}
	if got.Pipelining {
		t.Error("Pipelining = true for 'off'")
	}
	if got.BecomeMethod != "sudo" {
		t.Errorf("BecomeMethod = %q, want sudo from the last assignment", got.BecomeMethod)
	}
	if got.VaultPasswordFile != "/run/secrets/vault-pass" {
		t.Errorf("VaultPasswordFile = %q", got.VaultPasswordFile)
	}

	if got := ParseAnsibleCfg("stdout_callback = unknown\nbecome_method = unknown\n"); got.StdoutCallback != "json" || got.BecomeMethod != "run0" {
		t.Errorf("unknown callback/become = %q/%q, want json/run0", got.StdoutCallback, got.BecomeMethod)
	}
}

// TestConfigParsingHelpers pins the small conversion helpers directly so their
// default arms are exercised even when the parser never reaches them.
func TestConfigParsingHelpers(t *testing.T) {
	if got := parseInt("not-a-number", 42, 1, 500); got != 42 {
		t.Errorf("parseInt(fallback) = %d, want 42", got)
	}
	if got := parseInt("0", 10, 1, 500); got != 1 {
		t.Errorf("parseInt(min) = %d, want 1", got)
	}
	if got := parseInt("900", 30, 1, 600); got != 600 {
		t.Errorf("parseInt(max) = %d, want 600", got)
	}
	if got := parseInt(" 7 ", 10, 1, 500); got != 7 {
		t.Errorf("parseInt(trimmed) = %d, want 7", got)
	}

	if !parseBool("YES", false) || parseBool("off", true) || parseBool("maybe", true) != true {
		t.Error("parseBool did not map truthy, falsy and fallback values as expected")
	}

	if got := parseStdoutCallback("  DEFAULT "); got != "default" {
		t.Errorf("parseStdoutCallback = %q, want default", got)
	}
	if got := parseStdoutCallback("nonsense"); got != "json" {
		t.Errorf("parseStdoutCallback fallback = %q, want json", got)
	}

	for input, want := range map[string]string{
		"run0":                   "run0",
		"community.general.run0": "run0",
		"SUDO":                   "sudo",
		"ansible.builtin.sudo":   "sudo",
		"doas":                   "doas",
		"community.general.doas": "doas",
		"magic":                  "run0",
	} {
		if got := parseBecomeMethod(input); got != want {
			t.Errorf("parseBecomeMethod(%q) = %q, want %q", input, got, want)
		}
	}

	if !ValidateVaultPasswordFile("") || !ValidateVaultPasswordFile("/run/secrets/vault") {
		t.Error("ValidateVaultPasswordFile rejected an empty or clean path")
	}
	if ValidateVaultPasswordFile("bad\npath") || ValidateVaultPasswordFile("bad\x00path") {
		t.Error("ValidateVaultPasswordFile accepted a newline or NUL")
	}
}

// TestSerializeAnsibleCfgBranches covers the injection guard, the default
// document with a vault file, section-boundary back-filling and the trailing
// section handling of a pre-existing ansible.cfg.
func TestSerializeAnsibleCfgBranches(t *testing.T) {
	settings := DefaultConfigSettings()
	settings.VaultPasswordFile = "bad\npath"
	if _, err := SerializeAnsibleCfg(settings, ""); err == nil {
		t.Fatal("SerializeAnsibleCfg accepted a vault path with a newline")
	}

	settings.VaultPasswordFile = "/run/secrets/vault"
	out, err := SerializeAnsibleCfg(settings, "")
	if err != nil {
		t.Fatalf("SerializeAnsibleCfg: %v", err)
	}
	if !strings.Contains(out, "vault_password_file = /run/secrets/vault") || !strings.Contains(out, "[privilege_escalation]") {
		t.Errorf("default document missing vault/section: %q", out)
	}

	base := "[defaults]\n# keep me\nunknown = value\n[privilege_escalation]\nlegacy = 1\n[defaults]\n"
	out, err = SerializeAnsibleCfg(DefaultConfigSettings(), base)
	if err != nil {
		t.Fatalf("SerializeAnsibleCfg: %v", err)
	}
	for _, want := range []string{
		"stdout_callback = json", "forks = 10", "timeout = 30",
		"host_key_checking = False", "pipelining = True", "# keep me",
		"unknown = value", "legacy = 1", "become_method = run0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("serialized config missing %q:\n%s", want, out)
		}
	}

	// The privilege section is the last one, so its missing keys are appended at EOF.
	privOnly := "[privilege_escalation]\nlegacy = 1\n"
	out, err = SerializeAnsibleCfg(DefaultConfigSettings(), privOnly)
	if err != nil {
		t.Fatalf("SerializeAnsibleCfg: %v", err)
	}
	if !strings.Contains(out, "become_method = run0") {
		t.Errorf("become_method was not appended at EOF: %q", out)
	}

	// An existing vault_password_file key is rewritten when set and dropped when empty.
	baseVault := "[defaults]\nvault_password_file = old\n"
	out, err = SerializeAnsibleCfg(DefaultConfigSettings(), baseVault)
	if err != nil {
		t.Fatalf("SerializeAnsibleCfg: %v", err)
	}
	if strings.Contains(out, "vault_password_file") {
		t.Errorf("empty vault password file should drop the key: %q", out)
	}
	withVault := DefaultConfigSettings()
	withVault.VaultPasswordFile = "/new/vault"
	out, err = SerializeAnsibleCfg(withVault, baseVault)
	if err != nil {
		t.Fatalf("SerializeAnsibleCfg: %v", err)
	}
	if !strings.Contains(out, "vault_password_file = /new/vault") || strings.Contains(out, "= old") {
		t.Errorf("vault password file was not replaced: %q", out)
	}

	// No sections at all: both sections are appended.
	out, err = SerializeAnsibleCfg(DefaultConfigSettings(), "just a line\n")
	if err != nil {
		t.Fatalf("SerializeAnsibleCfg: %v", err)
	}
	if !strings.Contains(out, "[defaults]") || !strings.Contains(out, "[privilege_escalation]") {
		t.Errorf("missing sections were not appended: %q", out)
	}
}

// TestSaveAnsibleConfigErrorPaths covers the serialization, mkdir, write and
// rename failures; each is forced deterministically with a file where a
// directory is expected or a directory where the temp file should go.
func TestSaveAnsibleConfigErrorPaths(t *testing.T) {
	dir := t.TempDir()

	if _, err := SaveAnsibleConfig(filepath.Join(dir, "cfg"), ConfigSettings{VaultPasswordFile: "a\nb"}); err == nil {
		t.Error("SaveAnsibleConfig accepted an injected vault path")
	}

	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := SaveAnsibleConfig(filepath.Join(blocker, "sub", "ansible.cfg"), DefaultConfigSettings()); err == nil {
		t.Error("SaveAnsibleConfig succeeded when MkdirAll must fail")
	}

	writeDir := filepath.Join(dir, "write")
	if err := os.MkdirAll(filepath.Join(writeDir, fmt.Sprintf(".tmp_cfg_%d", os.Getpid())), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := SaveAnsibleConfig(filepath.Join(writeDir, "ansible.cfg"), DefaultConfigSettings()); err == nil {
		t.Error("SaveAnsibleConfig succeeded when the temp file cannot be written")
	}

	renameDir := filepath.Join(dir, "rename")
	if err := os.MkdirAll(filepath.Join(renameDir, "ansible.cfg"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := SaveAnsibleConfig(filepath.Join(renameDir, "ansible.cfg"), DefaultConfigSettings()); err == nil {
		t.Error("SaveAnsibleConfig succeeded when the rename must fail")
	}
}
