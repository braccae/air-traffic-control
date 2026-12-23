package logapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

type searchResponse struct {
	Query  string `json:"query"`
	Hosts  []Host `json:"hosts"`
	Totals Totals `json:"totals"`
	Error  string `json:"error"`
}

func newTestAPI(t *testing.T) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open hostcache store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	api, err := NewAPI(Options{Store: store})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api, store
}

func getSearch(t *testing.T, api *API, target string) (*httptest.ResponseRecorder, searchResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body searchResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func seedHost(t *testing.T, store *hostcache.Store, nodeJSON string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{NodeJSON: json.RawMessage(nodeJSON)}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
}

func seedLogs(t *testing.T, store *hostcache.Store, hostID, raw string) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, sectionName, json.RawMessage(raw)); err != nil {
		t.Fatalf("seed logs section for %s: %v", hostID, err)
	}
}

func hostByName(t *testing.T, hosts []Host, name string) Host {
	t.Helper()
	for _, host := range hosts {
		if host.Hostname == name {
			return host
		}
	}
	t.Fatalf("host %q not in %+v", name, hosts)
	return Host{}
}

// linesPayload builds a journald-shaped payload with n numbered lines.
func linesPayload(n int) string {
	entries := make([]string, n)
	for i := range entries {
		entries[i] = fmt.Sprintf("line %03d", i)
	}
	raw, err := json.Marshal(map[string]any{"lines": entries, "unit": "test.service", "count": n})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestSearchEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs/search = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 0 || body.Totals != (Totals{}) {
		t.Fatalf("empty-store payload = %+v", body)
	}
	// An empty search must encode slices as [] rather than null.
	if !strings.Contains(rec.Body.String(), `"hosts":[]`) {
		t.Fatalf("empty payload has a null host list: %s", rec.Body.String())
	}
}

func TestSearchAggregatesHostsSorted(t *testing.T) {
	api, store := newTestAPI(t)

	// Seeded out of order: the response must sort by hostname.
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"bet","datacenter":"dc-2"}`)
	seedLogs(t, store, "node-b", `{"lines":["b one","b two"],"unit":"sshd","count":2}`)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alp","datacenter":"dc-1"}`)
	seedLogs(t, store, "node-a", `{"lines":["a one"],"unit":"nginx","count":1}`)

	seedHost(t, store, `{"id":"node-c","name":"gamma","shortName":"gam","datacenter":"dc-3"}`)
	seedLogs(t, store, "node-c", `{"lines":["c one","c two","c three"],"unit":"","count":3}`)

	rec, body := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs/search = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want 3", body.Hosts)
	}
	wantOrder := []string{"alpha", "beta", "gamma"}
	for i, want := range wantOrder {
		if body.Hosts[i].Hostname != want {
			t.Fatalf("host order = %+v, want %v", body.Hosts, wantOrder)
		}
	}
	if body.Hosts[0].Datacenter != "dc-1" || body.Hosts[1].Datacenter != "dc-2" || body.Hosts[2].Datacenter != "dc-3" {
		t.Fatalf("datacenters not mirrored: %+v", body.Hosts)
	}
	if body.Hosts[1].Unit != "sshd" || body.Hosts[2].Unit != "" {
		t.Fatalf("units = %q, %q", body.Hosts[1].Unit, body.Hosts[2].Unit)
	}
	want := Totals{Hosts: 3, HostsWithLogs: 3, Lines: 6, Matched: 6}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}
}

