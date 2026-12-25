package glances

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const validGlancesJSON = `{
	"cpu": {"total": 14.5},
	"mem": {"used": 34359738368, "total": 68719476736},
	"load": {"min1": 0.42, "min5": 0.58, "min15": 0.61}
}`

// roundTripFunc lets a test stand in for the network without opening a socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func stubResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func testServerHostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return host, port
}

// installFakeGlances puts a shell script named "glances" first on PATH so the
// CLI fallback can be exercised without a real Glances installation.
func installFakeGlances(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake glances script requires a POSIX shell")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "glances")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake glances: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func failingHTTPClient() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
}

func TestFetchTelemetry_FallsBackToV3OnV4StatusError(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/api/4/all":
			http.Error(w, "v4 unavailable", http.StatusInternalServerError)
		case "/api/3/all":
			fmt.Fprint(w, validGlancesJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host, port := testServerHostPort(t, srv)
	telem, err := NewClient(host, port).FetchTelemetry("node-v3")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if telem.NodeID != "node-v3" || telem.MemoryTotalGiB != 64 {
		t.Errorf("unexpected telemetry: %+v", telem)
	}
	want := []string{"/api/4/all", "/api/3/all"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Errorf("requested paths = %v, want %v", paths, want)
	}
}

func TestFetchTelemetry_FallsBackToV3OnV4BadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/4/all":
			fmt.Fprint(w, `{"cpu": `)
		case "/api/3/all":
			fmt.Fprint(w, validGlancesJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host, port := testServerHostPort(t, srv)
	telem, err := NewClient(host, port).FetchTelemetry("node-badjson")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if telem.LoadAvg1m != 0.42 {
		t.Errorf("load1 = %v, want 0.42", telem.LoadAvg1m)
	}
}

func TestFetchTelemetry_NonLocalHostDoesNotRunCLI(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "glances-called")
	t.Setenv("GLANCES_MARKER", marker)
	installFakeGlances(t, `echo called > "$GLANCES_MARKER"
printf '%s' '{"cpu": {"total": 1.0}}'`)

	client := &Client{
		host: "10.20.30.40",
		port: 61208,
		httpClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return stubResponse(http.StatusServiceUnavailable, "down"), nil
		})},
	}
	_, err := client.FetchTelemetry("remote")
	if err == nil || !strings.Contains(err.Error(), "10.20.30.40") {
		t.Fatalf("expected error naming the host, got %v", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("glances CLI must not run for a non-local host (stat err = %v)", statErr)
	}
}

func TestFetchTelemetry_NonLocalHostFailures(t *testing.T) {
	tests := []struct {
		name   string
		client *http.Client
	}{
		{"transport errors", failingHTTPClient()},
		{"invalid JSON", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return stubResponse(http.StatusOK, "not json"), nil
		})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &Client{host: "10.20.30.40", port: 61208, httpClient: tt.client}
			if _, err := client.FetchTelemetry("remote"); err == nil {
				t.Fatal("expected an error when both REST endpoints fail")
			}
		})
	}
}

func TestFetchTelemetry_LocalHostCLIFallback(t *testing.T) {
	installFakeGlances(t, `printf '%s' '{"cpu": {"total": 5.5}, "mem": {"used": 1073741824, "total": 2147483648}, "load": {"min1": 1.5, "min5": 2.5, "min15": 3.5}}'`)

	// Empty hosts are rejected by host validation before any URL is built;
	// only valid local host tokens reach the CLI fallback.
	for _, host := range []string{"127.0.0.1", "localhost", "::1", "127.0.0.5"} {
		t.Run(fmt.Sprintf("host=%q", host), func(t *testing.T) {
			client := &Client{host: host, port: 61208, httpClient: failingHTTPClient()}
			telem, err := client.FetchTelemetry("dev-pc")
			if err != nil {
				t.Fatalf("expected CLI fallback to succeed: %v", err)
			}
			if telem.NodeID != "dev-pc" || telem.CPUUsage != 5.5 || telem.MemoryTotalGiB != 2 {
				t.Fatalf("unexpected telemetry: %+v", telem)
			}
		})
	}
}

func TestFetchTelemetry_LocalCLIFallbackFailures(t *testing.T) {
	tests := []struct{ name, script string }{
		{"command exits non-zero", "exit 3"},
		{"invalid JSON", `printf 'not json'`},
		{"empty output", "exit 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeGlances(t, tt.script)
			client := &Client{host: "127.0.0.1", port: 61208, httpClient: failingHTTPClient()}
			if _, err := client.FetchTelemetry("dev-pc"); err == nil {
				t.Fatal("expected an error when the CLI fallback produces no usable payload")
			}
		})
	}
}

