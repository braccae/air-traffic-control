package ansqueue

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePlaybook creates ansible/playbooks/<name> under workdir.
func writePlaybook(t *testing.T, workdir, name string) string {
	t.Helper()
	dir := filepath.Join(workdir, "ansible", "playbooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("---\n- hosts: all\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// captureArgs records the argv of the next Exec call.
func captureArgs(captured *[]string, result ExecResult) ExecFunc {
	return func(_ context.Context, _ string, args []string, _ ExecOptions) (ExecResult, error) {
		*captured = append([]string{}, args...)
		return result, nil
	}
}

func TestExecuteTaskOneByOneRejectsBadPlaybookRuns(t *testing.T) {
	t.Run("invalid playbook name", func(t *testing.T) {
		task := minimalTask()
		task.PlaybookRun = &PlaybookRun{Playbook: "../evil.yml"}
		res, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: t.TempDir(), Exec: successExec()})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Failed || !strings.Contains(res.Error, "Directory traversal") {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("playbook file missing", func(t *testing.T) {
		task := minimalTask()
		task.PlaybookRun = &PlaybookRun{Playbook: "missing.yml"}
		res, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: t.TempDir(), Exec: successExec()})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Failed || !strings.Contains(res.Error, "not found") {
			t.Fatalf("result = %+v", res)
		}
	})
}

// TestExecuteTaskOneByOnePlaybookRunArgs covers the optional PlaybookRun flags
// and the vault vars file argument.
func TestExecuteTaskOneByOnePlaybookRunArgs(t *testing.T) {
	workdir := t.TempDir()
	writePlaybook(t, workdir, "site.yml")

	task := minimalTask()
	task.PlaybookRun = &PlaybookRun{
		Playbook:  "site.yml",
		Target:    "web-1",
		CheckMode: true,
		Tags:      "deploy",
		ExtraVars: "foo=bar",
	}

	var args []string
	if _, err := ExecuteTaskOneByOne(context.Background(), task, Options{
		WorkDir:       workdir,
		InventoryPath: filepath.Join(workdir, "inventory.ini"),
		VaultVarsFile: "/tmp/opencode/vault-vars.yml",
		Exec:          captureArgs(&args, ExecResult{Stdout: okPayload}),
	}); err != nil {
		t.Fatal(err)
	}

	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--limit web-1",
		"--check",
		"--tags deploy",
		"--extra-vars foo=bar",
		"--extra-vars @/tmp/opencode/vault-vars.yml",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
}

// TestExecuteTaskOneByOneExtraVarShapes covers the string/empty and structured
// ExtraVars arms.
func TestExecuteTaskOneByOneExtraVarShapes(t *testing.T) {
	cases := []struct {
		name      string
		extraVars any
		want      string
		notWant   string
	}{
		{name: "structured", extraVars: map[string]any{"a": 1}, want: `--extra-vars {"a":1}`},
		{name: "blank string", extraVars: "   ", notWant: "--extra-vars"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			writePlaybook(t, workdir, "site.yml")
			task := minimalTask()
			task.PlaybookRun = &PlaybookRun{Playbook: "site.yml", ExtraVars: tc.extraVars}

			var args []string
			if _, err := ExecuteTaskOneByOne(context.Background(), task, Options{
				WorkDir: workdir,
				Exec:    captureArgs(&args, ExecResult{Stdout: okPayload}),
			}); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(args, " ")
			if tc.want != "" && !strings.Contains(joined, tc.want) {
				t.Errorf("args %q missing %q", joined, tc.want)
			}
			if tc.notWant != "" && strings.Contains(joined, tc.notWant) {
				t.Errorf("args %q unexpectedly contain %q", joined, tc.notWant)
			}
		})
	}
}

