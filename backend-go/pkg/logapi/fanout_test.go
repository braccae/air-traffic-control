package logapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// newTestStore opens a temp host cache for the fan-out tests.
func newTestStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open hostcache store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// newRefreshAPI builds the log search API with a live refresh hook.
func newRefreshAPI(t *testing.T, store *hostcache.Store, refresh func(context.Context, string) (bool, error)) *API {
	t.Helper()
	api, err := NewAPI(Options{Store: store, Refresh: refresh})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api
}

// ageLogs makes hostID's cached logs section older than staleAfter, the same
// backdating the hostcache tests use.
func ageLogs(t *testing.T, store *hostcache.Store, hostID string) {
	t.Helper()
	updated := time.Now().Add(-staleAfter - time.Minute).UnixMilli()
	if _, err := store.SQLDB().Exec(
		`UPDATE host_section_cache SET updated_at = ? WHERE host_id = ? AND section = ?`,
		updated, hostID, sectionName,
	); err != nil {
		t.Fatalf("age logs section for %s: %v", hostID, err)
	}
}

func TestNilRefreshKeepsCachedOnly(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)

	rec, body := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusOK || len(body.Hosts) != 1 {
		t.Fatalf("GET = %d, hosts %+v", rec.Code, body.Hosts)
	}
	if body.Hosts[0].Refreshed || body.Totals.Refreshed != 0 {
		t.Fatalf("refreshed host=%v totals=%d, want false/0 without a hook",
			body.Hosts[0].Refreshed, body.Totals.Refreshed)
	}
	raw := rec.Body.String()
	if !strings.Contains(raw, `"refreshed":false`) || !strings.Contains(raw, `"refreshed":0`) {
		t.Fatalf("payload misses the additive refreshed fields: %s", raw)
	}
}

func TestFreshSectionSkipsRefresh(t *testing.T) {
	store := newTestStore(t)
	var mu sync.Mutex
	calls := 0
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return true, nil
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)

	_, body := getSearch(t, api, "/api/logs/search")
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 0 {
		t.Fatalf("Refresh called %d times for a fresh section, want 0", got)
	}
	if body.Hosts[0].Refreshed || body.Totals.Refreshed != 0 {
		t.Fatalf("host = %+v, want no refreshed flag", body.Hosts[0])
	}
}

func TestStaleSectionRefreshesLive(t *testing.T) {
	store := newTestStore(t)
	var mu sync.Mutex
	var calls []string
	api := newRefreshAPI(t, store, func(_ context.Context, nodeID string) (bool, error) {
		mu.Lock()
		calls = append(calls, nodeID)
		mu.Unlock()
		return true, store.UpsertHostSection(nodeID, sectionName, json.RawMessage(`{"lines":["fresh"],"unit":"sshd"}`))
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)
	ageLogs(t, store, "node-a")

	_, body := getSearch(t, api, "/api/logs/search")
	mu.Lock()
	gotCalls := append([]string{}, calls...)
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0] != "node-a" {
		t.Fatalf("Refresh calls = %v, want [node-a]", gotCalls)
	}
	host := hostByName(t, body.Hosts, "alpha")
	if !host.Refreshed || body.Totals.Refreshed != 1 {
		t.Fatalf("refreshed host=%v totals=%d, want true/1", host.Refreshed, body.Totals.Refreshed)
	}
	if strings.Join(host.Lines, ",") != "fresh" || host.Unit != "sshd" {
		t.Fatalf("host = %+v, want the refreshed payload", host)
	}
}

func TestRefreshStoringNothingKeepsCachedContent(t *testing.T) {
	store := newTestStore(t)
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		return false, nil
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)
	ageLogs(t, store, "node-a")

	_, body := getSearch(t, api, "/api/logs/search")
	host := hostByName(t, body.Hosts, "alpha")
	if host.Refreshed || body.Totals.Refreshed != 0 {
		t.Fatalf("refreshed host=%v totals=%d, want false/0 when nothing was stored",
			host.Refreshed, body.Totals.Refreshed)
	}
	if strings.Join(host.Lines, ",") != "cached" {
		t.Fatalf("lines = %v, want the cached content", host.Lines)
	}
}

func TestRefreshErrorWithCachedSectionBecomesWarning(t *testing.T) {
	store := newTestStore(t)
	boom := errors.New("dial tcp 100.64.0.1:22: connect: connection refused")
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		return false, boom
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)
	ageLogs(t, store, "node-a")

	rec, body := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, want 200 despite the refresh error: %s", rec.Code, rec.Body.String())
	}
	host := hostByName(t, body.Hosts, "alpha")
	if !strings.Contains(strings.Join(host.Warnings, " "), "live refresh failed: "+boom.Error()) {
		t.Fatalf("warnings = %v, want the refresh failure", host.Warnings)
	}
	if strings.Join(host.Lines, ",") != "cached" || host.Refreshed {
		t.Fatalf("host = %+v, want the cached content and no refreshed flag", host)
	}
}