func TestSearchMatchesCaseInsensitivelyAndEmptyQuery(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["Error: disk full","all good","error: retry"],"unit":"kernel"}`)

	_, body := getSearch(t, api, "/api/logs/search?q=ERROR")
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want one", body.Hosts)
	}
	host := body.Hosts[0]
	if host.Matched != 2 || len(host.Lines) != 2 {
		t.Fatalf("q=ERROR matched=%d lines=%+v, want 2", host.Matched, host.Lines)
	}
	if host.Lines[0] != "Error: disk full" || host.Lines[1] != "error: retry" {
		t.Fatalf("lines = %+v, want the original casing in order", host.Lines)
	}
	if body.Totals.Matched != 2 || body.Totals.Lines != 2 {
		t.Fatalf("totals = %+v", body.Totals)
	}

	// An empty q keeps every line (journald already returns only the tail).
	_, body = getSearch(t, api, "/api/logs/search?q=")
	if got := body.Hosts[0]; got.Matched != 3 || len(got.Lines) != 3 {
		t.Fatalf("empty q matched=%d lines=%+v, want all 3", got.Matched, got.Lines)
	}
}

func TestSearchHostFilter(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alp"}`)
	seedLogs(t, store, "node-a", `{"lines":["a"]}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"bet"}`)
	seedLogs(t, store, "node-b", `{"lines":["b"]}`)

	cases := []struct {
		filter string
		want   string
	}{
		{"node-a", "alpha"}, // exact id
		{"ALPHA", "alpha"},  // case-insensitive name
		{"alp", "alpha"},    // case-insensitive short name
		{"beta", "beta"},
	}
	for _, tc := range cases {
		_, body := getSearch(t, api, "/api/logs/search?host="+tc.filter)
		if len(body.Hosts) != 1 || body.Hosts[0].Hostname != tc.want {
			t.Fatalf("host=%s hosts = %+v, want only %s", tc.filter, body.Hosts, tc.want)
		}
	}

	_, body := getSearch(t, api, "/api/logs/search?host=missing")
	if len(body.Hosts) != 0 || body.Totals != (Totals{}) {
		t.Fatalf("unknown host payload = %+v, want empty", body)
	}
}

