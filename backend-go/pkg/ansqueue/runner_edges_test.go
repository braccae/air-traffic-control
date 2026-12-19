package ansqueue

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNumericFieldConversions(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want float64
	}{
		{"float64", float64(2), 2},
		{"float32", float32(3), 3},
		{"int", 4, 4},
		{"int64", int64(5), 5},
		{"json number", json.Number("6.5"), 6.5},
		{"invalid json number", json.Number("nope"), 0},
		{"bool true", true, 1},
		{"bool false", false, 0},
		{"string is not numeric", "7", 0},
		{"missing", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := numericField(map[string]any{"k": tc.in}, "k"); got != tc.want {
				t.Fatalf("numericField(%#v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidateQueuePlaybookName(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr string
	}{
		{in: "site.yml", want: "site.yml"},
		{in: "  visual-check.yaml  ", want: "visual-check.yaml"},
		{in: "a-b_c.1.yml", want: "a-b_c.1.yml"},
		{in: "", wantErr: "Playbook name must be a non-empty string"},
		{in: "   ", wantErr: "Playbook name must be a non-empty string"},
		{in: "../site.yml", wantErr: "Directory traversal and path separators are not permitted in playbook name"},
		{in: "sub/site.yml", wantErr: "Directory traversal and path separators are not permitted in playbook name"},
		{in: `sub\site.yml`, wantErr: "Directory traversal and path separators are not permitted in playbook name"},
		{in: "site.txt", wantErr: "Playbook filename must have a .yml or .yaml extension"},
		{in: "site file.yml", wantErr: "Playbook filename contains invalid characters"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, err := validateQueuePlaybookName(tc.in)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got (%q, %v), want %q", got, err, tc.want)
			}
		})
	}
}

func TestRunAnsibleRealProcess(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}

	ok := runAnsible(context.Background(), script("ok.sh", "echo out; echo err >&2; exit 0\n"), nil, dir, nil)
	if ok.ExitCode != 0 || ok.Stdout != "out\n" || ok.Stderr != "err\n" {
		t.Fatalf("ok run = %+v", ok)
	}

	failed := runAnsible(context.Background(), script("fail.sh", "exit 3\n"), nil, dir, nil)
	if failed.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3", failed.ExitCode)
	}

	missing := runAnsible(context.Background(), filepath.Join(dir, "does-not-exist"), nil, dir, nil)
	if missing.ExitCode != 1 || strings.TrimSpace(missing.Stderr) == "" {
		t.Fatalf("missing binary must report a spawn failure: %+v", missing)
	}
}

func TestBuildEnvOverlaysAndDropsStaleVaultFile(t *testing.T) {
	workdir := t.TempDir()
	callbackDir := filepath.Join(workdir, "ansible", "plugins", "callback")
	if err := os.MkdirAll(callbackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(workdir, "ansible", "ansible.cfg")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("[defaults]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", filepath.Join(workdir, "missing-vault"))
	t.Setenv("ANSIBLE_CALLBACK_PLUGINS", "/existing/callbacks")

	env := buildEnv(workdir, Options{Env: map[string]string{"ANSIBLE_STDOUT_CALLBACK": "override", "ATC_TEST": "1"}})
	if _, kept := env["ANSIBLE_VAULT_PASSWORD_FILE"]; kept {
		t.Fatal("a vault password file that does not exist must be dropped")
	}
	if got, want := env["ANSIBLE_CALLBACK_PLUGINS"], callbackDir+string(os.PathListSeparator)+"/existing/callbacks"; got != want {
		t.Fatalf("ANSIBLE_CALLBACK_PLUGINS = %q, want %q", got, want)
	}
	if env["ANSIBLE_STDOUT_CALLBACK"] != "override" || env["ATC_TEST"] != "1" {
		t.Fatalf("opts.Env was not overlaid: %q / %q", env["ANSIBLE_STDOUT_CALLBACK"], env["ATC_TEST"])
	}
	if env["ANSIBLE_CONFIG"] != cfg {
		t.Fatalf("ANSIBLE_CONFIG = %q, want %q", env["ANSIBLE_CONFIG"], cfg)
	}

	// An existing vault password file survives.
	vault := filepath.Join(workdir, "vault-password")
	if err := os.WriteFile(vault, []byte("pw"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", vault)
	if got := buildEnv(workdir, Options{})["ANSIBLE_VAULT_PASSWORD_FILE"]; got != vault {
		t.Fatalf("existing vault file = %q, want %q", got, vault)
	}
}

func TestExecuteTaskOneByOneFileErrors(t *testing.T) {
	t.Run("playbooks dir cannot be created", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, "ansible"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := ExecuteTaskOneByOne(context.Background(), minimalTask(), Options{WorkDir: workdir, Exec: successExec()})
		if err == nil || !strings.Contains(err.Error(), "create playbooks dir") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("ephemeral playbook cannot be written", func(t *testing.T) {
		workdir := t.TempDir()
		task := minimalTask()
		task.ID = "task-dir"
		playbooks := filepath.Join(workdir, "ansible", "playbooks")
		if err := os.MkdirAll(filepath.Join(playbooks, ".queue-task-dir.yml"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: workdir, Exec: successExec()})
		if err == nil || !strings.Contains(err.Error(), "write playbook") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("inventory dir cannot be created", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workdir, "ansible"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workdir, "ansible", "inventory"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		task := minimalTask()
		task.Connection = &Connection{Host: "10.0.0.5"}
		_, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: workdir, Exec: successExec()})
		if err == nil || !strings.Contains(err.Error(), "create inventory dir") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("ephemeral inventory cannot be written", func(t *testing.T) {
		workdir := t.TempDir()
		task := minimalTask()
		task.ID = "task-inv"
		task.Connection = &Connection{Host: "10.0.0.5"}
		invDir := filepath.Join(workdir, "ansible", "inventory")
		if err := os.MkdirAll(filepath.Join(invDir, ".inv-task-inv.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: workdir, Exec: successExec()})
		if err == nil || !strings.Contains(err.Error(), "write inventory") {
			t.Fatalf("err = %v", err)
		}
	})
}
