package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/types"
	"air-traffic-control/backend/pkg/websocket"
)

// serveTestMux issues one request against mux and returns the recorder.
func serveTestMux(mux *http.ServeMux, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestServerMux_PodmanProbeRemoteHostFallsBackToEmptyList drives the remote
// host branch (the SSH probe cannot resolve the bogus host) and then the
// nil-manager fallback, which must answer with an empty JSON array rather
// than an error or fabricated users.
func TestServerMux_PodmanProbeRemoteHostFallsBackToEmptyList(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/podman/probe?host=invalid.invalid&user=core")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var users []types.UnprivilegedPodmanUser
	if err := json.NewDecoder(rec.Body).Decode(&users); err != nil {
		t.Fatalf("decode podman probe response: %v", err)
	}
	if len(users) != 0 {
		t.Fatalf("expected no unprivileged users from an unreachable host, got %+v", users)
	}
}

// TestServerMux_NodesWithoutStore covers the pre-plugin-API node routes: GET
// serves the baseline inventory and every other method reports that the node
// API is not initialized.
func TestServerMux_NodesWithoutStore(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/nodes")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes = %d, want 200", rec.Code)
	}
	var nodes []map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode baseline nodes: %v", err)
	}
	if len(nodes) == 0 {
		t.Fatal("expected baseline node objects without a store")
	}

	rec = serveTestMux(mux, http.MethodPost, "/api/nodes")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/nodes = %d, want 404", rec.Code)
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode node API 404 body: %v", err)
	}
	if body["success"] != false {
		t.Fatalf("expected success=false, got %v", body["success"])
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "not initialized") {
		t.Fatalf("expected 'not initialized' error, got %q", msg)
	}
}

// TestServerMux_GlancesTelemetryUnreachable hits the telemetry handler when no
// glances endpoint answers. A host that does run glances would return 200, so
// both outcomes are accepted; the point is that the handler never panics or
// fabricates metrics.
func TestServerMux_GlancesTelemetryUnreachable(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	for _, target := range []string{
		"/api/glances/telemetry",
		"/api/glances/telemetry?host=127.0.0.1",
	} {
		rec := serveTestMux(mux, http.MethodGet, target)
		if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
			t.Fatalf("GET %s = %d, want 200 or 502: %s", target, rec.Code, rec.Body.String())
		}
	}
}

// TestServerMux_WebsocketRouteWithHub proves the hub-backed mux registers
// /ws and wires the hub options when a store is present. A plain GET is not a
// websocket upgrade, so the upgrader rejects it with 400 instead of hanging.
func TestServerMux_WebsocketRouteWithHub(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()
	t.Cleanup(func() { hub.Close() })

	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, hub, nil, dbPath, store)

	rec := serveTestMux(mux, http.MethodGet, "/ws")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /ws without upgrade = %d, want 400", rec.Code)
	}
}

// TestServerMux_TailscaleSelfRoutes covers both self aliases plus the
// method-not-allowed branch. The tailscale plugin is pinned to an offline
// dialer so the handlers cannot start tsnet.
func TestServerMux_TailscaleSelfRoutes(t *testing.T) {
	pinTailscaleDialer(t)
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodPost, "/api/tailscale/self")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/tailscale/self = %d, want 405", rec.Code)
	}

	for _, path := range []string{"/api/tailscale/self", "/api/tailscale/status"} {
		rec := serveTestMux(mux, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200: %s", path, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if body["success"] != true {
			t.Fatalf("GET %s success = %v, want true", path, body["success"])
		}
		if _, ok := body["self"]; !ok {
			t.Fatalf("GET %s missing self payload: %+v", path, body)
		}
	}
}

// TestServerMux_TailscalePeersRoute covers the peers handler through the
// pinned plugin: TsnetPeers reports no transport, so it falls back to the host
// tailscaled view (available or not).
func TestServerMux_TailscalePeersRoute(t *testing.T) {
	pinTailscaleDialer(t)
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/tailscale/peers")
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
		t.Fatalf("GET /api/tailscale/peers = %d, want 200 or 502: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode peers response: %v", err)
	}
	if body["success"] != (rec.Code == http.StatusOK) {
		t.Fatalf("success = %v for status %d", body["success"], rec.Code)
	}
}

