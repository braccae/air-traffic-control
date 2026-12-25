package playbooklib

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ansqueue"
)

func newStagerStore(t *testing.T) *ansqueue.Store {
	t.Helper()
	store, err := ansqueue.Open(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatalf("open queue store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func stageJob(t *testing.T, stager QueueStager, store *ansqueue.Store, jobID string, params map[string]any, checkMode bool) (StageReceipt, ansqueue.Task) {
	t.Helper()
	rendered, err := Render(jobID, RenderRequest{TargetHost: "node-01.example", CheckMode: checkMode, Params: params})
	if err != nil {
		t.Fatalf("Render(%s): %v", jobID, err)
	}
	receipt, err := stager.StageTask(context.Background(), StageRequest{
		JobID: jobID, TargetHost: rendered.TargetHost, CheckMode: rendered.CheckMode,
		Params: params, YAML: rendered.YAML,
	})
	if err != nil {
		t.Fatalf("StageTask(%s): %v", jobID, err)
	}
	if !receipt.Staged || receipt.TaskID == "" || receipt.JobID != jobID ||
		receipt.TargetHost != "node-01.example" || receipt.CheckMode != checkMode {
		t.Fatalf("StageReceipt(%s) = %+v", jobID, receipt)
	}
	for _, task := range store.Snapshot().Tasks {
		if task.ID == receipt.TaskID {
			return receipt, task
		}
	}
	t.Fatalf("staged task %s not found in queue", receipt.TaskID)
	return StageReceipt{}, ansqueue.Task{}
}

func TestAnsQueueStagerStagesAllCatalogJobsWithoutExecuting(t *testing.T) {
	store := newStagerStore(t)
	stager := NewAnsQueueStager(store)
	cases := []struct {
		jobID     string
		params    map[string]any
		steps     int
		module    string
		firstArgv string
		readOnly  bool
	}{
		{"security-patching", map[string]any{"manager": "apt"}, 1, "ansible.builtin.apt", "", false},
		{"security-patching", map[string]any{"manager": "dnf", "securityOnly": true}, 1, "ansible.builtin.dnf", "", false},
		{"security-patching", map[string]any{"manager": "apk"}, 1, "ansible.builtin.command", "apk upgrade --no-cache", false},
		{"container-prune", map[string]any{"runtime": "docker", "olderThanHours": 48}, 1, "ansible.builtin.command", "docker system prune -f --filter until=48h", false},
		{"journal-vacuum", map[string]any{"retentionDays": 7, "maxSizeMB": 250}, 2, "ansible.builtin.command", "journalctl --vacuum-time=7d", false},
		{"ntp-sync", map[string]any{"service": "chronyd"}, 1, "ansible.builtin.systemd", "", false},
		{"ntp-sync", map[string]any{"checkOnly": true}, 1, "ansible.builtin.command", "timedatectl show --property=NTPSynchronized", true},
		{"firewall-audit", map[string]any{"backend": "nftables"}, 1, "ansible.builtin.command", "nft list ruleset", true},
		{"disk-health-check", map[string]any{"device": "/dev/nvme0n1", "test": "long"}, 2, "ansible.builtin.command", "smartctl -H /dev/nvme0n1", true},
	}
	for _, tc := range cases {
		receipt, task := stageJob(t, stager, store, tc.jobID, tc.params, false)
		if task.ID != receipt.TaskID || task.Status != ansqueue.StatusStaged || task.ExecutedAt != 0 || task.Error != "" {
			t.Fatalf("%s task not staged cleanly: %+v", tc.jobID, task)
		}
		if task.TargetNodeName != "node-01.example" || task.TargetHostRoute != "node-01.example" {
			t.Fatalf("%s target fields = %q/%q", tc.jobID, task.TargetNodeName, task.TargetHostRoute)
		}
		if task.Category != "playbook-library" || task.PrimaryModule != tc.module || !task.BecomeEnabled() || task.Title == "" {
			t.Fatalf("%s task metadata = %+v", tc.jobID, task)
		}
		if len(task.Steps) != tc.steps || task.Steps[0].Module != tc.module {
			t.Fatalf("%s steps = %+v, want %d starting with %s", tc.jobID, task.Steps, tc.steps, tc.module)
		}
		for _, step := range task.Steps {
			if step.Module == "" || step.Name == "" || step.Parameters == nil || step.CheckMode != nil {
				t.Fatalf("%s incomplete or check-mode step: %+v", tc.jobID, step)
			}
		}
		if tc.firstArgv != "" {
			raw, ok := task.Steps[0].Parameters["argv"].([]any)
			if !ok {
				t.Fatalf("%s argv = %#v", tc.jobID, task.Steps[0].Parameters["argv"])
			}
			parts := make([]string, len(raw))
			for i, arg := range raw {
				parts[i] = arg.(string)
			}
			if got := strings.Join(parts, " "); got != tc.firstArgv {
				t.Fatalf("%s argv = %q, want %q", tc.jobID, got, tc.firstArgv)
			}
		}
		if tc.readOnly && task.Steps[0].ChangedWhen != false {
			t.Fatalf("%s read-only step lost changed_when:false: %+v", tc.jobID, task.Steps[0])
		}
	}
	for _, id := range expectedIDs {
		if _, ok := GetJob(id); !ok {
			t.Fatalf("catalog job %s missing", id)
		}
	}
	snapshot := store.Snapshot()
	if snapshot.IsRunning || len(snapshot.Tasks) != len(cases) || store.StagedCount() != len(cases) {
		t.Fatalf("queue state = %+v, staged=%d", snapshot, store.StagedCount())
	}
	executions, err := store.ListExecutions(0)
	if err != nil || len(executions) != 0 {
		t.Fatalf("stager recorded executions: %+v, %v", executions, err)
	}
}

func TestAnsQueueStagerCheckModeThroughCompiler(t *testing.T) {
	store := newStagerStore(t)
	stager := NewAnsQueueStager(store)
	for _, jobID := range expectedIDs {
		for _, checkMode := range []bool{false, true} {
			_, task := stageJob(t, stager, store, jobID, nil, checkMode)
			compiled := ansqueue.CompileOnTheFlyPlaybook(task)
			wantLines := 0
			if checkMode {
				wantLines = len(task.Steps)
			}
			if got := strings.Count(compiled, "      check_mode: true\n"); got != wantLines {
				t.Fatalf("%s check=%v check_mode lines = %d, want %d:\n%s", jobID, checkMode, got, wantLines, compiled)
			}
			if strings.Contains(compiled, "ansible.builtin.shell") || strings.Contains(compiled, "failed_when") {
				t.Fatalf("%s compiled playbook violated invariants:\n%s", jobID, compiled)
			}
		}
	}
}

func TestAnsQueueStagerFailsClosedWithoutEchoingInput(t *testing.T) {
	secret := "super-secret-value-123"
	rendered, err := Render("security-patching", RenderRequest{TargetHost: "h1", CheckMode: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := NewAnsQueueStager(nil).StageTask(ctx, StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: rendered.YAML}); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("nil store error = %v", err)
	}
	var nilStager *ansqueueStager
	if _, err := nilStager.StageTask(ctx, StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: rendered.YAML}); err == nil {
		t.Fatal("nil stager succeeded")
	}

	store := newStagerStore(t)
	stager := NewAnsQueueStager(store)
	if _, err := stager.StageTask(nil, StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: rendered.YAML}); err == nil {
		t.Fatal("nil context succeeded")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := stager.StageTask(cancelled, StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: rendered.YAML}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context error = %v", err)
	}
	cases := []struct {
		name string
		req  StageRequest
	}{
		{"unknown job", StageRequest{JobID: secret, TargetHost: "h1", YAML: rendered.YAML}},
		{"invalid host", StageRequest{JobID: "security-patching", TargetHost: "bad " + secret, YAML: rendered.YAML}},
		{"malformed yaml", StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: "tasks: [" + secret}},
		{"task without module", StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: "- name: p\n  hosts: h1\n  tasks:\n  - name: " + secret + "\n"}},
		{"bad check_mode type", StageRequest{JobID: "security-patching", TargetHost: "h1", YAML: "- name: p\n  hosts: h1\n  tasks:\n  - name: " + secret + "\n    check_mode: " + secret + "\n    ansible.builtin.apt: {}\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			receipt, err := stager.StageTask(ctx, tc.req)
			if err == nil || receipt.Staged || receipt.TaskID != "" {
				t.Fatalf("StageTask succeeded or returned receipt: %+v, %v", receipt, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error echoed user input: %v", err)
			}
		})
	}
	if len(store.Snapshot().Tasks) != 0 {
		t.Fatalf("invalid stages enqueued tasks: %+v", store.Snapshot().Tasks)
	}
}
