package ansqueue

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failingBody is an io.ReadCloser whose Read always errors, exercising the
// non-MaxBytes read failure arm of handleTask.
type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("read boom") }
func (failingBody) Close() error             { return nil }

func TestHandleTaskBodyReadError(t *testing.T) {
	store := newTestStore(t)
	api, err := NewAPI(APIOptions{Store: store})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/queue/task", nil)
	req.Body = failingBody{}
	rec := httptest.NewRecorder()
	api.handleTask(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "Invalid task payload") {
		t.Fatalf("error = %q", msg)
	}
}

// TestAPIWrappedStepWithoutParams: a wrapped plugin payload step that carries
// neither params nor parameters must still produce an empty parameter map.
func TestAPIWrappedStepWithoutParams(t *testing.T) {
	_, _, srv := newTestAPI(t, successExec())
	payload := `{"nodeId":"node-w","task":{"name":"Wrapped","steps":[{"name":"No params","module":"ansible.builtin.ping"}]}}`
	resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/task", payload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body = %v", resp.StatusCode, body)
	}
	task, _ := body["task"].(map[string]any)
	steps, _ := task["steps"].([]any)
	if len(steps) != 1 {
		t.Fatalf("steps = %v", task["steps"])
	}
	params, ok := steps[0].(map[string]any)["parameters"].(map[string]any)
	if !ok || len(params) != 0 {
		t.Fatalf("parameters = %#v, want an empty object", steps[0].(map[string]any)["parameters"])
	}
}

// TestHandleExecuteResolvesDefaultInventory covers both inventory-resolution
// arms of handleExecute: deriving the workdir when unset, and discovering the
// shared tailnet inventory file.
func TestHandleExecuteResolvesDefaultInventory(t *testing.T) {
	t.Run("workdir resolved from cwd", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)

		store := newTestStore(t)
		api, err := NewAPI(APIOptions{Store: store, RunOptions: Options{Exec: successExec()}})
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		api.Register(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)

		resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/execute", "{}")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d body = %v", resp.StatusCode, body)
		}
	})

	t.Run("default inventory exists", func(t *testing.T) {
		workdir := t.TempDir()
		inv := filepath.Join(workdir, "inventory", "tailscale_inventory.py")
		if err := os.MkdirAll(filepath.Dir(inv), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inv, []byte("#!/usr/bin/env python3\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		store := newTestStore(t)
		api, err := NewAPI(APIOptions{Store: store, RunOptions: Options{WorkDir: workdir, Exec: successExec()}})
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		api.Register(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)

		resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/execute", "{}")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d body = %v", resp.StatusCode, body)
		}
	})
}

// TestEmitQueueUpdatedBroadcast covers the websocket hook fired after a queue
// mutation.
func TestEmitQueueUpdatedBroadcast(t *testing.T) {
	store := newTestStore(t)
	var events []map[string]any
	api, err := NewAPI(APIOptions{
		Store:     store,
		Broadcast: func(e map[string]any) { events = append(events, e) },
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/task", validTaskBody); resp.StatusCode != http.StatusOK {
		t.Fatalf("enqueue status = %d body = %v", resp.StatusCode, body)
	}

	if len(events) != 1 || events[0]["type"] != "queue_updated" {
		t.Fatalf("broadcast events = %v", events)
	}
	queue, _ := events[0]["queue"].(QueueState)
	if len(queue.Tasks) != 1 {
		t.Fatalf("queue_updated payload = %#v", events[0]["queue"])
	}
}
