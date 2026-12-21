package searchapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// fakeStore is the in-memory Store used by the handler tests.
type fakeStore struct {
	hosts         []hostcache.NodeRecord
	containers    map[string]hostcache.ContainersEntry
	sections      map[string]hostcache.SectionEntry
	hostsErr      error
	containersErr error
	sectionErr    error
}

var _ Store = (*fakeStore)(nil)

func (f *fakeStore) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if f.hostsErr != nil {
		return nil, f.hostsErr
	}
	return f.hosts, nil
}

func (f *fakeStore) GetHostContainers(hostID string) (hostcache.ContainersEntry, bool, error) {
	if f.containersErr != nil {
		return hostcache.ContainersEntry{}, false, f.containersErr
	}
	entry, ok := f.containers[hostID]
	return entry, ok, nil
}

func (f *fakeStore) GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error) {
	if f.sectionErr != nil {
		return hostcache.SectionEntry{}, false, f.sectionErr
	}
	entry, ok := f.sections[hostID+"/"+section]
	return entry, ok, nil
}

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return raw
}

// baseStore caches three hosts: h1 has containers, VMs and interfaces, h2 has a
// malformed node_json and no cached extras, h3 has malformed container and
// section blobs.
func baseStore(t *testing.T) *fakeStore {
	return &fakeStore{
		hosts: []hostcache.NodeRecord{
			{
				ID: "h1", Name: "web-01", ShortName: "wbshort", Group: "prodgroup",
				Folder: "folder-a", IP: "10.0.0.5", TailscaleIP: "100.64.0.5",
				Status: "online",
				NodeJSON: mustRaw(t, map[string]any{
					"osDescription": "Debian GNU/Linux 12",
					"specs":         map[string]any{"cpu": "AMD Ryzen 9"},
				}),
			},
			{
				ID: "h2", Name: "db-01", IP: "10.0.0.6", Status: "stopped",
				NodeJSON: json.RawMessage(`{"osDescription":`), // malformed
			},
			{
				ID: "h3", Name: "edge-01", IP: "10.0.0.7", Status: "degraded",
				NodeJSON: mustRaw(t, map[string]any{"osDescription": "Alpine Linux"}),
			},
		},
		containers: map[string]hostcache.ContainersEntry{
			"h1": {
				RootContainersJSON: mustRaw(t, []map[string]any{
					{"name": "nginx", "image": "docker.io/library/nginx:latest", "status": "running"},
				}),
				RootPodsJSON: mustRaw(t, []map[string]any{
					{"name": "pod-a", "containers": []map[string]any{
						{"name": "redis", "image": "quay.io/redis:7", "status": "running"},
					}},
				}),
				DockerContainersJSON: mustRaw(t, []map[string]any{
					{"name": "legacy", "image": "postgres:16", "status": "exited"},
				}),
			},
			"h3": {
				RootContainersJSON: json.RawMessage(`[{"name":"ok-container","image":"ok-image"}, "bogus", {"name":5}]`),
			},
		},
		sections: map[string]hostcache.SectionEntry{
			"h1/vms": {DataJSON: mustRaw(t, map[string]any{"vms": []map[string]any{
				{"vmid": 100, "name": "100 (kvm-web)", "subtext": "KVM Guest (web)", "status": "RUNNING", "type": "linux"},
			}})},
			"h1/interfaces": {DataJSON: mustRaw(t, map[string]any{"interfaces": []map[string]any{
				{"name": "eth0", "ip": "10.0.0.5/24", "mac": "aa:bb:cc", "status": "UP"},
				{"name": "tailscale0", "ip": "100.64.0.5/32"},
			}})},
			"h3/vms":        {DataJSON: json.RawMessage(`not json`)},
			"h3/interfaces": {DataJSON: json.RawMessage(`{"interfaces":[{"name":"ethX","ip":5}]}`)},
		},
	}
}