func TestSearchLimit(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", linesPayload(250))

	// Explicit limit.
	_, body := getSearch(t, api, "/api/logs/search?limit=5")
	if len(body.Hosts[0].Lines) != 5 || body.Hosts[0].Matched != 250 || !body.Hosts[0].Truncated {
		t.Fatalf("limit=5 host = %+v", body.Hosts[0])
	}

	// The maximum accepted limit still hits the per-host cap.
	rec, body := getSearch(t, api, "/api/logs/search?limit=1000")
	if rec.Code != http.StatusOK || len(body.Hosts[0].Lines) != perHostLimit {
		t.Fatalf("limit=1000 = %d, %d lines; want 200 and %d lines", rec.Code, len(body.Hosts[0].Lines), perHostLimit)
	}

	for _, raw := range []string{"1001", "abc", "0", "-3"} {
		rec, _ := getSearch(t, api, "/api/logs/search?limit="+raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("limit=%s = %d, want 400: %s", raw, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["error"] == "" {
			t.Fatalf("limit=%s error payload = %q (err %v)", raw, rec.Body.String(), err)
		}
	}
}

func TestSearchDefaultLimit(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", linesPayload(150))
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedLogs(t, store, "node-b", linesPayload(150))

	_, body := getSearch(t, api, "/api/logs/search")
	if len(body.Hosts) != 2 || body.Totals.Lines != DefaultLimit {
		t.Fatalf("totals = %+v, want the %d-line default across hosts", body.Totals, DefaultLimit)
	}
	if body.Totals.Matched != 300 || !body.Totals.Truncated {
		t.Fatalf("totals = %+v, want 300 matched and truncated", body.Totals)
	}
}

func TestSearchPerHostAndTotalTruncation(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", linesPayload(150))
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedLogs(t, store, "node-b", linesPayload(150))

	_, body := getSearch(t, api, "/api/logs/search?limit=200")
	if body.Totals.Lines != 200 || body.Totals.Matched != 300 || !body.Totals.Truncated {
		t.Fatalf("totals = %+v, want 200 of 300 lines and truncated", body.Totals)
	}
	alpha, beta := body.Hosts[0], body.Hosts[1]
	if alpha.Truncated || !beta.Truncated {
		t.Fatalf("truncated flags alpha=%v beta=%v, want false/true (budget spent in host order)", alpha.Truncated, beta.Truncated)
	}
	if len(alpha.Lines) != 150 || len(beta.Lines) != 50 {
		t.Fatalf("lines alpha=%d beta=%d, want 150/50", len(alpha.Lines), len(beta.Lines))
	}
}

func TestSearchMalformedSections(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{not json`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedLogs(t, store, "node-b", `{"lines":"oops","unit":"sshd"}`)

	seedHost(t, store, `{"id":"node-c","name":"gamma"}`)
	seedLogs(t, store, "node-c", `["a", 3, null, "b"]`)

	seedHost(t, store, `{"id":"node-d","name":"delta"}`)
	seedLogs(t, store, "node-d", `{"lines":["x", 1, "y"]}`)

	// No cached section: skipped silently.
	seedHost(t, store, `{"id":"node-e","name":"epsilon"}`)

	rec, body := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs/search = %d, want 200 even with malformed sections: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 4 {
		t.Fatalf("hosts = %+v, want the four hosts with a section", body.Hosts)
	}
	alpha := hostByName(t, body.Hosts, "alpha")
	if !strings.Contains(strings.Join(alpha.Warnings, " "), "not a JSON object or line list") || len(alpha.Lines) != 0 {
		t.Fatalf("alpha = %+v, want a decode warning and no lines", alpha)
	}
	beta := hostByName(t, body.Hosts, "beta")
	if !strings.Contains(strings.Join(beta.Warnings, " "), "lines field is not a list") || beta.Unit != "sshd" {
		t.Fatalf("beta = %+v, want the lines-type warning and the unit", beta)
	}
	gamma := hostByName(t, body.Hosts, "gamma")
	if len(gamma.Warnings) != 0 || strings.Join(gamma.Lines, ",") != "a,b" {
		t.Fatalf("gamma = %+v, want the string entries of a bare array", gamma)
	}
	delta := hostByName(t, body.Hosts, "delta")
	if delta.Unit != "" || strings.Join(delta.Lines, ",") != "x,y" {
		t.Fatalf("delta = %+v, want non-string entries dropped and unit empty", delta)
	}
	// Only gamma and delta decoded with lines.
	want := Totals{Hosts: 4, HostsWithLogs: 2, Lines: 4, Matched: 4}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}
}

func TestSearchUpdatedAt(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedLogs(t, store, "node-a", `{"lines":["a"]}`)

	entry, ok, err := store.GetHostSection("node-a", sectionName)
	if err != nil || !ok {
		t.Fatalf("read seeded section: ok=%v err=%v", ok, err)
	}

	_, body := getSearch(t, api, "/api/logs/search")
	if got := body.Hosts[0].UpdatedAt; got != entry.UpdatedAt || got == 0 {
		t.Fatalf("updatedAt = %d, want the cached %d", got, entry.UpdatedAt)
	}
}

func TestSearchMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/logs/search", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/logs/search = %d, want 405", rec.Code)
	}
}

func TestSearchStoreError(t *testing.T) {
	api, store := newTestAPI(t)
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getSearch(t, api, "/api/logs/search")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/logs/search on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["error"] == "" {
		t.Fatalf("error payload = %q (err %v)", rec.Body.String(), err)
	}
}

// TestSnapshotHonorsCancelledContext covers the request-timeout path offline: a
// slow store read cannot be injected through the concrete *hostcache.Store, but
// the deadline is checked before the first read and between reads, so a
// cancelled context must abort the snapshot.
func TestSnapshotHonorsCancelledContext(t *testing.T) {
	api, _ := newTestAPI(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := api.Snapshot(ctx, Query{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot(cancelled) error = %v, want context.Canceled", err)
	}
}

// TestPackageNeverProbesHosts guards the read-only contract: the package may use
// net/http for handler types but must never open a connection, run a command or
// import an SSH client.
func TestPackageNeverProbesHosts(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	forbiddenImports := []string{`"os/exec"`, `"net"`, `"golang.org/x/crypto/ssh"`}
	clientCalls := []string{"http.Client", "http.Get(", "http.Post(", "http.DefaultClient", "http.NewRequest"}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, forbidden := range forbiddenImports {
			if strings.Contains(string(source), forbidden) {
				t.Fatalf("%s imports %s; the log search API must never probe a host", name, forbidden)
			}
		}
		for _, call := range clientCalls {
			if strings.Contains(string(source), call) {
				t.Fatalf("%s uses %s; only the server handler may use net/http", name, call)
			}
		}
	}
}
