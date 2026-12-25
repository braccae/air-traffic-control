package glances

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeRunner struct {
	calls []string
	fn    func(cmd string) (string, error)
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	return f.fn(cmd)
}

func TestCollect_Tier1HTTPSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/3/all" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"cpu":{"total":11.5},"mem":{"percent":25,"used":1024,"total":4096},"load":{"min1":1.1,"min5":2.2,"min15":3.3}}`)
	}))
	defer srv.Close()

	host, port := testServerHostPort(t, srv)
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		t.Fatalf("runner must not be called when tier 1 succeeds: %s", cmd)
		return "", nil
	}}
	got, err := Collect(context.Background(), runner, CollectOptions{Route: host, Port: port, Name: "peer-http"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Source != SourceHTTPRest {
		t.Errorf("source = %q, want %q", got.Source, SourceHTTPRest)
	}
	if got.CPU.Total != 11.5 || got.Mem.Percent != 25 || got.Load.Min15 != 3.3 {
		t.Errorf("unexpected payload: %+v", got)
	}
	if len(runner.calls) != 0 {
		t.Errorf("runner calls = %v, want none", runner.calls)
	}
}

func TestCollect_RedirectBehavior(t *testing.T) {
	newServers := func(t *testing.T) (*httptest.Server, *httptest.Server, *atomic.Int32) {
		t.Helper()
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			fmt.Fprint(w, `{"cpu":{"total":42},"mem":{"percent":75,"used":3072,"total":4096},"load":{"min1":4.2,"min5":5.2,"min15":6.2}}`)
		}))
		t.Cleanup(target.Close)
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		t.Cleanup(first.Close)
		return first, target, &targetHits
	}

	t.Run("default client refuses redirect", func(t *testing.T) {
		first, _, targetHits := newServers(t)
		host, port := testServerHostPort(t, first)
		got, err := Collect(context.Background(), nil, CollectOptions{Route: host, Port: port, Name: "peer-redirect"})
		if got != nil {
			t.Fatalf("payload = %+v, want nil (redirect must not be followed)", got)
		}
		if err == nil || !strings.Contains(err.Error(), "Tier 1 HTTP status 302") {
			t.Fatalf("error = %v, want Tier 1 HTTP status 302", err)
		}
		if hits := targetHits.Load(); hits != 0 {
			t.Fatalf("redirect target received %d requests, want 0", hits)
		}
	})

	t.Run("custom client keeps redirect behavior", func(t *testing.T) {
		first, _, targetHits := newServers(t)
		host, port := testServerHostPort(t, first)
		got, err := Collect(context.Background(), nil, CollectOptions{
			Route:      host,
			Port:       port,
			Name:       "peer-redirect-custom",
			HTTPClient: &http.Client{},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got == nil || got.Source != SourceHTTPRest || got.CPU.Total != 42 {
			t.Fatalf("unexpected payload: %+v", got)
		}
		if hits := targetHits.Load(); hits != 1 {
			t.Fatalf("redirect target received %d requests, want 1", hits)
		}
	})
}

func TestCollect_Defaults(t *testing.T) {
	var gotURL string
	var remaining time.Duration
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotURL = r.URL.String()
		if deadline, ok := r.Context().Deadline(); ok {
			remaining = time.Until(deadline)
		}
		return stubResponse(http.StatusOK, `{}`), nil
	})}

	got, err := Collect(context.Background(), nil, CollectOptions{HTTPClient: client})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotURL != "http://127.0.0.1:61208/api/3/all" {
		t.Errorf("url = %q, want the default route/port", gotURL)
	}
	if remaining <= 0 || remaining > 2*time.Second {
		t.Errorf("default tier timeout = %v, want within (0, 2s]", remaining)
	}
	if got.Source != SourceHTTPRest {
		t.Errorf("source = %q, want %q", got.Source, SourceHTTPRest)
	}
}

func TestCollect_RespectsTimeoutOption(t *testing.T) {
	var remaining time.Duration
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if deadline, ok := r.Context().Deadline(); ok {
			remaining = time.Until(deadline)
		}
		return stubResponse(http.StatusOK, `{}`), nil
	})}

	if _, err := Collect(context.Background(), nil, CollectOptions{HTTPClient: client, Timeout: 50 * time.Millisecond}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if remaining <= 0 || remaining > 50*time.Millisecond {
		t.Errorf("tier timeout = %v, want within (0, 50ms]", remaining)
	}
}

