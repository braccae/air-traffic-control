package nodeapi

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
)

// TestStagePluginTaskCarriesPluginSecretsAndPortDefaults drives
// stagePluginTaskID with a connection plugin whose compiler masks a secret,
// covering the secrets merge and the port fallback.
func TestStagePluginTaskCarriesPluginSecretsAndPortDefaults(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	queue := ansqueue.New(store.SQLDB())

	api := &API{
		store:      store,
		queueStore: queue,
		now:        func() time.Time { return time.UnixMilli(1700000000000) },
	}

	node := NewObject()
	node.SetString("id", "node-no-port")
	node.SetString("name", "no-port")
	node.SetString("shortName", "no-port")
	node.SetString("ip", "192.168.1.70")

	id, err := api.stagePluginTaskID(
		node,
		"connection",
		"connection/ssh",
		"authorize_key",
		map[string]any{"public_key": "ssh-ed25519 AAAAC3Nza test"},
		"Authorize key",
		"ansible.builtin.lineinfile",
		nil,
		true,
		nil,
	)
	if err != nil {
		t.Fatalf("stagePluginTaskID: %v", err)
	}
	if id == "" {
		t.Fatal("expected an enqueued task id")
	}

	snapshot := queue.Snapshot()
	if len(snapshot.Tasks) != 1 {
		t.Fatalf("queued tasks = %d, want 1", len(snapshot.Tasks))
	}
	task := snapshot.Tasks[0]
	if task.TargetSSHPort != 22 {
		t.Errorf("TargetSSHPort = %d, want the 22 default", task.TargetSSHPort)
	}
	if task.SecretsMasked["public_key"] == "" {
		t.Errorf("SecretsMasked = %+v, want the masked public_key", task.SecretsMasked)
	}
}

// TestStagePluginTaskKeepsBecomeAtTaskLevel is the regression guard for the
// become-as-module-parameter bug: a service mutation keeps become on the step,
// never inside the module parameters, and the generated playbook renders it as
// a task keyword.
func TestStagePluginTaskKeepsBecomeAtTaskLevel(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	queue := ansqueue.New(store.SQLDB())

	api := &API{
		store:      store,
		queueStore: queue,
		now:        func() time.Time { return time.UnixMilli(1700000000000) },
	}

	node := NewObject()
	node.SetString("id", "node-become")
	node.SetString("name", "become-host")
	node.SetString("shortName", "become-host")
	node.SetString("ip", "192.168.1.71")
	node.SetString("sshUser", "core")

	if _, err := api.stagePluginTaskID(
		node,
		"system",
		"system/service",
		"restart",
		map[string]any{"name": "smbd"},
		"Restart smbd",
		"ansible.builtin.systemd_service",
		nil,
		true,
		nil,
	); err != nil {
		t.Fatalf("stagePluginTaskID: %v", err)
	}

	snapshot := queue.Snapshot()
	if len(snapshot.Tasks) != 1 || len(snapshot.Tasks[0].Steps) != 1 {
		t.Fatalf("queued tasks = %+v, want one task with one step", snapshot.Tasks)
	}
	step := snapshot.Tasks[0].Steps[0]
	if step.Become == nil || !*step.Become {
		t.Fatalf("step become = %v, want task-level true", step.Become)
	}
	if _, ok := step.Parameters["become"]; ok {
		t.Fatalf("become leaked into module parameters: %+v", step.Parameters)
	}

	playbook := ansqueue.CompileOnTheFlyPlaybook(snapshot.Tasks[0])
	if !strings.Contains(playbook, "      become: true\n") {
		t.Fatalf("playbook missing task-level become:\n%s", playbook)
	}
	moduleBlock := playbook[strings.Index(playbook, "ansible.builtin.systemd_service:"):]
	if strings.Contains(moduleBlock, "become") {
		t.Fatalf("become rendered as a module argument:\n%s", playbook)
	}
}
