package readonlyapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// seedLocalHost rewrites node-1 so the Glances route is loopback and the API
// port is closed, keeping the multi-tier probe off any real network.
func seedLocalHost(t *testing.T, store *hostcache.Store) {
	t.Helper()
	blob := json.RawMessage(`{"id":"node-1","name":"n1","shortName":"n1","ip":"127.0.0.1","tailscaleHost":"n1.ts.net","apiPort":1}`)
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID: "node-1", Name: "n1", ShortName: "n1", IP: "127.0.0.1",
		TailscaleHost: "n1.ts.net", NodeJSON: blob,
	}); err != nil {
		t.Fatalf("seed local host: %v", err)
	}
}

func TestTelemetryRouteOffline(t *testing.T) {
	// telemetryState is process-global and keeps a sparkline history, so reset
	// it to the baseline to keep -count repetitions independent.
	telemetryState.Lock()
	telemetryState.values = baseTelemetry()
	telemetryState.Unlock()

	api, store := newHandlerAPI(t, nil)
	seedLocalHost(t, store)

	probeOut := strings.Join([]string{
		"0.50 0.40 0.30 1/100 1234",
		"16000 4000 2000",
		"8",
		"AMD EPYC 8-Core",
		"up 3 days, 2 hours",
		"Fedora Linux 42",
		"100 40",
		"/usr/bin/glances",
		"NO_PCP",
		"NO_COCKPIT",
		"3221225472",
		"tank 7.27T 3.14T 4.13T 43% ONLINE",
	}, "---SPLIT---")
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		if cmd == telemetryScript {
			return probeOut, nil
		}
		return "", errors.New("tier unavailable")
	}}
	api.runnerResolver = fakeRunnerResolver{runner: runner}

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1"))
	if body["fromCache"] != false {
		t.Fatalf("fromCache = %v, want false", body["fromCache"])
	}
	for key, want := range map[string]any{
		"vCpus":          float64(8),
		"cpuModel":       "AMD EPYC 8-Core",
		"memoryTotalGiB": 15.6,
		"memoryUsedGiB":  3.9,
		"arcCacheGiB":    3.0,
		"buffCacheGiB":   2.0,
		"zfsTankTotalTb": 7.27,
		"zfsTankUsedTb":  3.14,
		"zfsRaidType":    "ZFS Pool (tank)",
		"zfsScrubStatus": "ZFS: ONLINE (43% allocated)",
		"metricsSource":  "glances",
		"cpuUsage":       6.3,
		"loadAvg1m":      0.5,
	} {
		if body[key] != want {
			t.Errorf("%s = %v, want %v", key, body[key], want)
		}
	}
	if spark, _ := body["sparkline"].([]any); len(spark) != 1 {
		t.Errorf("sparkline = %v, want one real sample", body["sparkline"])
	}

	// Real uptime/osDescription were merged into the persisted host blob.
	rec, ok, err := store.GetHostByID("node-1")
	if err != nil || !ok {
		t.Fatalf("host read-back: ok=%v err=%v", ok, err)
	}
	var blob map[string]any
	if err := json.Unmarshal(rec.NodeJSON, &blob); err != nil {
		t.Fatalf("decode node blob: %v", err)
	}
	if blob["uptime"] != "3 days, 2 hours" || blob["osDescription"] != "Fedora Linux 42" {
		t.Fatalf("persisted node fields = %v", blob)
	}

	// The 15s telemetry cache serves the next read.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1"))
	if body["fromCache"] != true || body["cpuUsage"] != 6.3 {
		t.Fatalf("cached envelope = %v", body)
	}

	// refresh=true bypasses the cache.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/telemetry?node=node-1&refresh=true"))
	if body["fromCache"] != false {
		t.Fatalf("refresh fromCache = %v, want false", body["fromCache"])
	}
}

func TestTelemetryRouteErrors(t *testing.T) {
	api, store := newHandlerAPI(t, &fakeRunner{fn: func(string) (string, error) {
		return "", errors.New("ssh: connection refused")
	}})
	seedLocalHost(t, store)

	if rr := doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1"); rr.Code != http.StatusBadGateway {
		t.Fatalf("probe failure status = %d, want 502", rr.Code)
	}

	emptyStore := openEmptyStore(t)
	if rr := doRequest(t, &API{store: emptyStore}, http.MethodGet, "/api/telemetry"); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty inventory status = %d, want 503", rr.Code)
	}
}

func TestNodeGlancesRouteOffline(t *testing.T) {
	api, store := newHandlerAPI(t, nil)
	seedLocalHost(t, store)

	// Tier 2 (SSH localhost curl) answers with a valid Glances REST payload.
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		if strings.Contains(cmd, "curl -s --connect-timeout 2 http://127.0.0.1:1/api/3/all") {
			return `{"cpu":{"total":12.5},"mem":{"percent":50,"used":1024,"total":2048},"load":{"min1":0.5,"min5":0.4,"min15":0.3}}`, nil
		}
		return "", errors.New("tier unavailable")
	}}
	api.runnerResolver = fakeRunnerResolver{runner: runner}

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/telemetry/glances"))
	glances, _ := body["glances"].(map[string]any)
	if body["success"] != true || glances["source"] != "ssh_localhost_curl" {
		t.Fatalf("glances envelope = %v", body)
	}

	// Every tier exhausted: honest 502 instead of synthetic metrics.
	runner.fn = func(string) (string, error) { return "", errors.New("tier unavailable") }
	rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/telemetry/glances")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("exhausted tiers status = %d, want 502", rr.Code)
	}
	if body := decodeBody(t, rr); body["success"] != false || body["error"] == "" {
		t.Fatalf("exhausted envelope = %v", body)
	}
}

