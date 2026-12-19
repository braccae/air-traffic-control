package ansqueue

import (
	"net/http"
	"strings"
	"testing"
)

func TestAPIMethodNotAllowed(t *testing.T) {
	_, _, srv := newTestAPI(t, successExec())
	cases := []struct{ method, path string }{
		{http.MethodPut, "/api/queue"},
		{http.MethodGet, "/api/queue/task"},
		{http.MethodGet, "/api/queue/task/some-id"},
		{http.MethodGet, "/api/queue/execute"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp, body := doRequest(t, srv, tc.method, tc.path, "")
			if resp.StatusCode != http.StatusNotFound || body["success"] != false {
				t.Fatalf("status=%d body=%v", resp.StatusCode, body)
			}
			msg, _ := body["error"].(string)
			if !strings.Contains(msg, "API route not found") || !strings.Contains(msg, tc.path) {
				t.Fatalf("error = %q", msg)
			}
		})
	}
}

func TestAPIDeleteTaskEmptyID(t *testing.T) {
	_, _, srv := newTestAPI(t, successExec())
	resp, body := doRequest(t, srv, http.MethodDelete, "/api/queue/task/", "")
	if resp.StatusCode != http.StatusNotFound || body["success"] != false {
		t.Fatalf("status=%d body=%v", resp.StatusCode, body)
	}
}

func TestAPIExecuteInvalidJSONBody(t *testing.T) {
	_, _, srv := newTestAPI(t, successExec())
	resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/execute", "{")
	if resp.StatusCode != http.StatusBadRequest || body["error"] != "Invalid JSON body" {
		t.Fatalf("status=%d body=%v", resp.StatusCode, body)
	}
}

func TestAPINewAPIRejectsBrokenStore(t *testing.T) {
	if _, err := NewAPI(APIOptions{Store: New(nil)}); err == nil {
		t.Fatal("expected an error for a store with an init error")
	}
}

// TestAPIClosedStoreErrors: every handler must translate a store failure into a
// 500 JSON envelope instead of panicking or reporting success.
func TestAPIClosedStoreErrors(t *testing.T) {
	_, store, srv := newTestAPI(t, successExec())
	task := minimalTask()
	task.ID = "task-closed-api"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/queue/task", validTaskBody},
		{http.MethodDelete, "/api/queue", ""},
		{http.MethodDelete, "/api/queue/task/task-closed-api", ""},
		{http.MethodPost, "/api/queue/execute", `{"taskId":"task-closed-api"}`},
	} {
		resp, body := doRequest(t, srv, tc.method, tc.path, tc.body)
		if resp.StatusCode != http.StatusInternalServerError || body["success"] != false {
			t.Errorf("%s %s: status=%d body=%v", tc.method, tc.path, resp.StatusCode, body)
		}
	}
}
