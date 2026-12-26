package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

func newTestQueueStore(t *testing.T) *ansqueue.Store {
	t.Helper()
	store, err := ansqueue.Open(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatalf("open queue store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func findQueuedTask(t *testing.T, store *ansqueue.Store, id string) ansqueue.Task {
	t.Helper()
	for _, task := range store.Snapshot().Tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("task %s not found in queue", id)
	return ansqueue.Task{}
}

func TestAnsQueueStagerConvertsStepsAndNeverExecutes(t *testing.T) {
	qStore := newTestQueueStore(t)
	stager := NewAnsQueueStager(qStore)

	pkgParams := map[string]any{"name": "vim", "state": "present"}
	steps := []plugin.TaskStep{
		{
			Name:         "ensure package vim",
			Module:       "ansible.builtin.package",
			Params:       pkgParams,
			IgnoreErrors: true,
			NoLog:        true,
			DelegateTo:   "localhost",
			Become:       plugin.BoolPtr(false),
			BecomeUser:   "ops",
			BecomeMethod: "sudo",
		},
		{Name: "ensure service nginx", Module: "ansible.builtin.service", Params: map[string]any{"name": "nginx", "state": "started", "enabled": true}},
		{Name: "ensure mount /data", Module: "ansible.posix.mount", Params: map[string]any{"path": "/data", "state": "mounted", "fstype": "ext4"}},
		{Name: "ensure sysctl vm.swappiness", Module: "ansible.posix.sysctl", Params: map[string]any{"name": "vm.swappiness", "value": "10", "state": "present", "reload": true}},
	}

	taskID, err := stager.Stage(context.Background(), StageRequest{
		HostID:     "node-alpha",
		Hostname:   "alpha.local",
		RevisionID: "rev_0123456789abcdef",
		Steps:      steps,
	})
	if err != nil || taskID == "" {
		t.Fatalf("Stage = %q, %v; want task ID", taskID, err)
	}
	// Mutating caller params after staging must not alter the queued task.
	pkgParams["state"] = "absent"

	task := findQueuedTask(t, qStore, taskID)
	if task.Status != ansqueue.StatusStaged || task.ExecutedAt != 0 || task.Error != "" {
		t.Fatalf("task status = %+v, want staged without execution", task)
	}
	if task.Category != "gitops" || task.TargetNodeID != "node-alpha" ||
		task.TargetNodeName != "alpha.local" || task.TargetHostRoute != "alpha.local" ||
		task.PrimaryModule != "ansible.builtin.package" || !task.BecomeEnabled() {
		t.Fatalf("task metadata = %+v", task)
	}
	if task.Title != "GitOps reconcile: alpha.local (revision rev_01234567)" {
		t.Fatalf("task title = %q", task.Title)
	}
	if len(task.Steps) != 4 {
		t.Fatalf("len(steps) = %d, want 4", len(task.Steps))
	}
	s0 := task.Steps[0]
	if s0.Name != "ensure package vim" || s0.Module != "ansible.builtin.package" ||
		s0.Parameters["name"] != "vim" || s0.Parameters["state"] != "present" ||
		!s0.IgnoreErrors || !s0.NoLog || s0.DelegateTo != "localhost" ||
		s0.Become == nil || *s0.Become || s0.BecomeUser != "ops" || s0.BecomeMethod != "sudo" {
		t.Fatalf("step 0 = %+v", s0)
	}
	if task.Steps[1].Module != "ansible.builtin.service" || task.Steps[1].Parameters["state"] != "started" ||
		task.Steps[2].Module != "ansible.posix.mount" || task.Steps[2].Parameters["fstype"] != "ext4" ||
		task.Steps[3].Module != "ansible.posix.sysctl" || task.Steps[3].Parameters["reload"] != true {
		t.Fatalf("converted steps = %+v", task.Steps)
	}

	compiled := ansqueue.CompileOnTheFlyPlaybook(task)
	if strings.Contains(compiled, "ansible.builtin.shell") || strings.Contains(compiled, "ansible.builtin.command") {
		t.Fatalf("compiled playbook contains shell/command:\n%s", compiled)
	}

	// Stage without RevisionID uses clean title without revision suffix.
	noRevID, err := stager.Stage(context.Background(), StageRequest{
		HostID:   "node-beta",
		Hostname: "beta.local",
		Steps:    []plugin.TaskStep{{Name: "ensure package git", Module: "ansible.builtin.package"}},
	})
	if err != nil {
		t.Fatalf("Stage without revision: %v", err)
	}
	noRevTask := findQueuedTask(t, qStore, noRevID)
	if noRevTask.Title != "GitOps reconcile: beta.local" || noRevTask.Steps[0].Parameters == nil {
		t.Fatalf("no-revision task = %+v", noRevTask)
	}

	snap := qStore.Snapshot()
	if snap.IsRunning || qStore.StagedCount() != 2 || len(snap.Tasks) != 2 {
		t.Fatalf("queue state = %+v, staged=%d", snap, qStore.StagedCount())
	}
	execs, err := qStore.ListExecutions(0)
	if err != nil || len(execs) != 0 {
		t.Fatalf("stager recorded executions: %+v, %v", execs, err)
	}
}

func TestAnsQueueStagerValidationAndErrors(t *testing.T) {
	secret := "super-secret-value-xyz"
	ctx := context.Background()
	validStep := []plugin.TaskStep{{Name: "ensure git", Module: "ansible.builtin.package", Params: map[string]any{"name": "git", "state": "present"}}}

	var nilStager *ansqueueStager
	if _, err := nilStager.Stage(ctx, StageRequest{HostID: "h1", Hostname: "host1", Steps: validStep}); err == nil {
		t.Fatal("nil stager succeeded")
	}
	if _, err := NewAnsQueueStager(nil).Stage(ctx, StageRequest{HostID: "h1", Hostname: "host1", Steps: validStep}); err == nil {
		t.Fatal("nil store succeeded")
	}

	qStore := newTestQueueStore(t)
	stager := NewAnsQueueStager(qStore)

	if _, err := stager.Stage(nil, StageRequest{HostID: "h1", Hostname: "host1", Steps: validStep}); err == nil {
		t.Fatal("nil context succeeded")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := stager.Stage(canceled, StageRequest{HostID: "h1", Hostname: "host1", Steps: validStep}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}

	cases := []struct {
		name string
		req  StageRequest
	}{
		{"empty hostID", StageRequest{Hostname: "host1", Steps: validStep}},
		{"whitespace hostID", StageRequest{HostID: "   ", Hostname: "host1", Steps: validStep}},
		{"ctrl hostID", StageRequest{HostID: "h\n" + secret, Hostname: "host1", Steps: validStep}},
		{"empty hostname", StageRequest{HostID: "h1", Steps: validStep}},
		{"ctrl hostname", StageRequest{HostID: "h1", Hostname: "host\r" + secret, Steps: validStep}},
		{"ctrl revisionID", StageRequest{HostID: "h1", Hostname: "host1", RevisionID: "rev\n" + secret, Steps: validStep}},
		{"no steps", StageRequest{HostID: "h1", Hostname: "host1"}},
		{"empty module", StageRequest{HostID: "h1", Hostname: "host1", Steps: []plugin.TaskStep{{Name: secret, Module: " "}}}},
		{"shell module", StageRequest{HostID: "h1", Hostname: "host1", Steps: []plugin.TaskStep{{Name: secret, Module: "ansible.builtin.shell"}}}},
		{"command module", StageRequest{HostID: "h1", Hostname: "host1", Steps: []plugin.TaskStep{{Name: secret, Module: "command"}}}},
		{"raw module", StageRequest{HostID: "h1", Hostname: "host1", Steps: []plugin.TaskStep{{Name: secret, Module: "ansible.builtin.raw"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, err := stager.Stage(ctx, tc.req)
			if err == nil || id != "" {
				t.Fatalf("Stage succeeded: id=%q err=%v", id, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error echoed input: %v", err)
			}
		})
	}
	if len(qStore.Snapshot().Tasks) != 0 {
		t.Fatalf("invalid stages enqueued tasks: %+v", qStore.Snapshot().Tasks)
	}

	// Enqueue error path wraps error with "stage gitops task: ".
	brokenStore := ansqueue.New(nil)
	if _, err := NewAnsQueueStager(brokenStore).Stage(ctx, StageRequest{HostID: "h1", Hostname: "host1", Steps: validStep}); err == nil || !strings.HasPrefix(err.Error(), "stage gitops task: ") {
		t.Fatalf("broken store err = %v, want stage gitops task prefix", err)
	}
}

func TestAnsQueueStagerWithReconciler(t *testing.T) {
	qStore := newTestQueueStore(t)
	m := mustParse(t, manifestHeader+"defaults:\n  packages:\n    git: present\n")
	cache := &fakeCache{
		hosts:    []hostcache.NodeRecord{host("h1", "alpha", "")},
		sections: map[string]json.RawMessage{"h1/packages": []byte(`[]`)},
	}
	rec := NewReconciler(cache, NewAnsQueueStager(qStore), fixedNow)
	res, err := rec.Reconcile(context.Background(), m, "rev_reconcile123", true)
	if err != nil || res.Mode != ModeStaged || res.StagedTasks != 1 || len(res.StagedTaskIDs) != 1 {
		t.Fatalf("Reconcile = %+v, %v", res, err)
	}
	task := findQueuedTask(t, qStore, res.StagedTaskIDs[0])
	if task.Status != ansqueue.StatusStaged || task.Category != "gitops" || len(task.Steps) != 1 || task.Steps[0].Module != "ansible.builtin.package" {
		t.Fatalf("staged reconcile task = %+v", task)
	}
}
