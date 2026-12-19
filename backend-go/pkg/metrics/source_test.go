package metrics

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

func openTestHostcache(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open hostcache: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedHost(t *testing.T, store *hostcache.Store, id string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{ID: id, Name: id}); err != nil {
		t.Fatalf("seed host %s: %v", id, err)
	}
}

func seedTelemetry(t *testing.T, store *hostcache.Store, id, blob string) {
	t.Helper()
	if err := store.UpsertHostTelemetry(id, json.RawMessage(blob)); err != nil {
		t.Fatalf("seed telemetry %s: %v", id, err)
	}
}

func TestTelemetrySourceSnapshot(t *testing.T) {
	cache := openTestHostcache(t)

	seedHost(t, cache, "node-a")
	seedTelemetry(t, cache, "node-a", `{
		"cpuUsage": 12.5,
		"vCpus": 8,
		"memoryUsedGiB": 3.25,
		"memoryTotalGiB": 16,
		"buffCacheGiB": 2,
		"arcCacheGiB": 1.5,
		"zfsTankUsedTb": 4.5,
		"zfsTankTotalTb": 10,
		"loadAvg1m": 0.5,
		"loadAvg5m": 0.4,
		"loadAvg15m": 0.3,
		"ioDelayPercent": 1.25,
		"cpuTempC": 45,
		"fanSpeedRpm": 1200,
		"packageWatts": 65.5,
		"cpuModel": "AMD Ryzen",
		"metricsSource": "glances",
		"sparkline": [1, 2, 3],
		"unknownFutureKey": 123
	}`)

	// A malformed blob is skipped for that host only.
	seedHost(t, cache, "node-b")
	seedTelemetry(t, cache, "node-b", `{not json`)

	// No cached telemetry at all.
	seedHost(t, cache, "node-c")

	// Wrong-typed and out-of-range values are ignored, valid ones kept.
	seedHost(t, cache, "node-d")
	seedTelemetry(t, cache, "node-d", `{
		"loadAvg1m": 0.75,
		"cpuUsage": "12",
		"fanSpeedRpm": null,
		"packageWatts": 1e999,
		"memoryUsedGiB": true,
		"zfsTankUsedTb": [1]
	}`)

	// A blob with only non-numeric fields is skipped too.
	seedHost(t, cache, "node-e")
	seedTelemetry(t, cache, "node-e", `{"cpuModel":"Intel","sparkline":[]}`)

	samples, err := TelemetrySource{Store: cache}.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	want := []Sample{
		{HostID: "node-a", Metrics: map[string]float64{
			"cpu.usage":             12.5,
			"cpu.vcpus":             8,
			"memory.used_gib":       3.25,
			"memory.total_gib":      16,
			"memory.buff_cache_gib": 2,
			"zfs.arc_cache_gib":     1.5,
			"zfs.tank_used_tb":      4.5,
			"zfs.tank_total_tb":     10,
			"load.avg_1m":           0.5,
			"load.avg_5m":           0.4,
			"load.avg_15m":          0.3,
			"io.delay_percent":      1.25,
			"cpu.temp_c":            45,
			"fan.speed_rpm":         1200,
			"power.package_watts":   65.5,
		}},
		{HostID: "node-d", Metrics: map[string]float64{"load.avg_1m": 0.75}},
	}
	if !reflect.DeepEqual(samples, want) {
		t.Fatalf("samples = %#v, want %#v", samples, want)
	}
}

func TestTelemetrySourceEmptyCache(t *testing.T) {
	cache := openTestHostcache(t)
	samples, err := TelemetrySource{Store: cache}.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if samples == nil || len(samples) != 0 {
		t.Fatalf("samples = %#v, want a non-nil empty slice", samples)
	}
}

func TestTelemetrySourceErrors(t *testing.T) {
	if _, err := (TelemetrySource{}).Snapshot(context.Background()); err == nil {
		t.Fatal("Snapshot without a store = nil error")
	}

	cache := openTestHostcache(t)
	seedHost(t, cache, "node-a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (TelemetrySource{Store: cache}).Snapshot(ctx); err == nil {
		t.Fatal("Snapshot with a cancelled context = nil error")
	}

	if err := cache.Close(); err != nil {
		t.Fatalf("close hostcache: %v", err)
	}
	if _, err := (TelemetrySource{Store: cache}).Snapshot(context.Background()); err == nil {
		t.Fatal("Snapshot on a closed hostcache = nil error")
	}
}

func TestDecodeTelemetry(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want map[string]float64
	}{
		{name: "empty", raw: ""},
		{name: "whitespace", raw: "  "},
		{name: "null", raw: "null"},
		{name: "array", raw: "[1,2]"},
		{name: "malformed", raw: `{"cpuUsage":`},
		{name: "only non-numeric", raw: `{"cpuModel":"x","sparkline":[1],"metricsSource":"kernel"}`},
		{name: "numeric", raw: `{"cpuUsage": 1.5, "loadAvg1m": 2}`, want: map[string]float64{"cpu.usage": 1.5, "load.avg_1m": 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeTelemetry(json.RawMessage(tc.raw))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decodeTelemetry(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNumericValue(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want float64
		ok   bool
	}{
		{name: "float", in: 1.5, want: 1.5, ok: true},
		{name: "number", in: json.Number("2.5"), want: 2.5, ok: true},
		{name: "nan", in: math.NaN()},
		{name: "inf", in: math.Inf(1)},
		{name: "bad number", in: json.Number("nope")},
		{name: "overflowing number", in: json.Number("1e999")},
		{name: "string", in: "1.5"},
		{name: "bool", in: true},
		{name: "nil", in: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := numericValue(tc.in)
			if ok != tc.ok || (ok && got != tc.want) {
				t.Fatalf("numericValue(%v) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestTelemetrySpecsAreUnique(t *testing.T) {
	keys := map[string]bool{}
	names := map[string]bool{}
	for _, spec := range telemetryMetricSpecs {
		if keys[spec.Key] {
			t.Fatalf("duplicate telemetry key %q", spec.Key)
		}
		if names[spec.Metric] {
			t.Fatalf("duplicate metric name %q", spec.Metric)
		}
		keys[spec.Key] = true
		names[spec.Metric] = true
		if spec.Unit == "" {
			t.Fatalf("metric %q has no unit", spec.Metric)
		}
	}
}