func TestUncachedHostWithoutFilterIsNotRead(t *testing.T) {
	store := newTestStore(t)
	var mu sync.Mutex
	calls := 0
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return false, nil
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	_, body := getSearch(t, api, "/api/logs/search")
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 0 {
		t.Fatalf("Refresh called %d times for a never-cached, unnamed host, want 0", got)
	}
	if len(body.Hosts) != 0 {
		t.Fatalf("hosts = %+v, want none", body.Hosts)
	}
}

func TestUncachedNamedHostIsReadOnDemand(t *testing.T) {
	store := newTestStore(t)
	var mu sync.Mutex
	var calls []string
	api := newRefreshAPI(t, store, func(_ context.Context, nodeID string) (bool, error) {
		mu.Lock()
		calls = append(calls, nodeID)
		mu.Unlock()
		return true, store.UpsertHostSection(nodeID, sectionName, json.RawMessage(`{"lines":["live"]}`))
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	_, body := getSearch(t, api, "/api/logs/search?host=alpha")
	mu.Lock()
	gotCalls := append([]string{}, calls...)
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0] != "node-a" {
		t.Fatalf("Refresh calls = %v, want [node-a] for the named host", gotCalls)
	}
	host := hostByName(t, body.Hosts, "alpha")
	if !host.Refreshed || body.Totals.Refreshed != 1 || strings.Join(host.Lines, ",") != "live" {
		t.Fatalf("host = %+v totals = %+v, want the live payload", host, body.Totals)
	}
}

func TestRefreshErrorOnUncachedHostStaysAbsent(t *testing.T) {
	store := newTestStore(t)
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		return false, errors.New("unreachable")
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	rec, body := getSearch(t, api, "/api/logs/search?host=alpha")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 0 {
		t.Fatalf("hosts = %+v, want the uncached host absent after a failed refresh", body.Hosts)
	}
}

func TestFanOutCapsCallsToSortedHosts(t *testing.T) {
	store := newTestStore(t)
	var mu sync.Mutex
	called := make(map[string]int)
	api := newRefreshAPI(t, store, func(_ context.Context, nodeID string) (bool, error) {
		mu.Lock()
		called[nodeID]++
		mu.Unlock()
		return false, nil
	})
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("node-%02d", i)
		seedHost(t, store, fmt.Sprintf(`{"id":%q,"name":"host-%02d"}`, id, i))
		seedLogs(t, store, id, `{"lines":["x"]}`)
		ageLogs(t, store, id)
	}

	getSearch(t, api, "/api/logs/search")

	mu.Lock()
	defer mu.Unlock()
	if len(called) != fanOutLimit {
		t.Fatalf("refreshed %d hosts, want exactly %d", len(called), fanOutLimit)
	}
	// The fan-out runs concurrently, so the calls are checked as a set: they
	// are exactly the first fanOutLimit hosts in the search's sorted order.
	for i := 1; i <= fanOutLimit; i++ {
		id := fmt.Sprintf("node-%02d", i)
		if called[id] != 1 {
			t.Fatalf("host %s refreshed %d times, want 1 (calls %v)", id, called[id], called)
		}
	}
	for i := fanOutLimit + 1; i <= 12; i++ {
		id := fmt.Sprintf("node-%02d", i)
		if called[id] != 0 {
			t.Fatalf("host %s refreshed past the cap (calls %v)", id, called)
		}
	}
}

func TestFanOutRunsAtMostParallelRefreshes(t *testing.T) {
	store := newTestStore(t)
	var (
		mu      sync.Mutex
		running int
		maxSeen int
	)
	entered := make(chan struct{}, fanOutLimit)
	release := make(chan struct{})
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		mu.Lock()
		running++
		if running > maxSeen {
			maxSeen = running
		}
		mu.Unlock()
		entered <- struct{}{}
		<-release
		mu.Lock()
		running--
		mu.Unlock()
		return false, nil
	})
	for i := 1; i <= fanOutLimit; i++ {
		id := fmt.Sprintf("node-%02d", i)
		seedHost(t, store, fmt.Sprintf(`{"id":%q,"name":%q}`, id, id))
		seedLogs(t, store, id, `{"lines":["x"]}`)
		ageLogs(t, store, id)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := api.Snapshot(context.Background(), Query{}); err != nil {
			t.Errorf("Snapshot: %v", err)
		}
	}()

	waitEntered := func() {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for a refresh to start")
		}
	}
	// The first fanOutParallel reads must all be running before any finishes.
	for i := 0; i < fanOutParallel; i++ {
		waitEntered()
	}
	close(release)
	// The remaining candidates start as slots free.
	for i := 0; i < fanOutLimit-fanOutParallel; i++ {
		waitEntered()
	}
	<-done

	mu.Lock()
	got := maxSeen
	mu.Unlock()
	if got != fanOutParallel {
		t.Fatalf("max concurrent refreshes = %d, want the %d-wide cap", got, fanOutParallel)
	}
}

