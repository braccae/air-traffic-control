package ansqueue

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecuteTaskOneByOneRejectsUnsafePlaybookRunArgs(t *testing.T) {
	cases := []struct {
		name string
		run  PlaybookRun
	}{
		{"target @file", PlaybookRun{Playbook: "site.yml", Target: "@/etc/passwd"}},
		{"target newline", PlaybookRun{Playbook: "site.yml", Target: "web-01\n--check"}},
		{"tags @file", PlaybookRun{Playbook: "site.yml", Tags: "@/etc/passwd"}},
		{"tags newline", PlaybookRun{Playbook: "site.yml", Tags: "a\nb"}},
		{"extraVars @file", PlaybookRun{Playbook: "site.yml", ExtraVars: "@/etc/passwd"}},
		{"extraVars newline", PlaybookRun{Playbook: "site.yml", ExtraVars: "a=1\nb=2"}},
		{"extraVars blank", PlaybookRun{Playbook: "site.yml", ExtraVars: "   "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			writePlaybook(t, workdir, "site.yml")
			called := false
			task := minimalTask()
			task.PlaybookRun = &tc.run
			res, err := ExecuteTaskOneByOne(context.Background(), task, Options{
				WorkDir: workdir,
				Exec: func(context.Context, string, []string, ExecOptions) (ExecResult, error) {
					called = true
					return ExecResult{Stdout: okPayload}, nil
				},
			})
			if err != nil {
				t.Fatalf("ExecuteTaskOneByOne: %v", err)
			}
			if called {
				t.Fatal("ansible was invoked for invalid PlaybookRun args")
			}
			if res.Success || !res.Failed || res.Error == "" {
				t.Fatalf("result = %+v, want a failed validation result with an error", res)
			}
		})
	}
}

func TestExecuteTaskOneByOneAcceptsSafePlaybookRunArgs(t *testing.T) {
	cases := []struct {
		name     string
		run      PlaybookRun
		wantArgs []string
		notArgs  []string
	}{
		{name: "target all", run: PlaybookRun{Playbook: "site.yml", Target: "all"}, notArgs: []string{"--limit"}},
		{name: "empty target", run: PlaybookRun{Playbook: "site.yml"}, notArgs: []string{"--limit"}},
		{name: "pattern target", run: PlaybookRun{Playbook: "site.yml", Target: "web-01,db_*"}, wantArgs: []string{"--limit web-01,db_*"}},
		{name: "tag list", run: PlaybookRun{Playbook: "site.yml", Tags: "deploy,!never"}, wantArgs: []string{"--tags deploy,!never"}},
		{name: "string extraVars", run: PlaybookRun{Playbook: "site.yml", ExtraVars: "region=eu"}, wantArgs: []string{"--extra-vars region=eu"}},
		{name: "object extraVars", run: PlaybookRun{Playbook: "site.yml", ExtraVars: map[string]any{"replicas": 2}}, wantArgs: []string{`--extra-vars {"replicas":2}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			writePlaybook(t, workdir, "site.yml")
			var args []string
			called := false
			task := minimalTask()
			task.PlaybookRun = &tc.run
			res, err := ExecuteTaskOneByOne(context.Background(), task, Options{
				WorkDir:       workdir,
				InventoryPath: filepath.Join(workdir, "inventory.ini"),
				Exec: func(_ context.Context, _ string, got []string, _ ExecOptions) (ExecResult, error) {
					called = true
					args = append([]string(nil), got...)
					return ExecResult{Stdout: okPayload}, nil
				},
			})
			if err != nil {
				t.Fatalf("ExecuteTaskOneByOne: %v", err)
			}
			if !called || !res.Success || res.Failed {
				t.Fatalf("result = %+v, called = %v", res, called)
			}
			joined := strings.Join(args, " ")
			for _, want := range tc.wantArgs {
				if !strings.Contains(joined, want) {
					t.Errorf("args %q missing %q", joined, want)
				}
			}
			for _, notWant := range tc.notArgs {
				if strings.Contains(joined, notWant) {
					t.Errorf("args %q unexpectedly contain %q", joined, notWant)
				}
			}
		})
	}
}
