package taskapi_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/taskapi"
)

type fakeNodeResolver struct {
	facts plugin.HostFacts
	ok    bool
	err   error
	gotID string
}

func (f *fakeNodeResolver) ResolveNode(nodeID string) (plugin.HostFacts, bool, error) {
	f.gotID = nodeID
	return f.facts, f.ok, f.err
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read exploded") }

func newTestAPI(t *testing.T, resolver plugin.NodeResolver) (*taskapi.API, *http.ServeMux) {
	t.Helper()
	pReg := plugin.NewRegistry()
	if err := pReg.Register(&testStoragePlugin{}); err != nil {
		t.Fatalf("register plugin: %v", err)
	}
	api := taskapi.NewAPI(taskapi.APIOptions{PluginRegistry: pReg, NodeResolver: resolver})
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	return api, mux
}

func doRequest(mux *http.ServeMux, method, target string, body []byte) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestTaskTypeHTTPHandlerBranches(t *testing.T) {
	api, mux := newTestAPI(t, nil)
	if api.Registry() == nil {
		t.Fatal("expected API to expose its registry")
	}

	if rec := doRequest(mux, http.MethodPost, "/api/task-types", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/task-types = %d, want 405", rec.Code)
	}

	rec := doRequest(mux, http.MethodGet, "/api/task-types?type=service_control", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered list returned %d: %s", rec.Code, rec.Body.String())
	}
	var filtered []taskapi.TaskTypeSpec
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode filtered specs: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Type != taskapi.TaskTypeServiceControl {
		t.Errorf("expected exactly the service_control spec, got %+v", filtered)
	}

	rec = doRequest(mux, http.MethodGet, "/api/task-types?pluginId=storage/zfs-test", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode plugin-filtered specs: %v", err)
	}
	if len(filtered) == 0 {
		t.Fatal("expected at least one plugin-contributed spec")
	}
	for _, spec := range filtered {
		if spec.PluginID != "storage/zfs-test" {
			t.Errorf("plugin filter leaked spec %+v", spec)
		}
	}

	rec = doRequest(mux, http.MethodGet, "/api/task-types?type=nope", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode empty specs: %v", err)
	}
	if len(filtered) != 0 {
		t.Errorf("expected no matches for unknown type, got %+v", filtered)
	}

	// Trailing slash has an empty subroute and delegates back to the list handler.
	if rec := doRequest(mux, http.MethodGet, "/api/task-types/", nil); rec.Code != http.StatusOK {
		t.Errorf("GET /api/task-types/ = %d, want 200", rec.Code)
	}

	if rec := doRequest(mux, http.MethodPost, "/api/task-types/service_control", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/task-types/service_control = %d, want 405", rec.Code)
	}
	if rec := doRequest(mux, http.MethodGet, "/api/task-types/does_not_exist", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET unknown task type = %d, want 404", rec.Code)
	}

	rec = doRequest(mux, http.MethodGet, "/api/task-types/storage_op?pluginId=storage/zfs-test", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET plugin-specific task type = %d: %s", rec.Code, rec.Body.String())
	}
	var single taskapi.TaskTypeSpec
	if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil {
		t.Fatalf("decode single spec: %v", err)
	}
	if single.PluginID != "storage/zfs-test" {
		t.Errorf("expected plugin-specific spec, got %+v", single)
	}

	if rec := doRequest(mux, http.MethodGet, "/api/task-types/execute", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/task-types/execute = %d, want 405", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/task-types/execute", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("POST empty execute body = %d, want 400", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/task-types/execute", []byte("{")); rec.Code != http.StatusBadRequest {
		t.Errorf("POST invalid JSON = %d, want 400", rec.Code)
	}

	// newapi.TaskRequest wire payloads use "params" instead of "options".
	wirePayload := []byte(`{"id":"wire-1","type":"ansible_playbook","nodeId":"node-wire","params":{"playbook":"wire.yml"}}`)
	rec = doRequest(mux, http.MethodPost, "/api/task-types/execute", wirePayload)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST params wire payload = %d: %s", rec.Code, rec.Body.String())
	}
	var result taskapi.TaskResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode wire result: %v", err)
	}
	if result.Compiled == nil || result.Compiled.Name != "Run playbook wire.yml" {
		t.Errorf("expected params to be mapped to options, got %+v", result)
	}

	// Unknown task type surfaces as a structured 400.
	unknownPayload := []byte(`{"id":"unknown-1","type":"not_a_type","nodeId":"node-x"}`)
	rec = doRequest(mux, http.MethodPost, "/api/task-types/execute", unknownPayload)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST unknown type = %d, want 400", rec.Code)
	}
	var failed taskapi.TaskResult
	if err := json.Unmarshal(rec.Body.Bytes(), &failed); err != nil {
		t.Fatalf("decode failure result: %v", err)
	}
	if failed.Success || failed.Error == "" {
		t.Errorf("expected structured failure result, got %+v", failed)
	}

	// A body that errors mid-read (not a MaxBytesError) is a bad request.
	req := httptest.NewRequest(http.MethodPost, "/api/task-types/execute", errReader{})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST unreadable body = %d, want 400", rec.Code)
	}
}

func TestExecuteHandlerNodeResolution(t *testing.T) {
	payload := []byte(`{"id":"probe-1","type":"host_probe","nodeId":"node-alias"}`)

	resolver := &fakeNodeResolver{err: errors.New("lookup failed")}
	_, mux := newTestAPI(t, resolver)
	if rec := doRequest(mux, http.MethodPost, "/api/task-types/execute", payload); rec.Code != http.StatusInternalServerError {
		t.Errorf("resolver error = %d, want 500", rec.Code)
	}
	if resolver.gotID != "node-alias" {
		t.Errorf("resolver received %q, want node-alias", resolver.gotID)
	}

	resolver = &fakeNodeResolver{ok: false}
	_, mux = newTestAPI(t, resolver)
	if rec := doRequest(mux, http.MethodPost, "/api/task-types/execute", payload); rec.Code != http.StatusNotFound {
		t.Errorf("resolver miss = %d, want 404", rec.Code)
	}

	resolver = &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "resolved-node", OSFamily: "linux"}}
	_, mux = newTestAPI(t, resolver)
	rec := doRequest(mux, http.MethodPost, "/api/task-types/execute", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolver hit = %d: %s", rec.Code, rec.Body.String())
	}
	var result taskapi.TaskResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode probe result: %v", err)
	}
	if result.Compiled == nil || result.Compiled.Name != "Probe host resolved-node" {
		t.Errorf("expected resolved facts to be used for compilation, got %+v", result)
	}
}
