package nodeapi

import (
	"path/filepath"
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