func TestFetchTelemetry_HTTPTimeout(t *testing.T) {
	installFakeGlances(t, "exit 1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	host, port := testServerHostPort(t, srv)
	client := NewClient(host, port)
	client.httpClient.Timeout = 50 * time.Millisecond
	if _, err := client.FetchTelemetry("slow"); err == nil {
		t.Fatal("expected the request timeout to surface as an error")
	}
}

func TestParseGlancesPayload_EmptySections(t *testing.T) {
	telem, err := parseGlancesPayload("node-empty", map[string]interface{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if telem.NodeID != "node-empty" || telem.Timestamp.IsZero() {
		t.Errorf("nodeID/timestamp not populated: %+v", telem)
	}
	if telem.CPUUsage != 0 || telem.MemoryUsedGiB != 0 || telem.MemoryTotalGiB != 0 ||
		telem.LoadAvg1m != 0 || telem.CPUTempC != 0 || telem.FanSpeedRPM != 0 || telem.VCPUs != 0 || telem.CPUModel != "" {
		t.Errorf("empty payload must not fabricate metrics: %+v", telem)
	}
}

func TestParseGlancesPayload_WrongTypes(t *testing.T) {
	payload := map[string]interface{}{
		"cpu": "not a map", "mem": []interface{}{1, 2}, "load": 42,
		"sensors": "not a list", "core": "not a map", "system": 7,
	}
	telem, err := parseGlancesPayload("node-types", payload)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if telem.CPUUsage != 0 || telem.MemoryUsedGiB != 0 || telem.LoadAvg5m != 0 || telem.VCPUs != 0 || telem.CPUModel != "" {
		t.Errorf("wrong-typed sections must be ignored: %+v", telem)
	}
}

func TestParseGlancesPayload_Sensors(t *testing.T) {
	tests := []struct {
		name       string
		sensors    []interface{}
		wantTemp   float64
		wantFanRPM int
	}{
		{
			name: "type match and first positive wins",
			sensors: []interface{}{
				"not a map",
				map[string]interface{}{"type": "temperature_core", "value": 45.5, "label": "Package id 0"},
				map[string]interface{}{"type": "temperature_core", "value": 60.0, "label": "Core 0"},
				map[string]interface{}{"type": "fan_speed", "value": 1200.0, "label": "CPU Fan"},
				map[string]interface{}{"type": "fan_speed", "value": 900.0, "label": "fan2"},
				map[string]interface{}{"type": "temperature_core", "value": 0.0, "label": "Zero"},
				map[string]interface{}{"type": "temperature_core", "value": -5.0, "label": "Negative"},
			},
			wantTemp: 45.5, wantFanRPM: 1200,
		},
		{
			name: "label match",
			sensors: []interface{}{
				map[string]interface{}{"type": "temperature_sensor", "value": 51.0, "label": "CPU Temp"},
				map[string]interface{}{"type": "fan_sensor", "value": 800.0, "label": "Chassis Fan"},
			},
			wantTemp: 51.0, wantFanRPM: 800,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			telem, _ := parseGlancesPayload("node-sensors", map[string]interface{}{"sensors": tt.sensors})
			if telem.CPUTempC != tt.wantTemp || telem.FanSpeedRPM != tt.wantFanRPM {
				t.Errorf("temp/fan = %v/%v, want %v/%v", telem.CPUTempC, telem.FanSpeedRPM, tt.wantTemp, tt.wantFanRPM)
			}
		})
	}
}

func TestParseGlancesPayload_CoreAndSystem(t *testing.T) {
	tests := []struct {
		name      string
		payload   map[string]interface{}
		wantVCPUs int
		wantModel string
	}{
		{"physical cores win", map[string]interface{}{"core": map[string]interface{}{"phys": 8.0, "log": 16.0}, "cpu": map[string]interface{}{"cpucore": 4.0}, "system": map[string]interface{}{"cpu_name": "AMD Ryzen"}}, 8, "AMD Ryzen"},
		{"logical cores when physical missing", map[string]interface{}{"core": map[string]interface{}{"log": 12.0}}, 12, ""},
		{"cpu cpucore fallback", map[string]interface{}{"cpu": map[string]interface{}{"cpucore": 6.0}}, 6, ""},
		{"zero physical cores fall through", map[string]interface{}{"core": map[string]interface{}{"phys": 0.0, "log": 16.0}, "cpu": map[string]interface{}{"cpucore": 4.0}}, 4, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			telem, _ := parseGlancesPayload("node-core", tt.payload)
			if telem.VCPUs != tt.wantVCPUs || telem.CPUModel != tt.wantModel {
				t.Errorf("vcpus/model = %d/%q, want %d/%q", telem.VCPUs, telem.CPUModel, tt.wantVCPUs, tt.wantModel)
			}
		})
	}
}
