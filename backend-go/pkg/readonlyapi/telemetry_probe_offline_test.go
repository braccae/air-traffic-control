package readonlyapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestTelemetryRouteWithGlancesMetrics covers the branches where the Glances
// probe succeeds: its load/memory/cpu values override the script sections and
// a short script output exercises the out-of-range section guard.
func TestTelemetryRouteWithGlancesMetrics(t *testing.T) {
	api, store := newHandlerAPI(t, nil)
	seedLocalHost(t, store)

	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		if strings.Contains(cmd, "curl -s --connect-timeout 2 http://127.0.0.1:1/api/3/all") {
			return `{"cpu":{"total":12.5},"mem":{"used":4294967296,"total":17179869184},` +
				`"load":{"min1":0.5,"min5":0.4,"min15":0.3}}`, nil
		}
		if cmd == telemetryScript {
			return "0.9 0.8 0.7", nil // only one section: the rest are absent
		}
		return "", errors.New("tier unavailable")
	}}
	api.runnerResolver = fakeRunnerResolver{runner: runner}

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1&refresh=true"))
	for key, want := range map[string]any{
		"metricsSource":  "glances",
		"cpuUsage":       12.5,
		"loadAvg1m":      0.5,
		"loadAvg5m":      0.4,
		"loadAvg15m":     0.3,
		"memoryTotalGiB": 16.0,
		"memoryUsedGiB":  4.0,
	} {
		if body[key] != want {
			t.Errorf("%s = %v, want %v", key, body[key], want)
		}
	}
}

// TestTelemetryMetricsSourceFallbacks covers the pcp and cockpit-bridge labels
// chosen when Glances yields nothing but the probe script finds those tools.
func TestTelemetryMetricsSourceFallbacks(t *testing.T) {
	script := func(pcp, cockpit string) string {
		return strings.Join([]string{
			"1 2 3", "1000 100 50", "4", "CPU", "up 1 day", "OS", "10 5",
			"NO_GLANCES", pcp, cockpit, "NO_ARC", "NO_POOL",
		}, "---SPLIT---")
	}

	current := script("/usr/bin/pcp", "NO_COCKPIT")
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		if cmd == telemetryScript {
			return current, nil
		}
		return "", errors.New("tier unavailable")
	}}
	api, store := newHandlerAPI(t, runner)
	seedLocalHost(t, store)

	if body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1&refresh=true")); body["metricsSource"] != "pcp" {
		t.Errorf("pcp metricsSource = %v", body["metricsSource"])
	}

	current = script("NO_PCP", "/usr/bin/cockpit-bridge")
	if body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1&refresh=true")); body["metricsSource"] != "cockpit-bridge" {
		t.Errorf("cockpit metricsSource = %v", body["metricsSource"])
	}
}