func TestContainersRoutesOffline(t *testing.T) {
	probeOut := strings.Join([]string{
		"  1000 core sh -c ps -eo uid,user:32,args --no-headers",
		"===PASSWD===",
		"root:x:0:0:root:/root:/bin/bash",
		"core:x:1000:1000:Core:/home/core:/bin/bash",
		"===SUBUID===",
		"core:655360:65536",
		"===LINGER===",
		"core",
		"===RUNUSER===",
		"/run/user/1000/podman/podman.sock",
		"===ROOTPODMAN===",
		`[{"Id":"aaaaaaaaaaaabbbb","Names":["web"],"Image":"nginx","Status":"Up 1 hour"}]`,
		"===ROOTPODS===",
		`[{"Id":"pppp","Name":"app"}]`,
		"===ROOTSTATS===",
		`[{"ID":"aaaaaaaaaaaabbbb","Name":"web","cpu_percent":"1.5","mem_usage":"10MiB / 1GiB"}]`,
		"===USERPROBES===",
		"---USER_PS:core:1000---",
		"[]",
		"---USER_PODS:core:1000---",
		"[]",
		"---USER_STATS:core:1000---",
		"[]",
		"===DOCKER_CLI===",
		"NO_DOCKER",
		"===DOCKER===",
		"NO_DOCKER",
	}, "\n")
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		if strings.Contains(cmd, "===PASSWD===") {
			return probeOut, nil
		}
		return "", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/containers"))
	if body["fromCache"] != false || body["hasDocker"] != false {
		t.Fatalf("live envelope = %v", body)
	}
	if root, _ := body["rootContainers"].([]any); len(root) != 1 {
		t.Fatalf("rootContainers = %v", body["rootContainers"])
	} else if c, _ := root[0].(map[string]any); c["cpu"] != "1.5" || c["memory"] != "10MiB" {
		t.Fatalf("container stats = %v", c)
	}
	if pods, _ := body["rootPods"].([]any); len(pods) != 1 {
		t.Fatalf("rootPods = %v", body["rootPods"])
	}
	if ids, _ := body["identities"].([]any); len(ids) != 1 {
		t.Fatalf("identities = %v", body["identities"])
	}

	// Cached read, including the host-query spelling of the same route.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/containers"))
	if body["fromCache"] != true {
		t.Fatalf("cached fromCache = %v", body["fromCache"])
	}
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/podman/containers?host=node-1"))
	if body["fromCache"] != true {
		t.Fatalf("podman containers fromCache = %v", body["fromCache"])
	}

	// refresh=true re-probes.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/containers?refresh=true"))
	if body["fromCache"] != false {
		t.Fatalf("refresh fromCache = %v", body["fromCache"])
	}

	// Probe failure is reported honestly as 502.
	runner.fn = func(string) (string, error) { return "", errors.New("ssh: connection refused") }
	if rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/containers?refresh=true"); rr.Code != http.StatusBadGateway {
		t.Fatalf("probe failure status = %d, want 502", rr.Code)
	}
}

func TestTelemetryHelpers(t *testing.T) {
	cases := []struct {
		info nodeTelemetryInfo
		want string
	}{
		{nodeTelemetryInfo{TailscaleIP: "100.0.0.1", IP: "10.0.0.1"}, "100.0.0.1"},
		{nodeTelemetryInfo{IP: "10.0.0.1", TailscaleHost: "n.ts.net"}, "10.0.0.1"},
		{nodeTelemetryInfo{TailscaleHost: "n.ts.net", FallbackIP: "1.2.3.4"}, "n.ts.net"},
		{nodeTelemetryInfo{FallbackIP: "1.2.3.4"}, "1.2.3.4"},
		{nodeTelemetryInfo{}, "127.0.0.1"},
	}
	for _, c := range cases {
		if got := c.info.glanceRoute(); got != c.want {
			t.Errorf("glanceRoute(%+v) = %q, want %q", c.info, got, c.want)
		}
	}

	rec := hostcache.NodeRecord{ID: "id", Name: "name", IP: "10.1.1.1", TailscaleIP: "100.1.1.1", TailscaleHost: "h.ts.net"}
	info := parseTelemetryInfo(rec)
	if info.ID != "id" || info.Name != "name" || info.IP != "10.1.1.1" || info.TailscaleIP != "100.1.1.1" || info.TailscaleHost != "h.ts.net" {
		t.Fatalf("fallback info = %+v", info)
	}
	rec.NodeJSON = json.RawMessage(`{"id":"json-id","apiPort":61208}`)
	if info := parseTelemetryInfo(rec); info.ID != "json-id" || info.APIPort != 61208 || info.Name != "name" {
		t.Fatalf("json info = %+v", info)
	}

	if got := floatAt([]string{"1.5"}, 0); got != 1.5 {
		t.Errorf("floatAt = %v", got)
	}
	if got := floatAt([]string{"x"}, 0); got != 0 {
		t.Errorf("floatAt(bad) = %v", got)
	}
	if got := floatAt(nil, 3); got != 0 {
		t.Errorf("floatAt(out of range) = %v", got)
	}
	if got := parseFloatPrefix("7.27T"); got != 7.27 {
		t.Errorf("parseFloatPrefix = %v", got)
	}
	if got := parseFloatPrefix("T"); got != 0 {
		t.Errorf("parseFloatPrefix(no digits) = %v", got)
	}
	if got := roundTo(1.234, 2); got != 1.23 {
		t.Errorf("roundTo = %v", got)
	}
}