func TestCollect_Tier1Failures(t *testing.T) {
	tests := []struct {
		name   string
		route  string
		client *http.Client
		want   string
	}{
		{
			name:   "request construction error",
			route:  "bad host",
			client: failingHTTPClient(),
			want:   "Tier 1 HTTP failed",
		},
		{
			name:  "transport error",
			route: "127.0.0.1",
			client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("dial refused")
			})},
			want: "dial refused",
		},
		{
			name:  "decode error",
			route: "127.0.0.1",
			client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return stubResponse(http.StatusOK, `{"cpu": `), nil
			})},
			want: "Tier 1 HTTP decode failed",
		},
		{
			name:  "non-200 status",
			route: "127.0.0.1",
			client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return stubResponse(http.StatusServiceUnavailable, "down"), nil
			})},
			want: "Tier 1 HTTP status 503",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Collect(context.Background(), nil, CollectOptions{Route: tt.route, Port: 61208, HTTPClient: tt.client})
			if got != nil {
				t.Errorf("payload = %+v, want nil", got)
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "Tier 2") {
				t.Errorf("nil runner must skip lower tiers: %v", err)
			}
		})
	}
}

func TestCollect_TierFallbacks(t *testing.T) {
	tests := []struct {
		name       string
		run        func(cmd string) (string, error)
		wantSource string
		check      func(t *testing.T, got *MetricPayload)
	}{
		{
			name: "tier 2 ssh localhost curl",
			run: func(cmd string) (string, error) {
				if !strings.Contains(cmd, "curl") {
					return "", errors.New("tier down")
				}
				return `{"cpu":{"total":7.5},"mem":{"percent":50,"used":2048,"total":4096},"load":{"min1":0.7,"min5":0.8,"min15":0.9}}`, nil
			},
			wantSource: SourceSSHLocalhostCurl,
			check: func(t *testing.T, got *MetricPayload) {
				if got.CPU.Total != 7.5 || got.Mem.Percent != 50 || got.Load.Min1 != 0.7 {
					t.Errorf("unexpected payload: %+v", got)
				}
			},
		},
		{
			name: "tier 3 glances cli",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "glances") {
					return "Glances 4.0\n{\"cpu\":{\"total\":3.5},\"mem\":{\"percent\":12.5},\"load\":{\"min1\":0.1}}\n", nil
				}
				return "", errors.New("tier down")
			},
			wantSource: SourceCLIStdoutJSON,
			check: func(t *testing.T, got *MetricPayload) {
				if got.CPU.Total != 3.5 || got.Mem.Percent != 12.5 || got.Load.Min1 != 0.1 {
					t.Errorf("unexpected payload: %+v", got)
				}
			},
		},
		{
			name: "tier 4 sysfs fallback",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "cat /proc") {
					return "0.5 0.4 0.3 1/100 42\nMemTotal: 1000 kB\nMemFree: 500 kB\ncpu  10 0 10 80 0 0 0 0\n", nil
				}
				if strings.Contains(cmd, "glances") {
					return "plain text", nil
				}
				return "", errors.New("tier down")
			},
			wantSource: SourcePCPFallback,
			check: func(t *testing.T, got *MetricPayload) {
				if got.Mem.Total != 1024000 || got.Mem.Percent != 50 {
					t.Errorf("mem = %+v", got.Mem)
				}
				if got.CPU.Total != 20 || got.Load.Min1 != 0.5 || got.Load.Min5 != 0.4 || got.Load.Min15 != 0.3 {
					t.Errorf("cpu/load = %+v/%+v", got.CPU, got.Load)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Collect(context.Background(), &fakeRunner{fn: tt.run}, CollectOptions{Route: "peer-fallback", Port: 61208, HTTPClient: failingHTTPClient()})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Source != tt.wantSource {
				t.Errorf("source = %q, want %q", got.Source, tt.wantSource)
			}
			tt.check(t, got)
		})
	}
}

