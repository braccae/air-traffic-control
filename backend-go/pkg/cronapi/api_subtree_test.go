package cronapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

func setupSubtreeTest(t *testing.T) (*API, *http.ServeMux, string) {
	t.Helper()
	api, store, _ := setupTestCronAPI(t)
	now := time.Now().UnixMilli()
	next := now + 60_000
	if err := store.UpsertCronSchedule(hostcache.CronSchedule{
		ID:             "sched-1",
		Name:           "Existing",
		CronExpression: "*/5 * * * *",
		Enabled:        true,
		ScopeKind:      "host",
		ScopeTarget:    "node-1",
		TaskKind:       "playbook",
		PayloadJSON:    json.RawMessage(`{"playbook":"site.yml"}`),
		CreatedAt:      now,
		UpdatedAt:      now,
		NextRunAt:      &next,
	}); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)
	return api, mux, "sched-1"
}

func TestHandleScheduleSubtree_StoreNil(t *testing.T) {
	api, err := NewAPI(APIOptions{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)
	requireError(t, doRequest(t, mux, http.MethodGet, "/api/cron/schedules/x", ""), http.StatusServiceUnavailable, "Store not configured")
}

func TestHandleScheduleSubtree_Get(t *testing.T) {
	_, mux, id := setupSubtreeTest(t)

	requireError(t, doRequest(t, mux, http.MethodGet, "/api/cron/schedules/missing", ""), http.StatusNotFound, "Schedule missing not found")

	rec := doRequest(t, mux, http.MethodGet, "/api/cron/schedules/"+id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := decodeBody[scheduleResponse](t, rec); got.Schedule.Name != "Existing" {
		t.Fatalf("schedule name = %q, want Existing", got.Schedule.Name)
	}

	requireError(t, doRequest(t, mux, http.MethodPatch, "/api/cron/schedules/"+id, ""), http.StatusMethodNotAllowed, "Method not allowed")
}

func TestHandleScheduleSubtree_Put(t *testing.T) {
	_, mux, id := setupSubtreeTest(t)

	requireError(t, doRequest(t, mux, http.MethodPut, "/api/cron/schedules/missing", `{}`), http.StatusNotFound, "Schedule missing not found")
	requireError(t, doRequest(t, mux, http.MethodPut, "/api/cron/schedules/"+id, `{`), http.StatusBadRequest, "Invalid payload")
	requireError(t, doRequest(t, mux, http.MethodPut, "/api/cron/schedules/"+id, `{"cronExpression":"bad"}`), http.StatusBadRequest, "Invalid cron expression")

	rec := doRequest(t, mux, http.MethodPut, "/api/cron/schedules/"+id,
		`{"name":" Renamed ","cronExpression":"@hourly","enabled":true,"scope":{"kind":"group","target":"g1"},"taskKind":"ansible_steps","payload":{"title":"T"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	s := decodeBody[scheduleResponse](t, rec).Schedule
	if s.Name != "Renamed" || s.CronExpression != "0 * * * *" || s.ScopeKind != "group" || s.ScopeTarget != "g1" ||
		s.TaskKind != "ansible_steps" || string(s.PayloadJSON) != `{"title":"T"}` || s.NextRunAt == nil {
		t.Fatalf("unexpected updated schedule: %+v", s)
	}

	// Blank name, empty scope kind and empty task kind leave existing values;
	// disabling clears the next run.
	rec = doRequest(t, mux, http.MethodPut, "/api/cron/schedules/"+id, `{"name":" ","enabled":false,"scope":{"target":"g2"},"taskKind":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	s = decodeBody[scheduleResponse](t, rec).Schedule
	if s.Name != "Renamed" || s.ScopeKind != "group" || s.ScopeTarget != "g2" || s.TaskKind != "ansible_steps" ||
		s.Enabled || s.NextRunAt != nil {
		t.Fatalf("unexpected partially updated schedule: %+v", s)
	}
}

func TestHandleScheduleSubtree_Delete(t *testing.T) {
	_, mux, id := setupSubtreeTest(t)

	requireError(t, doRequest(t, mux, http.MethodDelete, "/api/cron/schedules/missing", ""), http.StatusNotFound, "Schedule missing not found")

	rec := doRequest(t, mux, http.MethodDelete, "/api/cron/schedules/"+id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	requireError(t, doRequest(t, mux, http.MethodGet, "/api/cron/schedules/"+id, ""), http.StatusNotFound, "not found")
}

func TestHandleScheduleSubtree_Run(t *testing.T) {
	api, mux, id := setupSubtreeTest(t)
	scheduler := api.scheduler

	api.scheduler = nil
	requireError(t, doRequest(t, mux, http.MethodPost, "/api/cron/schedules/"+id+"/run", ""), http.StatusServiceUnavailable, "Scheduler not configured")
	api.scheduler = scheduler

	rec := doRequest(t, mux, http.MethodPost, "/api/cron/schedules/missing/run", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if body := decodeBody[struct {
		Success bool `json:"success"`
	}](t, rec); body.Success {
		t.Fatal("expected run of a missing schedule to report success=false")
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/cron/schedules/"+id+"/run", "")
	run := decodeBody[struct {
		Success bool `json:"success"`
		Run     struct {
			TaskID string  `json:"taskId"`
			Status *string `json:"status"`
		} `json:"run"`
	}](t, rec)
	if rec.Code != http.StatusOK || !run.Success || run.Run.TaskID == "" || run.Run.Status == nil || *run.Run.Status != "OK" {
		t.Fatalf("unexpected run response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	requireError(t, doRequest(t, mux, http.MethodGet, "/api/cron/schedules/"+id+"/run", ""), http.StatusNotFound, "Route not found")
	requireError(t, doRequest(t, mux, http.MethodPost, "/api/cron/schedules/"+id+"/other", ""), http.StatusNotFound, "Route not found")
}