func serve(t *testing.T, api *API, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	if method == "" {
		method = http.MethodGet
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

type searchCase struct {
	name       string
	method     string
	target     string
	store      Store
	wantStatus int
	wantError  string
	wantKinds  []string
	wantTitles []string
}

func TestSearch(t *testing.T) {
	base := baseStore(t)
	brokenHostStore := &fakeStore{
		hosts:         []hostcache.NodeRecord{{ID: "h1", Name: "web-01"}},
		containersErr: errors.New("containers read failed"),
		sectionErr:    errors.New("section read failed"),
	}

	tests := []searchCase{
		{name: "host by name", store: base, target: "/api/search?q=web-01",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "host by short name", store: base, target: "/api/search?q=wbshort",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "host by group", store: base, target: "/api/search?q=prodgroup",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "host by folder", store: base, target: "/api/search?q=folder-a",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "host and interface by ip", store: base, target: "/api/search?q=10.0.0.5",
			wantKinds: []string{"host", "ip"}, wantTitles: []string{"web-01", "10.0.0.5/24"}},
		{name: "host and interface by tailscale ip", store: base, target: "/api/search?q=100.64.0.5",
			wantKinds: []string{"host", "ip"}, wantTitles: []string{"web-01", "100.64.0.5/32"}},
		{name: "host by status with malformed node json", store: base, target: "/api/search?q=stopped",
			wantKinds: []string{"host"}, wantTitles: []string{"db-01"}},
		{name: "host by os description", store: base, target: "/api/search?q=debian",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "host by specs cpu", store: base, target: "/api/search?q=ryzen",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "host without cached extras", store: base, target: "/api/search?q=db-01",
			wantKinds: []string{"host"}, wantTitles: []string{"db-01"}},
		{name: "no match", store: base, target: "/api/search?q=zzzz"},
		{name: "missing query", store: base, target: "/api/search"},
		{name: "blank query", store: base, target: "/api/search?q=%20%20"},
		{name: "container by name", store: base, target: "/api/search?q=nginx",
			wantKinds: []string{"container"}, wantTitles: []string{"nginx"}},
		{name: "container by image", store: base, target: "/api/search?q=postgres",
			wantKinds: []string{"container"}, wantTitles: []string{"legacy"}},
		{name: "container nested in a pod", store: base, target: "/api/search?q=redis",
			wantKinds: []string{"container"}, wantTitles: []string{"redis"}},
		{name: "container malformed entries skipped", store: base, target: "/api/search?q=ok-container",
			wantKinds: []string{"container"}, wantTitles: []string{"ok-container"}},
		{name: "container non-object entry ignored", store: base, target: "/api/search?q=bogus"},
		{name: "vm by name", store: base, target: "/api/search?q=kvm-web",
			wantKinds: []string{"vm"}, wantTitles: []string{"100 (kvm-web)"}},
		{name: "vm by subtext", store: base, target: "/api/search?q=KVM+Guest",
			wantKinds: []string{"vm"}, wantTitles: []string{"100 (kvm-web)"}},
		{name: "interface by ip", store: base, target: "/api/search?q=10.0.0.5/24",
			wantKinds: []string{"ip"}, wantTitles: []string{"10.0.0.5/24"}},
		{name: "interface by name", store: base, target: "/api/search?q=eth0",
			wantKinds: []string{"ip"}, wantTitles: []string{"10.0.0.5/24"}},
		{name: "malformed section entry skipped", store: base, target: "/api/search?q=ethX"},
		{name: "nil store", target: "/api/search?q=x", wantStatus: http.StatusInternalServerError, wantError: "search failed"},
		{name: "store list error", store: &fakeStore{hostsErr: errors.New("boom")}, target: "/api/search?q=x",
			wantStatus: http.StatusInternalServerError, wantError: "search failed"},
		{name: "per-host read error keeps the host hit", store: brokenHostStore, target: "/api/search?q=web-01",
			wantKinds: []string{"host"}, wantTitles: []string{"web-01"}},
		{name: "per-host read error hides cached entries", store: brokenHostStore, target: "/api/search?q=nginx"},
		{name: "non-GET", store: base, method: http.MethodPost, target: "/api/search",
			wantStatus: http.StatusMethodNotAllowed, wantError: "Method not allowed"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(t, NewAPI(Options{Store: tc.store}), tc.method, tc.target)
			wantStatus := tc.wantStatus
			if wantStatus == 0 {
				wantStatus = http.StatusOK
			}
			if rec.Code != wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, wantStatus, rec.Body.String())
			}
			if tc.wantError != "" {
				var body struct {
					Success bool   `json:"success"`
					Error   string `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode error body: %v", err)
				}
				if body.Success || body.Error != tc.wantError {
					t.Fatalf("error body = %+v, want success=false error=%q", body, tc.wantError)
				}
				return
			}

			if strings.Contains(rec.Body.String(), `"results":null`) {
				t.Fatalf("results must be an array, got %s", rec.Body.String())
			}
			var got Response
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if !got.Success {
				t.Fatalf("success = false: %+v", got)
			}
			if got.Count != len(got.Results) || got.Total < got.Count {
				t.Fatalf("inconsistent counts: total=%d count=%d results=%d", got.Total, got.Count, len(got.Results))
			}
			kinds := make([]string, len(got.Results))
			titles := make([]string, len(got.Results))
			for i, result := range got.Results {
				kinds[i] = result.Kind
				titles[i] = result.Title
			}
			if fmt.Sprint(kinds) != fmt.Sprint(tc.wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, tc.wantKinds)
			}
			if fmt.Sprint(titles) != fmt.Sprint(tc.wantTitles) {
				t.Fatalf("titles = %v, want %v", titles, tc.wantTitles)
			}
		})
	}
}

// manyStore caches n matching containers on one host.
func manyStore(t *testing.T, n int) *fakeStore {
	t.Helper()
	items := make([]map[string]any, n)
	for i := range items {
		items[i] = map[string]any{"name": fmt.Sprintf("unit-%03d", i), "image": "img"}
	}
	return &fakeStore{
		hosts:      []hostcache.NodeRecord{{ID: "h1", Name: "bulk"}},
		containers: map[string]hostcache.ContainersEntry{"h1": {RootContainersJSON: mustRaw(t, items)}},
	}
}

func TestSearchLimit(t *testing.T) {
	store := manyStore(t, 250)

	tests := []struct {
		name      string
		target    string
		wantCount int
		wantTotal int
		wantError bool
	}{
		{name: "default limit", target: "/api/search?q=unit", wantCount: DefaultLimit, wantTotal: 250},
		{name: "empty limit is default", target: "/api/search?q=unit&limit=", wantCount: DefaultLimit, wantTotal: 250},
		{name: "explicit limit", target: "/api/search?q=unit&limit=3", wantCount: 3, wantTotal: 250},
		{name: "at max limit", target: "/api/search?q=unit&limit=200", wantCount: 200, wantTotal: 250},
		{name: "clamped limit", target: "/api/search?q=unit&limit=999", wantCount: MaxLimit, wantTotal: 250},
		{name: "non-numeric limit", target: "/api/search?q=unit&limit=abc", wantError: true},
		{name: "zero limit", target: "/api/search?q=unit&limit=0", wantError: true},
		{name: "negative limit", target: "/api/search?q=unit&limit=-3", wantError: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(t, NewAPI(Options{Store: store}), "", tc.target)
			if tc.wantError {
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), `"invalid limit"`) {
					t.Fatalf("body = %s, want the invalid limit error", rec.Body.String())
				}
				return
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
			}
			var got Response
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got.Count != tc.wantCount || got.Total != tc.wantTotal {
				t.Fatalf("count=%d total=%d, want count=%d total=%d", got.Count, got.Total, tc.wantCount, tc.wantTotal)
			}
		})
	}
}

func TestSearchOrdersWithinKind(t *testing.T) {
	store := &fakeStore{hosts: []hostcache.NodeRecord{
		{ID: "b", Name: "node-b"},
		{ID: "a", Name: "node-a"},
	}}
	rec := serve(t, NewAPI(Options{Store: store}), "", "/api/search?q=node")
	var got Response
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Results) != 2 || got.Results[0].Title != "node-a" || got.Results[1].Title != "node-b" {
		t.Fatalf("results = %+v, want node-a then node-b", got.Results)
	}
}

// TestRealStoreSatisfiesInterface proves *hostcache.Store implements Store and
// that the handler works against a real (empty) cache database.
func TestRealStoreSatisfiesInterface(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	var _ Store = store

	rec := serve(t, NewAPI(Options{Store: store}), "", "/api/search?q=anything")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	var got Response
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Results == nil || len(got.Results) != 0 || got.Total != 0 || got.Count != 0 {
		t.Fatalf("empty store response = %+v, want an empty array", got)
	}
}