// TestServerMux_TailscalePeersRouteHostStatusError forces the host tailscaled
// lookup to fail (no tailscale binary on PATH) so the 502 branch is exercised
// even on a machine where the real status works.
func TestServerMux_TailscalePeersRouteHostStatusError(t *testing.T) {
	pinTailscaleDialer(t)
	t.Setenv("PATH", "")
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/tailscale/peers")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("GET /api/tailscale/peers without tailscale = %d, want 502: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode peers error response: %v", err)
	}
	if body["success"] != false {
		t.Fatalf("success = %v, want false", body["success"])
	}
}

// TestServerMux_TailscaleRepairReportsError covers the repair error payload:
// with the host status unavailable and an already-cancelled request context,
// Repair returns the cancellation before its sleeps and before it clears the
// injected dialer.
func TestServerMux_TailscaleRepairReportsError(t *testing.T) {
	pinTailscaleDialer(t)
	t.Setenv("PATH", "")
	mux := newTestServerMux(t, nil, nil, "", nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/tailscale/repair", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode repair response: %v", err)
	}
	if body["success"] != false {
		t.Fatalf("cancelled repair success = %v, want false", body["success"])
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "context canceled") {
		t.Fatalf("expected context canceled error, got %q", msg)
	}
}

// TestServerMux_TailscaleRepairRoutes covers the repair method guard and a
// cancelled request context: Repair then returns before it reaches the sleeps
// and the step that clears the injected dialer, so the test stays hermetic.
func TestServerMux_TailscaleRepairRoutes(t *testing.T) {
	pinTailscaleDialer(t)
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/tailscale/repair")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/tailscale/repair = %d, want 405", rec.Code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/tailscale/repair", nil).WithContext(ctx)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tailscale/repair = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode repair response: %v", err)
	}
	// A machine with a healthy host tailscaled reports success before the
	// cancelled context matters; otherwise Repair must stop at the first sleep
	// and report the cancellation instead of touching the injected dialer.
	if body["success"] == true {
		if _, ok := body["error"]; ok {
			t.Fatalf("successful repair carried an error: %+v", body)
		}
		return
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "context canceled") {
		t.Fatalf("expected context canceled error, got %q", msg)
	}
}

// TestServerMux_TailscaleCleanupRoutes covers the cleanup method guard and the
// no-API-key error path, which returns before any tailscale API call.
func TestServerMux_TailscaleCleanupRoutes(t *testing.T) {
	pinTailscaleDialer(t)
	mux := newTestServerMux(t, nil, nil, "", nil)

	rec := serveTestMux(mux, http.MethodGet, "/api/tailscale/devices/cleanup")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/tailscale/devices/cleanup = %d, want 405", rec.Code)
	}

	rec = serveTestMux(mux, http.MethodPost, "/api/tailscale/devices/cleanup")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tailscale/devices/cleanup = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode cleanup response: %v", err)
	}
	if body["success"] != false {
		t.Fatalf("cleanup without an API key success = %v, want false", body["success"])
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "API key is not configured") {
		t.Fatalf("expected missing API key error, got %q", msg)
	}
}

// TestServerMux_NodesRefreshUsesTailscaleStatus covers the TailscaleStatus
// resolver wired into the node API: ?refresh=true makes the list handler
// consult the pinned tailscale plugin.
func TestServerMux_NodesRefreshUsesTailscaleStatus(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	pinTailscaleDialer(t)
	mux := newTestServerMux(t, nil, nil, dbPath, store)

	rec := serveTestMux(mux, http.MethodGet, "/api/nodes?refresh=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes?refresh=true = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var nodes []map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode refreshed nodes: %v", err)
	}
	if len(nodes) == 0 {
		t.Fatal("expected nodes after a tailscale refresh")
	}
}

// TestServerMux_ResticSnapshotsUnavailableRepo covers the snapshot handler's
// failure path: a repository that does not exist must answer with an empty
// JSON array rather than an error or fabricated snapshots.
func TestServerMux_ResticSnapshotsUnavailableRepo(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)
	repo := filepath.Join(t.TempDir(), "no-such-restic-repo")

	rec := serveTestMux(mux, http.MethodGet, "/api/restic/snapshots?repo="+url.QueryEscape(repo)+"&password=test")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/restic/snapshots = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var snaps []types.ResticSnapshot
	if err := json.NewDecoder(rec.Body).Decode(&snaps); err != nil {
		t.Fatalf("decode restic snapshots: %v", err)
	}
	if len(snaps) != 0 {
		t.Fatalf("expected no snapshots from a missing repository, got %+v", snaps)
	}
}
