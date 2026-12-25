package ansibleapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

func waitForTaskStatus(t *testing.T, store *hostcache.Store, taskID, want string) *hostcache.Task {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		task, _ := store.GetTask(taskID)
		if task != nil && task.Status == want {
			return task
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s did not reach status %s", taskID, want)
	return nil
}

func TestValidatePlaybookName(t *testing.T) {
	cases := []struct {
		name        string
		valid       bool
		errContains string
	}{
		{"", false, "non-empty"},
		{"   ", false, "non-empty"},
		{"../evil.yml", false, "traversal"},
		{"nested/site.yml", false, "traversal"},
		{`nested\site.yml`, false, "traversal"},
		{"site", false, "extension"},
		{".yml", false, "name before the extension"},
		{"bad name.yml", false, "invalid characters"},
		{"site.yml", true, ""},
		{"my_play-1.yaml", true, ""},
	}
	for _, tc := range cases {
		got := ValidatePlaybookName(tc.name)
		if got.Valid != tc.valid {
			t.Errorf("ValidatePlaybookName(%q).Valid = %v, want %v", tc.name, got.Valid, tc.valid)
		}
		if tc.errContains != "" && !strings.Contains(got.Error, tc.errContains) {
			t.Errorf("ValidatePlaybookName(%q).Error = %q, want it to contain %q", tc.name, got.Error, tc.errContains)
		}
	}
}

func TestPlaybookNameHelpers(t *testing.T) {
	if got := NormalizePlaybookName(" audit "); got != "audit.yml" {
		t.Errorf("NormalizePlaybookName(audit) = %q", got)
	}
	if got := NormalizePlaybookName("audit.yaml"); got != "audit.yaml" {
		t.Errorf("NormalizePlaybookName(audit.yaml) = %q", got)
	}
	if !IsProtectedPlaybook("site.yml") || !IsProtectedPlaybook("/x/site.yaml") || IsProtectedPlaybook("other.yml") {
		t.Error("IsProtectedPlaybook returned unexpected results")
	}

	tpl := StarterPlaybookTemplate("my-cool_play.yml")
	if !strings.Contains(tpl, "- name: My Cool Play\n") || !strings.Contains(tpl, "hosts: tag:host") {
		t.Errorf("StarterPlaybookTemplate() = %q", tpl)
	}
	if !strings.Contains(StarterPlaybookTemplate(".yml"), "New Playbook") {
		t.Error("an empty name should fall back to New Playbook")
	}
}

func TestInspectPlaybookYaml(t *testing.T) {
	content := "---\n- name: First\n  hosts: all\n  tasks:\n    - ping:\n    - debug:\n- name: Second\n  tasks:\n    - command: uptime\n"
	desc, hosts, tasks := InspectPlaybookYaml(content)
	if desc != "First" || hosts != "all" || tasks != 3 {
		t.Errorf("InspectPlaybookYaml() = %q, %q, %d", desc, hosts, tasks)
	}
	for _, bad := range []string{"", ": [not yaml"} {
		if desc, hosts, tasks := InspectPlaybookYaml(bad); desc != "" || hosts != "" || tasks != 0 {
			t.Errorf("InspectPlaybookYaml(%q) = %q, %q, %d", bad, desc, hosts, tasks)
		}
	}
}

func TestListPlaybooksMeta(t *testing.T) {
	dir := t.TempDir()
	if metas, err := ListPlaybooksMeta(filepath.Join(dir, "missing")); err != nil || len(metas) != 0 {
		t.Fatalf("missing directory: %v, %v", metas, err)
	}

	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", name, err)
		}
	}
	write("site.yml", "- name: Baseline\n  hosts: all\n  tasks:\n    - ping:\n")
	write("broken.yaml", ": [not yaml")
	write("notes.txt", "ignored")
	write(".hidden.yml", "- hosts: all\n")
	if err := os.MkdirAll(filepath.Join(dir, "subdir.yml"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	metas, err := ListPlaybooksMeta(dir)
	if err != nil || len(metas) != 2 {
		t.Fatalf("ListPlaybooksMeta() = %v, %v", metas, err)
	}
	if metas[0].Name != "broken.yaml" || metas[0].Protected || metas[0].Description != "" {
		t.Errorf("broken meta = %+v", metas[0])
	}
	if metas[1].Name != "site.yml" || !metas[1].Protected || metas[1].Description != "Baseline" ||
		metas[1].Hosts != "all" || metas[1].TasksCount != 1 || metas[1].SizeBytes == 0 || metas[1].UpdatedAt == 0 {
		t.Errorf("site meta = %+v", metas[1])
	}
}

func TestPlaybookCRUD(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadPlaybook(dir, "missing.yml"); err == nil {
		t.Fatal("reading a missing playbook should fail")
	}
	if _, err := CreatePlaybook(dir, "audit.yml", ""); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	if _, err := CreatePlaybook(dir, "audit.yml", "x"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate create should fail, got %v", err)
	}
	item, err := ReadPlaybook(dir, "audit.yml")
	if err != nil || !strings.Contains(item.Content, "Verify host reachability") {
		t.Fatalf("ReadPlaybook() = %+v, %v", item, err)
	}
	if _, err := UpdatePlaybook(dir, "missing.yml", "x"); err == nil {
		t.Fatal("updating a missing playbook should fail")
	}
	if updated, err := UpdatePlaybook(dir, "audit.yml", "---\n[]\n"); err != nil || updated.Content != "---\n[]\n" {
		t.Fatalf("UpdatePlaybook() = %+v, %v", updated, err)
	}
	if _, err := CreatePlaybook(dir, "../escape.yml", ""); err == nil {
		t.Fatal("path traversal should be rejected")
	}
	if _, err := DeletePlaybook(dir, "site.yml"); err == nil {
		t.Fatal("protected playbooks cannot be deleted")
	}
	if _, err := DeletePlaybook(dir, "missing.yml"); err == nil {
		t.Fatal("deleting a missing playbook should fail")
	}
	if name, err := DeletePlaybook(dir, "audit.yml"); err != nil || name != "audit.yml" {
		t.Fatalf("DeletePlaybook() = %q, %v", name, err)
	}
}

func TestCheckPlaybookSyntax(t *testing.T) {
	repo := t.TempDir()
	playbooksDir := filepath.Join(repo, "playbooks")
	if err := os.MkdirAll(playbooksDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	if _, err := CheckPlaybookSyntax(repo, playbooksDir, "../bad.yml", ""); err == nil {
		t.Fatal("invalid playbook name should be rejected")
	}
	if _, err := CheckPlaybookSyntax(repo, playbooksDir, "site.yml", ""); err == nil || !strings.Contains(err.Error(), "executable not found") {
		t.Fatalf("expected missing ansible-playbook, got %v", err)
	}

	venvBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(venvBin, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Setenv("ANSIBLE_VENV_PATH", filepath.Dir(venvBin))
	playbookBin := filepath.Join(venvBin, "ansible-playbook")
	if err := os.WriteFile(playbookBin, []byte("#!/bin/sh\necho \"syntax ok: $@\"\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	out, err := CheckPlaybookSyntax(repo, playbooksDir, "site.yml", "- hosts: all\n")
	if err != nil || !strings.Contains(out, "syntax ok") {
		t.Fatalf("CheckPlaybookSyntax() = %q, %v", out, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(playbooksDir, ".tmp_syntax_*")); len(leftovers) != 0 {
		t.Fatalf("temporary syntax file was not removed: %v", leftovers)
	}

	if err := os.WriteFile(playbookBin, []byte("#!/bin/sh\necho 'ERROR! bad yaml' >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := CheckPlaybookSyntax(repo, playbooksDir, "site.yml", ""); err == nil || !strings.Contains(err.Error(), "ERROR! bad yaml") {
		t.Fatalf("expected the ansible error output, got %v", err)
	}
}

func TestParsePlaybookYamlDocument(t *testing.T) {
	doc, errPayload, err := ParsePlaybookYamlDocument("- name: x\n  hosts: all\n")
	if err != nil || errPayload != nil || doc == nil {
		t.Fatalf("valid document: %v, %v, %v", doc, errPayload, err)
	}
	if _, payload, err := ParsePlaybookYamlDocument(": [bad"); err == nil || payload["success"] != false {
		t.Fatalf("invalid document: %v, %v", payload, err)
	}
}

func TestPlaybookRunnerCancel(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)

	cmd, _, cancel := boundedHelperCommand(time.Minute, "hang")
	defer cancel()
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	const taskID = "task-cancel-me"
	runner.processes[taskID] = cmd

	if !runner.Cancel(taskID) {
		t.Fatal("Cancel() = false, want true for a running process")
	}
	_ = cmd.Wait()
	if runner.Cancel(taskID) {
		t.Fatal("Cancel() = true after the process was removed")
	}

	task, err := env.store.GetTask(taskID)
	if err != nil || task == nil || task.Status != "FAILED" || task.ProgressEta != "Cancelled by user" {
		t.Fatalf("cancelled task = %+v, %v", task, err)
	}
}

func TestPlaybookRunnerRunErrors(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = env.playbooksDir

	if _, _, err := runner.Run(context.Background(), RunRequest{Playbook: "../bad.yml"}); err == nil {
		t.Fatal("invalid playbook name should be rejected")
	}
	if _, _, err := runner.Run(context.Background(), RunRequest{}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing default playbook should fail, got %v", err)
	}
}

func TestPlaybookRunnerRunSpawnFailure(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = env.playbooksDir
	if _, err := CreatePlaybook(env.playbooksDir, "spawn.yml", "---\n[]\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	taskID, _, err := runner.Run(context.Background(), RunRequest{Playbook: "spawn.yml"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	task := waitForTaskStatus(t, env.store, taskID, "FAILED")
	if !strings.Contains(task.ProgressEta, "Failed to spawn") {
		t.Errorf("ProgressEta = %q, want a spawn failure", task.ProgressEta)
	}
}

func TestValidateAnsibleArgValue(t *testing.T) {
	valid := map[string]string{
		"web-01,db_*":     "web-01,db_*",
		"  web-01,db_*  ": "web-01,db_*",
		"all":             "all",
		`{"replicas":2}`:  `{"replicas":2}`,
	}
	for in, want := range valid {
		got, err := ValidateAnsibleArgValue(in)
		if err != nil || got != want {
			t.Errorf("ValidateAnsibleArgValue(%q) = %q, %v; want %q, nil", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "   ", "@file", " @/etc/passwd", "foo\nbar", "foo\rbar", "foo\x00bar", "foo\tbar", "foo\x7fbar"} {
		if got, err := ValidateAnsibleArgValue(bad); err == nil {
			t.Errorf("ValidateAnsibleArgValue(%q) = %q, nil; want an error", bad, got)
		}
	}
}

func TestPlaybookRunnerRejectsUnsafeArgs(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = env.playbooksDir
	if _, err := CreatePlaybook(env.playbooksDir, "safe.yml", "---\n- hosts: all\n  tasks: []\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	badRequests := []struct {
		name string
		req  RunRequest
		want string
	}{
		{"target @file", RunRequest{Playbook: "safe.yml", Target: "@/etc/passwd"}, "Invalid target"},
		{"target @ after trim", RunRequest{Playbook: "safe.yml", Target: "  @file"}, "Invalid target"},
		{"target newline", RunRequest{Playbook: "safe.yml", Target: "web-01\n--check"}, "Invalid target"},
		{"string extra vars @file", RunRequest{Playbook: "safe.yml", ExtraVars: "@/etc/passwd"}, "Invalid extraVars"},
		{"string extra vars newline", RunRequest{Playbook: "safe.yml", ExtraVars: "a=1\nb=2"}, "Invalid extraVars"},
		{"empty string extra vars", RunRequest{Playbook: "safe.yml", ExtraVars: "   "}, "Invalid extraVars"},
	}
	for _, tc := range badRequests {
		if _, _, err := runner.Run(context.Background(), tc.req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Run() error = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}

func TestPlaybookRunnerAcceptsSafeArgs(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = env.playbooksDir
	if _, err := CreatePlaybook(env.playbooksDir, "safe.yml", "---\n- hosts: all\n  tasks: []\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	binDir := filepath.Join(env.tempDir, "data", "ansible-venv", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	playbookBin := filepath.Join(binDir, "ansible-playbook")
	if err := os.WriteFile(playbookBin, []byte("#!/bin/sh\necho \"args: $@\"\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Object extra vars are JSON-encoded and passed through.
	id, _, err := runner.Run(context.Background(), RunRequest{
		Playbook:  "safe.yml",
		Target:    "web-01,db_*",
		ExtraVars: map[string]any{"replicas": 2},
	})
	if err != nil {
		t.Fatalf("Run() with safe object extra vars: %v", err)
	}
	task := waitForTaskStatus(t, env.store, id, "OK")
	var logs []string
	if err := json.Unmarshal(task.Logs, &logs); err != nil {
		t.Fatalf("Unmarshal logs: %v", err)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "--limit web-01,db_*") {
		t.Errorf("logs missing --limit target: %s", joined)
	}
	if !strings.Contains(joined, `--extra-vars {"replicas":2}`) {
		t.Errorf("logs missing JSON extra vars: %s", joined)
	}

	// String extra vars are still accepted.
	id, _, err = runner.Run(context.Background(), RunRequest{
		Playbook:  "safe.yml",
		ExtraVars: "region=eu",
	})
	if err != nil {
		t.Fatalf("Run() with safe string extra vars: %v", err)
	}
	task = waitForTaskStatus(t, env.store, id, "OK")
	logs = nil
	if err := json.Unmarshal(task.Logs, &logs); err != nil {
		t.Fatalf("Unmarshal logs: %v", err)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "--extra-vars region=eu") {
		t.Errorf("logs missing string extra vars: %s", joined)
	}
}

func TestPlaybookRunnerRunOutcomes(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = env.playbooksDir
	if _, err := CreatePlaybook(env.playbooksDir, "run-me.yml", "---\n- hosts: all\n  tasks: []\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	binDir := filepath.Join(env.tempDir, "data", "ansible-venv", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	playbookBin := filepath.Join(binDir, "ansible-playbook")
	if err := os.WriteFile(playbookBin, []byte("#!/bin/sh\necho 'TASK [boom]'\nexit 5\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	failedID, _, err := runner.Run(context.Background(), RunRequest{
		Playbook:  "run-me.yml",
		Target:    "srv-1",
		CheckMode: true,
		Tags:      "deploy",
		ExtraVars: map[string]any{"replicas": 2},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	waitForTaskStatus(t, env.store, failedID, "FAILED")

	if err := os.WriteFile(playbookBin, []byte("#!/bin/sh\necho \"args: $@\"\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	okID, _, err := runner.Run(context.Background(), RunRequest{Playbook: "run-me.yml", ExtraVars: "region=eu"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	task := waitForTaskStatus(t, env.store, okID, "OK")
	if task.ProgressEta != "Completed successfully" {
		t.Errorf("ProgressEta = %q", task.ProgressEta)
	}
	var logs []string
	if err := json.Unmarshal(task.Logs, &logs); err != nil {
		t.Fatalf("Unmarshal logs: %v", err)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "--extra-vars region=eu") {
		t.Errorf("logs do not contain the string extra vars: %s", joined)
	}
}