func TestCollect_AllTiersExhausted(t *testing.T) {
	runner := &fakeRunner{fn: func(string) (string, error) {
		return "", errors.New("tier down")
	}}
	got, err := Collect(context.Background(), runner, CollectOptions{Route: "peer-x", HTTPClient: failingHTTPClient()})
	if got != nil {
		t.Errorf("payload = %+v, want nil", got)
	}
	if err == nil {
		t.Fatal("expected an error when every tier fails")
	}
	for _, want := range []string{
		"node peer-x",
		"Tier 1 HTTP failed",
		"Tier 2 SSH localhost curl failed",
		"Tier 3 Glances CLI failed",
		"Tier 4 sysfs fallback failed",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestCollect_TierErrorMessages(t *testing.T) {
	tests := []struct {
		name string
		run  func(cmd string) (string, error)
		want string
	}{
		{
			name: "tier 2 malformed json",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "curl") {
					return `{bad`, nil
				}
				return "", errors.New("tier down")
			},
			want: "Tier 2 SSH curl returned malformed JSON",
		},
		{
			name: "tier 2 non-json",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "curl") {
					return "ssh: connect to host", nil
				}
				return "", errors.New("tier down")
			},
			want: "Tier 2 SSH curl returned non-JSON output",
		},
		{
			name: "tier 3 malformed json",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "glances") {
					return "{bad}", nil
				}
				return "", errors.New("tier down")
			},
			want: "Tier 3 Glances CLI failed",
		},
		{
			name: "tier 3 non-json",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "glances") {
					return "plain text", nil
				}
				return "", errors.New("tier down")
			},
			want: "Tier 3 Glances CLI returned non-JSON output",
		},
		{
			name: "tier 4 insufficient data",
			run: func(cmd string) (string, error) {
				if strings.Contains(cmd, "glances") {
					return "plain text", nil
				}
				if strings.Contains(cmd, "curl") {
					return "", errors.New("tier down")
				}
				return "nothing useful", nil
			},
			want: "Tier 4 sysfs commands returned insufficient data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &fakeRunner{fn: tt.run}
			_, err := Collect(context.Background(), runner, CollectOptions{Route: "peer-err", Port: 61208, HTTPClient: failingHTTPClient()})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestToFloat(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want float64
	}{
		{"float64", float64(1.5), 1.5},
		{"float32", float32(2.5), 2.5},
		{"int", int(3), 3},
		{"int64", int64(4), 4},
		{"json number", json.Number("5.5"), 5.5},
		{"invalid json number", json.Number("bad"), 0},
		{"numeric string", " 6.25 ", 6.25},
		{"invalid string", "bad", 0},
		{"nil", nil, 0},
		{"bool", true, 0},
		{"unsupported uint", uint(7), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toFloat(tt.in); got != tt.want {
				t.Errorf("toFloat(%v) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseRestData_InputForms(t *testing.T) {
	tests := []struct {
		name      string
		in        any
		wantCPU   float64
		wantTotal float64
	}{
		{"json string", `{"cpu":{"total":2.5},"mem":{"total":1024}}`, 2.5, 1024},
		{"malformed string", `{"cpu":`, 0, 0},
		{"nil", nil, 0, 0},
		{"unsupported type", 42, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseRestData(tt.in)
			if got.Source != SourceHTTPRest {
				t.Errorf("source = %q, want %q", got.Source, SourceHTTPRest)
			}
			if got.CPU.Total != tt.wantCPU || got.Mem.Total != tt.wantTotal {
				t.Errorf("payload = %+v, want cpu=%v mem.total=%v", got, tt.wantCPU, tt.wantTotal)
			}
		})
	}
}

func TestParseCLIJSON_EdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"empty object", "{}", false},
		{"partial sections", `{"cpu":{"total":9}}`, false},
		{"only opening brace", "prefix {", true},
		{"only closing brace", "} suffix", true},
		{"reversed braces", "}{", true},
		{"invalid object", "{not json}", true},
		{"two objects", `{"cpu":{"total":1}} trailing {"x":2}`, true},
		{"no braces", "plain text", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseCLIJSON(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Source != SourceCLIStdoutJSON {
				t.Errorf("source = %q, want %q", got.Source, SourceCLIStdoutJSON)
			}
		})
	}
}

func TestParseSysfs_MemoryWithoutAvailable(t *testing.T) {
	got := ParseSysfs("MemTotal: 1000 kB\nMemFree: 200 kB\nBuffers: 100 kB\nCached: 300 kB\n")
	if got.Mem.Total != 1000*1024 {
		t.Errorf("mem.total = %v", got.Mem.Total)
	}
	if got.Mem.Used != 400*1024 {
		t.Errorf("mem.used = %v, want %v", got.Mem.Used, 400*1024)
	}
	if got.Mem.Percent != 40 {
		t.Errorf("mem.percent = %v, want 40", got.Mem.Percent)
	}
}

func TestParseSysfs_MissingMemTotal(t *testing.T) {
	got := ParseSysfs("MemFree: 200 kB\ncpu  1 1 1 1 1 1 1\n")
	if got.Mem.Total != 0 || got.Mem.Used != 0 || got.Mem.Percent != 0 {
		t.Errorf("mem = %+v, want zero when MemTotal is absent", got.Mem)
	}
	if got.CPU.Total != 71.4 {
		t.Errorf("cpu = %v, want 71.4", got.CPU.Total)
	}
}

func TestParseSysfs_SevenCPUFields(t *testing.T) {
	got := ParseSysfs("cpu  1 2 3 4 5 6 7\n")
	// total = 28 ticks, idle+iowait = 9, busy = 19 => 67.857% => 67.9
	if got.CPU.Total != 67.9 {
		t.Errorf("cpu = %v, want 67.9", got.CPU.Total)
	}
}

func TestParseSysfs_Garbage(t *testing.T) {
	got := ParseSysfs("not proc output")
	if got.Source != SourcePCPFallback {
		t.Errorf("source = %q, want %q", got.Source, SourcePCPFallback)
	}
	if got.CPU.Total != 0 || got.Mem.Total != 0 || got.Mem.Used != 0 || got.Load.Min1 != 0 {
		t.Errorf("garbage input must not fabricate metrics: %+v", got)
	}
}