func TestInFlightRefreshIsSkipped(t *testing.T) {
	store := newTestStore(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		entered <- struct{}{}
		<-release
		return false, nil
	})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)
	ageLogs(t, store, "node-a")

	firstDone := make(chan error, 1)
	go func() {
		_, err := api.Snapshot(context.Background(), Query{})
		firstDone <- err
	}()
	<-entered // the first search is refreshing node-a

	// A second search for the same host must neither wait nor refresh again.
	_, body := getSearch(t, api, "/api/logs/search")
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 1 {
		t.Fatalf("Refresh calls = %d while node-a is in flight, want 1", got)
	}
	if len(body.Hosts) != 1 || strings.Join(body.Hosts[0].Lines, ",") != "cached" {
		t.Fatalf("second search hosts = %+v, want the cached section", body.Hosts)
	}

	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first Snapshot: %v", err)
	}
}

func TestFanOutTimeoutKeepsCachedRecords(t *testing.T) {
	store := newTestStore(t)
	api := newRefreshAPI(t, store, func(ctx context.Context, _ string) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	})
	api.fanOutTimeout = 25 * time.Millisecond
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["cached"]}`)
	ageLogs(t, store, "node-a")

	rec, body := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, want 200 after the fan-out timeout: %s", rec.Code, rec.Body.String())
	}
	host := hostByName(t, body.Hosts, "alpha")
	if strings.Join(host.Lines, ",") != "cached" {
		t.Fatalf("lines = %v, want the cached records", host.Lines)
	}
	if !strings.Contains(strings.Join(host.Warnings, " "), "live refresh failed:") {
		t.Fatalf("warnings = %v, want the timeout reported", host.Warnings)
	}
	if host.Refreshed {
		t.Fatalf("host = %+v, want no refreshed flag after a timeout", host)
	}
}

// TestRefreshCandidatesReleasesClaimsOnReadError pins the pre-pass cleanup: a
// section read error after some hosts were already claimed must not leave
// those claims in inFlight, or no later request would ever refresh them.
func TestRefreshCandidatesReleasesClaimsOnReadError(t *testing.T) {
	store := newTestStore(t)
	api := newRefreshAPI(t, store, func(context.Context, string) (bool, error) {
		t.Error("Refresh ran even though the pre-pass failed")
		return false, nil
	})
	// Sorted order is alpha then beta, so node-a is claimed before node-b's
	// read fails.
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["a"]}`)
	ageLogs(t, store, "node-a")
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedLogs(t, store, "node-b", `{"lines":["b"]}`)
	ageLogs(t, store, "node-b")

	// The real schema declares data_json NOT NULL, so a NULL blob cannot be
	// stored; a non-numeric updated_at is the deterministic scan failure:
	// GetHostSection reads updated_at into an int64.
	if _, err := store.SQLDB().Exec(
		`UPDATE host_section_cache SET updated_at = 'not-an-integer' WHERE host_id = 'node-b' AND section = ?`,
		sectionName,
	); err != nil {
		t.Fatalf("corrupt node-b section: %v", err)
	}

	_, err := api.Snapshot(context.Background(), Query{})
	if err == nil {
		t.Fatal("Snapshot succeeded, want the section read error")
	}
	if !strings.Contains(err.Error(), "node-b") {
		t.Fatalf("Snapshot error = %v, want it to name node-b", err)
	}

	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.inFlight) != 0 {
		t.Fatalf("inFlight = %v, want empty after a pre-pass error", api.inFlight)
	}
}

// TestStaleAfterMatchesPluginRefreshInterval pins the mirror comment: a change
// to plugin.SectionRefreshInterval must update staleAfter too.
func TestStaleAfterMatchesPluginRefreshInterval(t *testing.T) {
	if staleAfter != plugin.SectionRefreshInterval {
		t.Fatalf("staleAfter = %s, want plugin.SectionRefreshInterval = %s",
			staleAfter, plugin.SectionRefreshInterval)
	}
}
