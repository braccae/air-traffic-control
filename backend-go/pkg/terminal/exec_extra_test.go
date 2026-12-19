package terminal_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/terminal"
)

// valueStore is a non-pointer Store implementation: isNilInterface must treat
// it as present (struct kind) rather than nil.
type valueStore struct {
	saved *int
}

func (s valueStore) SaveTask(hostcache.Task) error {
	(*s.saved)++
	return nil
}

func decodeExec(t *testing.T, rec *httptest.ResponseRecorder) terminal.ExecResult {
	t.Helper()
	var res terminal.ExecResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to decode response %q: %v", rec.Body.String(), err)
	}
	return res
}

func TestTerminalExec_MethodNotAllowed(t *testing.T) {
	api := terminal.NewAPI(nil, nil, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/terminal/exec", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
	res := decodeExec(t, rec)
	if res.Success || res.Error != "method not allowed" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestTerminalExec_InvalidBody(t *testing.T) {
	api := terminal.NewAPI(nil, nil, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", bytes.NewBufferString("{not json"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	res := decodeExec(t, rec)
	if res.Success || !strings.Contains(res.Error, "invalid request body") {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestTerminalExec_UnknownHostWithoutRunner(t *testing.T) {
	api := terminal.NewAPI(nil, nil, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "frobnicate", "host": "ghost-host"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	res := decodeExec(t, rec)
	if res.Success || res.ExitCode != 127 {
		t.Fatalf("expected fallback command-not-found result, got %+v", res)
	}
	if !strings.Contains(res.Output, "command not found") {
		t.Fatalf("unexpected output: %q", res.Output)
	}
}

func TestTerminalExec_UnknownHostWithRunner(t *testing.T) {
	runner := &mockRunner{out: "remote-ok"}
	api := terminal.NewAPI(nil, runner, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "uname", "host": "ghost-host"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	res := decodeExec(t, rec)
	if !res.Success || res.Output != "remote-ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if runner.lastCmd != "uname 2>&1" {
		t.Fatalf("runner received %q", runner.lastCmd)
	}
}

func TestTerminalExec_UserOverrideWithoutNode(t *testing.T) {
	// No resolver and an unknown host: the user override must not panic on a
	// nil target, and the empty command still returns a successful result.
	api := terminal.NewAPI(nil, nil, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "", "host": "ghost-host", "user": "apps"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	res := decodeExec(t, rec)
	if !res.Success || res.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestTerminalExec_RunnerErrorWithOutput(t *testing.T) {
	runner := &mockRunner{out: "permission denied\n", err: fmt.Errorf("exit status 1")}
	store := &mockStore{}
	api := terminal.NewAPI(nil, runner, store)
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "cat /root/secret", "host": "localhost"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	res := decodeExec(t, rec)
	if res.Success || res.ExitCode != 1 || res.Error != "permission denied" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Stderr != "permission denied" {
		t.Fatalf("expected stderr to carry the output, got %q", res.Stderr)
	}
	last := store.tasks[len(store.tasks)-1]
	if last.Status != "FAILED" {
		t.Fatalf("expected FAILED task, got %s", last.Status)
	}
}

func TestTerminalExec_NonPointerStoreIsUsed(t *testing.T) {
	saved := 0
	runner := &mockRunner{out: "ok\n"}
	api := terminal.NewAPI(nil, runner, valueStore{saved: &saved})
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "true", "host": "localhost"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	res := decodeExec(t, rec)
	if !res.Success {
		t.Fatalf("unexpected result: %+v", res)
	}
	if saved < 2 {
		t.Fatalf("expected the value store to receive running + final task, got %d", saved)
	}
}

func TestTerminalExec_CorruptNodeFallsBackToOriginal(t *testing.T) {
	// MarshalJSON emits the raw stored bytes without validating them, so a
	// corrupt value makes the clone's ParseObject fail and the handler must
	// keep using the original node.
	node := nodeapi.NewObject()
	node.SetString("id", "node-corrupt")
	node.SetString("ip", "10.0.0.7")
	node.Set("broken", json.RawMessage("{"))

	api := terminal.NewAPI(&mockResolver{node: node}, &mockRunner{}, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "", "host": "node-corrupt", "user": "apps"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	res := decodeExec(t, rec)
	if !res.Success || res.NodeID != "node-corrupt" {
		t.Fatalf("unexpected result: %+v", res)
	}
}
