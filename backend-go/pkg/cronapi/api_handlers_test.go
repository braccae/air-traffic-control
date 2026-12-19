package cronapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

type scheduleResponse struct {
	Success  bool                   `json:"success"`
	Schedule hostcache.CronSchedule `json:"schedule"`
}

// breakCronTable removes the cron table so store operations return real SQL
// errors while the database handle stays open.
func breakCronTable(t *testing.T, store *hostcache.Store) {
	t.Helper()
	if _, err := store.SQLDB().Exec(`DROP TABLE cron_schedules`); err != nil {
		t.Fatalf("drop cron_schedules: %v", err)
	}
}

func doRequest(t *testing.T, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return v
}

func requireError(t *testing.T, rec *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	body := decodeBody[struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}](t, rec)
	if body.Success || !strings.Contains(body.Error, want) {
		t.Fatalf("error response = %+v, want success=false and error containing %q", body, want)
	}
}

func TestHandleSchedules_StoreNil(t *testing.T) {
	api, err := NewAPI(APIOptions{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)
	requireError(t, doRequest(t, mux, http.MethodGet, "/api/cron/schedules", ""), http.StatusServiceUnavailable, "Store not configured")
}

func TestHandleSchedules_MethodNotAllowed(t *testing.T) {
	api, _, _ := setupTestCronAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	requireError(t, doRequest(t, mux, http.MethodPatch, "/api/cron/schedules", ""), http.StatusMethodNotAllowed, "Method not allowed")
}

func TestHandleSchedules_GetStoreError(t *testing.T) {
	api, store, _ := setupTestCronAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	breakCronTable(t, store)
	if rec := doRequest(t, mux, http.MethodGet, "/api/cron/schedules", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleSchedules_PostValidationErrors(t *testing.T) {
	api, _, _ := setupTestCronAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	tests := []struct {
		name string
		body string
		want string
	}{
		{"invalid json", `{`, "Invalid payload"},
		{"missing name", `{"name":"  ","cronExpression":"* * * * *","scope":{"kind":"host","target":"n1"},"taskKind":"playbook"}`, "Schedule name is required"},
		{"invalid cron", `{"name":"n","cronExpression":"bad","scope":{"kind":"host","target":"n1"},"taskKind":"playbook"}`, "Invalid cron expression"},
		{"invalid scope kind", `{"name":"n","cronExpression":"* * * * *","scope":{"kind":"bogus","target":"n1"},"taskKind":"playbook"}`, `Invalid scope kind "bogus"`},
		{"missing host target", `{"name":"n","cronExpression":"* * * * *","scope":{"kind":"host","target":"  "},"taskKind":"playbook"}`, "Scope target is required for host scopes"},
		{"missing group target", `{"name":"n","cronExpression":"* * * * *","scope":{"kind":"group","target":""},"taskKind":"playbook"}`, "Scope target is required for group scopes"},
		{"invalid task kind", `{"name":"n","cronExpression":"* * * * *","scope":{"kind":"host","target":"n1"},"taskKind":"bogus"}`, `Invalid task kind "bogus"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireError(t, doRequest(t, mux, http.MethodPost, "/api/cron/schedules", tt.body), http.StatusBadRequest, tt.want)
		})
	}
}

func TestHandleSchedules_PostSuccessVariants(t *testing.T) {
	api, _, _ := setupTestCronAPI(t)
	events := 0
	api.broadcast = func(map[string]any) { events++ }
	mux := http.NewServeMux()
	api.Register(mux)

	// Datacenter scope allows an empty target; explicitly disabled schedules
	// have no next run and macros are canonicalized.
	rec := doRequest(t, mux, http.MethodPost, "/api/cron/schedules",
		`{"name":"  Nightly  ","cronExpression":"@daily","enabled":false,"scope":{"kind":"datacenter","target":""},"taskKind":"playbook","payload":{"playbook":"site.yml"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	created := decodeBody[scheduleResponse](t, rec)
	if created.Schedule.Name != "Nightly" || created.Schedule.CronExpression != "0 0 * * *" || created.Schedule.Enabled || created.Schedule.NextRunAt != nil {
		t.Fatalf("unexpected created schedule: %+v", created.Schedule)
	}
	if events != 1 {
		t.Fatalf("broadcast events = %d, want 1", events)
	}

	// An explicit ID is kept and enabled defaults to true with a next run.
	rec = doRequest(t, mux, http.MethodPost, "/api/cron/schedules",
		`{"id":"explicit-id","name":"Explicit","cronExpression":"*/5 * * * *","scope":{"kind":"host","target":"n1"},"taskKind":"ansible_steps","payload":{"steps":[]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	explicit := decodeBody[scheduleResponse](t, rec)
	if explicit.Schedule.ID != "explicit-id" || !explicit.Schedule.Enabled || explicit.Schedule.NextRunAt == nil {
		t.Fatalf("unexpected explicit schedule: %+v", explicit.Schedule)
	}
}

func TestHandleSchedules_PostStoreError(t *testing.T) {
	api, store, _ := setupTestCronAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	breakCronTable(t, store)
	rec := doRequest(t, mux, http.MethodPost, "/api/cron/schedules",
		`{"name":"n","cronExpression":"* * * * *","scope":{"kind":"host","target":"n1"},"taskKind":"playbook"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleSchedules_GetEmptyPayload(t *testing.T) {
	api, store, _ := setupTestCronAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	now := time.Now().UnixMilli()
	if err := store.UpsertCronSchedule(hostcache.CronSchedule{
		ID:             "empty-payload",
		Name:           "No payload",
		CronExpression: "* * * * *",
		Enabled:        true,
		ScopeKind:      "host",
		ScopeTarget:    "node-1",
		TaskKind:       "playbook",
		PayloadJSON:    json.RawMessage(""),
		CreatedAt:      now,
		UpdatedAt:      now,
	}); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}

	rec := doRequest(t, mux, http.MethodGet, "/api/cron/schedules", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success   bool                     `json:"success"`
		Schedules []hostcache.CronSchedule `json:"schedules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not valid JSON: %v (body %q)", err, rec.Body.String())
	}
	if !body.Success || len(body.Schedules) != 1 {
		t.Fatalf("unexpected response: %+v", body)
	}
	if got := string(body.Schedules[0].PayloadJSON); got != "null" {
		t.Fatalf("payload = %q, want null", got)
	}
}

func TestWriteJSON_EncodeError(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, struct {
		A string   `json:"a"`
		B chan int `json:"b"`
	}{A: "partial", B: make(chan int)})

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "partial") {
		t.Fatalf("partial output leaked into error response: %q", rec.Body.String())
	}
	var body struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not valid JSON: %v (body %q)", err, rec.Body.String())
	}
	if body.Success || body.Error == "" {
		t.Fatalf("error body = %+v, want success=false and a message", body)
	}
}

func TestHandlePreview(t *testing.T) {
	api, _, _ := setupTestCronAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	previewPath := func(expr, count string) string {
		values := url.Values{"expression": {expr}}
		if count != "" {
			values.Set("count", count)
		}
		return "/api/cron/preview?" + values.Encode()
	}
	decodeRuns := func(rec *httptest.ResponseRecorder) []int64 {
		t.Helper()
		body := decodeBody[struct {
			Success bool    `json:"success"`
			Runs    []int64 `json:"runs"`
		}](t, rec)
		if !body.Success {
			t.Fatalf("preview success = false: %s", rec.Body.String())
		}
		return body.Runs
	}

	requireError(t, doRequest(t, mux, http.MethodPost, "/api/cron/preview", ""), http.StatusMethodNotAllowed, "Method not allowed")
	requireError(t, doRequest(t, mux, http.MethodGet, "/api/cron/preview", ""), http.StatusBadRequest, "Cron expression is required")
	requireError(t, doRequest(t, mux, http.MethodGet, previewPath("bad", ""), ""), http.StatusBadRequest, "exactly 5 fields")

	for _, count := range []string{"", "abc", "0"} {
		if runs := decodeRuns(doRequest(t, mux, http.MethodGet, previewPath("0 * * * *", count), "")); len(runs) != 5 {
			t.Fatalf("count=%q runs = %d, want default 5", count, len(runs))
		}
	}
	if runs := decodeRuns(doRequest(t, mux, http.MethodGet, previewPath("0 * * * *", "100"), "")); len(runs) != 25 {
		t.Fatalf("clamped runs = %d, want 25", len(runs))
	}
	if runs := decodeRuns(doRequest(t, mux, http.MethodGet, previewPath("0 0 31 2 *", ""), "")); len(runs) != 0 {
		t.Fatalf("never-firing expression runs = %d, want 0", len(runs))
	}
}
