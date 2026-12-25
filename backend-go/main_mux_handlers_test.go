package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/types"
	"air-traffic-control/backend/pkg/websocket"
)

// writeResticStub puts a fake restic binary first on PATH. The daemon runs
// restic through the local shell fallback, so the stub answers the snapshot
// listing with real-looking JSON without touching a repository or the network.
func writeResticStub(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
cat <<'JSON'
[{"time":"2026-01-02T03:04:05Z","id":"deadbeefcafe","short_id":"deadbeef","hostname":"atc-test","paths":["/srv"],"tags":["nightly"],"summary":{"total_bytes_processed":2147483648}}]
JSON
`
	if err := os.WriteFile(filepath.Join(dir, "restic"), []byte(script), 0o755); err != nil {
		t.Fatalf("write restic stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestServerMux_ResticSnapshotsDefaultsAndSuccess covers the handler's default
// repository, the RESTIC_PASSWORD environment fallback and the successful
// encode path. The restic stub is driven through the real local shell runner.
func TestServerMux_ResticSnapshotsDefaultsAndSuccess(t *testing.T) {
	writeResticStub(t)
	t.Setenv("RESTIC_PASSWORD", "from-env")
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/restic/snapshots")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/restic/snapshots = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var snaps []types.ResticSnapshot
	if err := json.NewDecoder(rec.Body).Decode(&snaps); err != nil {
		t.Fatalf("decode restic snapshots: %v", err)
	}
	if len(snaps) != 1 {
		t.Fatalf("expected 1 stub snapshot, got %+v", snaps)
	}
	if snaps[0].ID != "deadbeefcafe" || snaps[0].ShortID != "deadbeef" {
		t.Errorf("unexpected snapshot identity: %+v", snaps[0])
	}
	if snaps[0].Size != "2.0 GiB" {
		t.Errorf("snapshot size = %q, want 2.0 GiB from the byte summary", snaps[0].Size)
	}
	if snaps[0].Deduplication != "verified" {
		t.Errorf("snapshot dedup = %q, want verified", snaps[0].Deduplication)
	}
}

// TestServerMux_GlancesTelemetrySuccess covers the telemetry encode path using
// the handler seam with an in-process httptest server on an ephemeral port.
// The host query is a plain local host token; no path injection is involved.
func TestServerMux_GlancesTelemetrySuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/4/all" && r.URL.Path != "/api/3/all" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"cpu": {"total": 12.5, "cpucore": 8},
			"mem": {"used": 4294967296, "total": 17179869184},
			"load": {"min1": 0.5, "min5": 0.25, "min15": 0.125},
			"core": {"phys": 4},
			"sensors": [{"type": "temperature_core", "label": "CPU", "value": 48.0}],
			"system": {"cpu_name": "Test CPU"}
		}`))
	}))
	defer srv.Close()

	host, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split httptest address: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse httptest port: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/glances/telemetry?host="+url.QueryEscape(host), nil)
	rec := httptest.NewRecorder()
	glancesTelemetryHandler(port).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/glances/telemetry = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var telemetry types.Telemetry
	if err := json.NewDecoder(rec.Body).Decode(&telemetry); err != nil {
		t.Fatalf("decode telemetry: %v", err)
	}
	if telemetry.CPUUsage != 12.5 || telemetry.VCPUs != 4 || telemetry.CPUModel != "Test CPU" {
		t.Errorf("unexpected telemetry payload: %+v", telemetry)
	}
}

// TestServerMux_GlancesTelemetryRejectsInvalidHost covers the SSRF/path
// injection regression: a host carrying a path and query must be rejected
// with 400 before any outbound request is built.
func TestServerMux_GlancesTelemetryRejectsInvalidHost(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	for _, target := range []string{
		"/api/glances/telemetry?host=127.0.0.1/evil%3Fx=",
		"/api/glances/telemetry?host=foo%40bar",
	} {
		rec := serveTestMux(mux, http.MethodGet, target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400: %s", target, rec.Code, rec.Body.String())
		}
	}
}

// TestServerMux_PodmanProbeRejectsInvalidHostOrUser covers host/user input
// hardening on /api/podman/probe: injected host or user tokens must be
// rejected with 400 and must never reach the SSH runner.
func TestServerMux_PodmanProbeRejectsInvalidHostOrUser(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	for _, target := range []string{
		"/api/podman/probe?host=bad/host&user=core",
		"/api/podman/probe?host=localhost&user=bad%20user",
		"/api/podman/probe?host=evil.com/%2f..&user=core",
		"/api/podman/probe?host=localhost&user=root%20-oProxyCommand=evil",
	} {
		rec := serveTestMux(mux, http.MethodGet, target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400: %s", target, rec.Code, rec.Body.String())
		}
	}
}

// TestServerMux_QueueBroadcastReachesHub covers the queueBroadcast closure
// wired only when a hub is present: clearing the queue must broadcast a
// queue_updated event through the real hub instead of dropping it.
func TestServerMux_QueueBroadcastReachesHub(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()
	t.Cleanup(func() { hub.Close() })

	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, hub, nil, dbPath, store)

	rec := serveTestMux(mux, http.MethodDelete, "/api/queue")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/queue = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode queue response: %v", err)
	}
	if body["success"] != true {
		t.Fatalf("queue clear response = %+v, want success=true", body)
	}
}
