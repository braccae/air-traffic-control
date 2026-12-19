package proxmox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestClient_ClusterOverviewEndpoints(t *testing.T) {
	seen := map[string]string{}
	var taskQuery string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.Path] = r.Method
		switch r.URL.Path {
		case "/api2/json/cluster/ha/resources":
			writeEnvelopeData(w, []map[string]any{
				{"sid": "vm:100", "type": "vm", "state": "started", "node": "pve1", "group": "g1"},
				{"sid": "ct:200", "type": "ct", "state": "stopped", "node": "pve2"},
			})
		case "/api2/json/cluster/ha/status/current":
			writeEnvelopeData(w, []map[string]any{
				{"type": "service", "sid": "vm:100", "node": "pve1", "state": "started", "status": "started"},
				{"type": "node", "node": "pve1", "state": "online"},
			})
		case "/api2/json/cluster/tasks":
			taskQuery = r.URL.Query().Get("limit")
			writeEnvelopeData(w, []map[string]any{
				{"upid": "UPID:pve1:qmigrate:100", "type": "qmigrate", "id": "100", "node": "pve1", "user": "root@pam", "starttime": 10, "endtime": 20, "status": "OK"},
			})
		default:
			http.NotFound(w, r)
		}
	}))

	ctx := context.Background()

	haRes, err := c.HAResources(ctx)
	if err != nil {
		t.Fatalf("HAResources: %v", err)
	}
	if len(haRes) != 2 || haRes[0].SID != "vm:100" || haRes[1].State != "stopped" {
		t.Errorf("unexpected HA resources: %+v", haRes)
	}

	haStatus, err := c.HAStatus(ctx)
	if err != nil {
		t.Fatalf("HAStatus: %v", err)
	}
	if len(haStatus) != 2 || haStatus[0].SID != "vm:100" || haStatus[1].Node != "pve1" {
		t.Errorf("unexpected HA status: %+v", haStatus)
	}

	tasks, err := c.ClusterTasks(ctx, 7)
	if err != nil {
		t.Fatalf("ClusterTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Type != "qmigrate" || tasks[0].EndTime != 20 {
		t.Errorf("unexpected tasks: %+v", tasks)
	}
	if taskQuery != "7" {
		t.Errorf("limit must be forwarded to the API, got %q", taskQuery)
	}

	for path, method := range seen {
		if method != http.MethodGet {
			t.Errorf("%s used %s, want GET (read-only)", path, method)
		}
	}
}

func TestClient_ClusterReadsAreCapped(t *testing.T) {
	manyHA := make([]map[string]any, 0, 501)
	for i := 0; i < 501; i++ {
		manyHA = append(manyHA, map[string]any{"sid": fmt.Sprintf("vm:%d", i)})
	}
	manyTasks := make([]map[string]any, 0, 60)
	for i := 0; i < 60; i++ {
		manyTasks = append(manyTasks, map[string]any{"upid": fmt.Sprintf("UPID:t%d", i), "type": "qmigrate"})
	}
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/cluster/ha/resources", "/api2/json/cluster/ha/status/current":
			writeEnvelopeData(w, manyHA)
		case "/api2/json/cluster/tasks":
			// Deliberately ignore the limit query to prove the client caps too.
			writeEnvelopeData(w, manyTasks)
		default:
			http.NotFound(w, r)
		}
	}))

	ctx := context.Background()
	if rows, err := c.HAResources(ctx); err != nil || len(rows) != 500 {
		t.Fatalf("HAResources cap = %d rows, err %v; want 500", len(rows), err)
	}
	if rows, err := c.HAStatus(ctx); err != nil || len(rows) != 500 {
		t.Fatalf("HAStatus cap = %d rows, err %v; want 500", len(rows), err)
	}
	if rows, err := c.ClusterTasks(ctx, 1000); err != nil || len(rows) != 50 {
		t.Fatalf("ClusterTasks cap = %d rows, err %v; want 50", len(rows), err)
	}
}

func TestClient_ClusterTasksNilData(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil})
	}))

	tasks, err := c.ClusterTasks(context.Background(), 5)
	if err != nil {
		t.Fatalf("ClusterTasks(nil data): %v", err)
	}
	if tasks != nil {
		t.Errorf("nil data must produce no rows, got %+v", tasks)
	}
}

func TestClient_ClusterReadsRespectContext(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []any{})
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := c.HAResources(ctx); err == nil {
		t.Error("HAResources must honour a cancelled context")
	}
	if _, err := c.HAStatus(ctx); err == nil {
		t.Error("HAStatus must honour a cancelled context")
	}
	if _, err := c.ClusterTasks(ctx, 5); err == nil {
		t.Error("ClusterTasks must honour a cancelled context")
	}
}