// TestExecuteTaskOneByOnePrefersRunnableVenvBinary covers the venv candidate
// branch of the ansible-playbook lookup.
func TestExecuteTaskOneByOnePrefersRunnableVenvBinary(t *testing.T) {
	workdir := t.TempDir()
	venvBin := filepath.Join(workdir, "data", "ansible-venv", "bin")
	if err := os.MkdirAll(venvBin, 0o755); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(venvBin, "ansible-playbook")
	if err := os.WriteFile(candidate, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var gotBin string
	if _, err := ExecuteTaskOneByOne(context.Background(), minimalTask(), Options{
		WorkDir: workdir,
		Exec: func(_ context.Context, name string, _ []string, _ ExecOptions) (ExecResult, error) {
			gotBin = name
			return ExecResult{Stdout: okPayload}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if gotBin != candidate {
		t.Fatalf("ansible binary = %q, want %q", gotBin, candidate)
	}
}

// TestExecuteTaskOneByOneUsesDefaultInventory covers the shared tailnet
// inventory discovery when no connection block is present.
func TestExecuteTaskOneByOneUsesDefaultInventory(t *testing.T) {
	workdir := t.TempDir()
	defaultInventory := filepath.Join(workdir, "inventory", "tailscale_inventory.py")
	if err := os.MkdirAll(filepath.Dir(defaultInventory), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defaultInventory, []byte("#!/usr/bin/env python3\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var args []string
	if _, err := ExecuteTaskOneByOne(context.Background(), minimalTask(), Options{
		WorkDir: workdir,
		Exec:    captureArgs(&args, ExecResult{Stdout: okPayload}),
	}); err != nil {
		t.Fatal(err)
	}
	if len(args) < 2 || args[0] != "-i" || args[1] != defaultInventory {
		t.Fatalf("args = %v, want -i %s", args, defaultInventory)
	}
}

// TestExecuteTaskOneByOnePlaybookRunInventory covers the per-task inventory
// branch taken when a PlaybookRun task also carries a connection block.
func TestExecuteTaskOneByOnePlaybookRunInventory(t *testing.T) {
	workdir := t.TempDir()
	writePlaybook(t, workdir, "site.yml")

	task := minimalTask()
	task.ID = "task-pb-inv"
	task.Connection = &Connection{Host: "10.0.0.5"}
	task.PlaybookRun = &PlaybookRun{Playbook: "site.yml"}

	var args []string
	if _, err := ExecuteTaskOneByOne(context.Background(), task, Options{
		WorkDir: workdir,
		Exec:    captureArgs(&args, ExecResult{Stdout: okPayload}),
	}); err != nil {
		t.Fatal(err)
	}
	wantInventory := filepath.Join(workdir, "ansible", "inventory", ".inv-task-pb-inv.json")
	if len(args) < 2 || args[1] != wantInventory {
		t.Fatalf("args = %v, want -i %s", args, wantInventory)
	}
	if _, err := os.Stat(wantInventory); !os.IsNotExist(err) {
		t.Fatalf("ephemeral inventory was not cleaned up: %v", err)
	}
}

// TestExecuteTaskOneByOnePlaybookRunInventoryErrors covers the mkdir/write
// failures of that same per-task inventory branch.
func TestExecuteTaskOneByOnePlaybookRunInventoryErrors(t *testing.T) {
	t.Run("inventory dir cannot be created", func(t *testing.T) {
		workdir := t.TempDir()
		writePlaybook(t, workdir, "site.yml")
		if err := os.WriteFile(filepath.Join(workdir, "ansible", "inventory"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		task := minimalTask()
		task.Connection = &Connection{Host: "10.0.0.5"}
		task.PlaybookRun = &PlaybookRun{Playbook: "site.yml"}
		_, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: workdir, Exec: successExec()})
		if err == nil || !strings.Contains(err.Error(), "create inventory dir") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("inventory file cannot be written", func(t *testing.T) {
		workdir := t.TempDir()
		writePlaybook(t, workdir, "site.yml")
		task := minimalTask()
		task.ID = "task-pb-inv-write"
		task.Connection = &Connection{Host: "10.0.0.5"}
		task.PlaybookRun = &PlaybookRun{Playbook: "site.yml"}
		invDir := filepath.Join(workdir, "ansible", "inventory")
		if err := os.MkdirAll(filepath.Join(invDir, ".inv-task-pb-inv-write.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: workdir, Exec: successExec()})
		if err == nil || !strings.Contains(err.Error(), "write inventory") {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestExecuteTaskOneByOneResolvesWorkDir covers the default WorkDir branch.
func TestExecuteTaskOneByOneResolvesWorkDir(t *testing.T) {
	workdir := t.TempDir()
	t.Chdir(workdir)

	var cwd string
	if _, err := ExecuteTaskOneByOne(context.Background(), minimalTask(), Options{
		Exec: func(_ context.Context, _ string, _ []string, opts ExecOptions) (ExecResult, error) {
			cwd = opts.Cwd
			return ExecResult{Stdout: okPayload}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("exec cwd = %q, want %q", got, want)
	}
}
