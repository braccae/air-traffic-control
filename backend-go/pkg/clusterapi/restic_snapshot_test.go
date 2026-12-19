package clusterapi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

func newEventAPI(t *testing.T) (*API, *hostcache.Store, <-chan map[string]any) {
	t.Helper()
	events := make(chan map[string]any, 16)
	api, store := newTestAPI(t, Options{
		Broadcast: func(event map[string]any) { events <- event },
	})
	return api, store, events
}

func waitForEvent(t *testing.T, events <-chan map[string]any, eventType string) map[string]any {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-events:
			if event["type"] == eventType {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q event", eventType)
		}
	}
}

func TestResticSnapshotMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t, Options{})
	if rec := serveAPI(api, http.MethodGet, "/api/restic/snapshot", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestResticSnapshotWithoutStore(t *testing.T) {
	writeFakeBinary(t, "restic", `echo "restic 0.17.0"`)
	events := make(chan map[string]any, 8)
	api, err := NewAPI(Options{Broadcast: func(event map[string]any) { events <- event }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}

	// A malformed body is tolerated and the host falls back to the default.
	rec := serveAPI(api, http.MethodPost, "/api/restic/snapshot", strings.NewReader(`{"host":`))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Task hostcache.Task `json:"task"`
	}
	decodeBody(t, rec, &res)
	if res.Task.NodeTarget != "likes-it-cold" {
		t.Fatalf("expected default host, got %q", res.Task.NodeTarget)
	}

	final := waitForEvent(t, events, "task_updated")["task"].(hostcache.Task)
	if final.Status != "OK" || final.Progress != 100 {
		t.Fatalf("unexpected final task: %+v", final)
	}
}

func TestResticSnapshotBackgroundSuccess(t *testing.T) {
	writeFakeBinary(t, "restic", `echo "restic 0.17.0"`)
	api, store, events := newEventAPI(t)

	rec := serveAPI(api, http.MethodPost, "/api/restic/snapshot", strings.NewReader(`{"host":"node-1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Success bool           `json:"success"`
		Task    hostcache.Task `json:"task"`
	}
	decodeBody(t, rec, &res)
	if !res.Success || res.Task.Status != "RUNNING" || res.Task.Progress != 20 {
		t.Fatalf("expected initial RUNNING snapshot, got %+v", res.Task)
	}
	if res.Task.NodeTarget != "node-1" || !strings.Contains(string(res.Task.Logs), "Connecting to backup repository for node-1") {
		t.Fatalf("unexpected initial task: %+v", res.Task)
	}

	final := waitForEvent(t, events, "task_updated")["task"].(hostcache.Task)
	if final.Status != "OK" || final.Progress != 100 || final.ProgressEta != "Snapshot verified" {
		t.Fatalf("unexpected final task: %+v", final)
	}
	if !strings.Contains(string(final.Logs), "Verified repository: restic 0.17.0") {
		t.Fatalf("unexpected final logs: %s", final.Logs)
	}

	persisted, err := store.GetTask(final.ID)
	if err != nil || persisted == nil || persisted.Status != "OK" {
		t.Fatalf("expected persisted final task, got %+v (err %v)", persisted, err)
	}
}

func TestResticSnapshotBackgroundFailure(t *testing.T) {
	writeFakeBinary(t, "restic", `echo "repository is unavailable" >&2; exit 1`)
	api, _, events := newEventAPI(t)

	rec := serveAPI(api, http.MethodPost, "/api/restic/snapshot", strings.NewReader(`{"host":"node-2"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	final := waitForEvent(t, events, "task_updated")["task"].(hostcache.Task)
	if final.Status != "FAILED" || final.Progress != 100 {
		t.Fatalf("unexpected final task: %+v", final)
	}
	if !strings.Contains(final.ProgressEta, "Failed: repository is unavailable") {
		t.Fatalf("unexpected progress eta: %q", final.ProgressEta)
	}
	if !strings.Contains(string(final.Logs), "restic check failed: repository is unavailable") {
		t.Fatalf("unexpected final logs: %s", final.Logs)
	}
}

func TestResticSnapshotBackgroundFailureWithoutOutput(t *testing.T) {
	writeFakeBinary(t, "restic", `exit 3`)
	api, _, events := newEventAPI(t)

	if rec := serveAPI(api, http.MethodPost, "/api/restic/snapshot", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	final := waitForEvent(t, events, "task_updated")["task"].(hostcache.Task)
	if final.Status != "FAILED" || !strings.Contains(final.ProgressEta, "exit status 3") {
		t.Fatalf("expected command error detail, got %+v", final)
	}
}
