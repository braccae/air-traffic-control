package websocket

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
)

// drainFrames pops every queued frame from the client and indexes it by type.
func drainFrames(t *testing.T, c *Client) map[string]map[string]any {
	t.Helper()
	frames := make(map[string]map[string]any)
	for len(c.send) > 0 {
		frame := nextFrame(t, c)
		typ, _ := frame["type"].(string)
		frames[typ] = frame
	}
	return frames
}

func TestSendInitialStatePopulatesFromStores(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:       "n1",
		Name:     "node-one",
		NodeJSON: json.RawMessage(`{"id":"n1","name":"node-one","ip":"192.0.2.10"}`),
	}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	if err := store.SaveTask(hostcache.Task{ID: "t1", Status: "running", Description: "deploy"}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	queue := ansqueue.New(store.SQLDB())
	if _, err := queue.Enqueue(ansqueue.Task{ID: "q1", Title: "queued task"}); err != nil {
		t.Fatalf("queue.Enqueue: %v", err)
	}

	h := NewHubWithOptions(HubOptions{Store: store, QueueStore: queue})
	c := newClientForTest(h)

	h.sendInitialState(c)

	frames := drainFrames(t, c)
	initFrame, ok := frames["init"]
	if !ok {
		t.Fatalf("no init frame queued, got frames %v", frames)
	}
	tasks, ok := initFrame["tasks"].([]any)
	if !ok || len(tasks) != 1 {
		t.Fatalf("init tasks = %v, want exactly the stored task", initFrame["tasks"])
	}
	if task, _ := tasks[0].(map[string]any); task["id"] != "t1" {
		t.Fatalf("init task id = %v, want t1", tasks[0])
	}
	nodes, ok := initFrame["nodes"].([]any)
	if !ok || len(nodes) != 1 {
		t.Fatalf("init nodes = %v, want exactly the stored host", initFrame["nodes"])
	}
	if node, _ := nodes[0].(map[string]any); node["name"] != "node-one" {
		t.Fatalf("init node name = %v, want node-one", nodes[0])
	}
	queueState, ok := initFrame["queue"].(map[string]any)
	if !ok {
		t.Fatalf("init queue = %v, want the queue snapshot", initFrame["queue"])
	}
	if queued, _ := queueState["tasks"].([]any); len(queued) != 1 {
		t.Fatalf("init queue tasks = %v, want one queued task", queueState["tasks"])
	}

	stateFrame, ok := frames["initial_state"]
	if !ok {
		t.Fatalf("no initial_state frame queued, got frames %v", frames)
	}
	if tasks, _ := stateFrame["tasks"].([]any); len(tasks) != 1 {
		t.Fatalf("initial_state tasks = %v, want one task", stateFrame["tasks"])
	}
}

func TestSendInitialStateSurvivesStoreErrors(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// Close only the SQL handle (leaving the Store non-nil) so both
	// GetAllTasks and GetAllHosts fail with a database error.
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("closing store database: %v", err)
	}

	h := NewHubWithOptions(HubOptions{Store: store})
	c := newClientForTest(h)

	// Both GetAllTasks and GetAllHosts fail on the closed handle: the payload
	// must still be queued with the baseline nodes instead of panicking.
	h.sendInitialState(c)

	frames := drainFrames(t, c)
	initFrame, ok := frames["init"]
	if !ok {
		t.Fatalf("no init frame queued after store errors, got frames %v", frames)
	}
	if tasks, _ := initFrame["tasks"].([]any); len(tasks) != 0 {
		t.Fatalf("init tasks = %v, want none after a store error", initFrame["tasks"])
	}
	if nodes, _ := initFrame["nodes"].([]any); len(nodes) == 0 {
		t.Fatal("init nodes is empty, want the baseline node objects after a store error")
	}
	if _, ok := frames["initial_state"]; !ok {
		t.Fatalf("no initial_state frame queued after store errors, got frames %v", frames)
	}
}
