package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"air-traffic-control/backend/pkg/hostcache"
)

// metricSpec is one sampled telemetry field: the key in the cached telemetry
// blob, the metric name written to the time series, and the measurement unit.
type metricSpec struct {
	Key    string
	Metric string
	Unit   string
}

// telemetryMetricSpecs is the allowlist of numeric telemetry fields. The key
// names and units come from the writer, backend-go/pkg/readonlyapi/telemetry.go
// (baseTelemetry and collectLiveTelemetry). Anything not listed here - strings
// such as cpuModel, the sparkline array, unknown/future keys - is ignored.
var telemetryMetricSpecs = []metricSpec{
	{Key: "cpuUsage", Metric: "cpu.usage", Unit: "percent"},
	{Key: "vCpus", Metric: "cpu.vcpus", Unit: "count"},
	{Key: "memoryUsedGiB", Metric: "memory.used_gib", Unit: "GiB"},
	{Key: "memoryTotalGiB", Metric: "memory.total_gib", Unit: "GiB"},
	{Key: "buffCacheGiB", Metric: "memory.buff_cache_gib", Unit: "GiB"},
	{Key: "arcCacheGiB", Metric: "zfs.arc_cache_gib", Unit: "GiB"},
	{Key: "zfsTankUsedTb", Metric: "zfs.tank_used_tb", Unit: "TB"},
	{Key: "zfsTankTotalTb", Metric: "zfs.tank_total_tb", Unit: "TB"},
	{Key: "loadAvg1m", Metric: "load.avg_1m", Unit: "load average"},
	{Key: "loadAvg5m", Metric: "load.avg_5m", Unit: "load average"},
	{Key: "loadAvg15m", Metric: "load.avg_15m", Unit: "load average"},
	{Key: "ioDelayPercent", Metric: "io.delay_percent", Unit: "percent"},
	{Key: "cpuTempC", Metric: "cpu.temp_c", Unit: "celsius"},
	{Key: "fanSpeedRpm", Metric: "fan.speed_rpm", Unit: "RPM"},
	{Key: "packageWatts", Metric: "power.package_watts", Unit: "W"},
}

// telemetryByKey indexes the allowlist by blob key.
var telemetryByKey = func() map[string]metricSpec {
	index := make(map[string]metricSpec, len(telemetryMetricSpecs))
	for _, spec := range telemetryMetricSpecs {
		index[spec.Key] = spec
	}
	return index
}()

// TelemetrySource turns the cached per-host telemetry blob into samples. It
// reads only hosts-cache.sqlite: no probing, no SSH, no shell command.
type TelemetrySource struct {
	Store *hostcache.Store
}

// Snapshot returns one Sample per host that has a decodable cached telemetry
// blob with at least one allowlisted finite metric, in host order. A host
// without telemetry or with a malformed blob is skipped; only a store failure
// aborts the snapshot.
func (s TelemetrySource) Snapshot(ctx context.Context) ([]Sample, error) {
	if s.Store == nil {
		return nil, errors.New("metrics: telemetry source store is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hosts, err := s.Store.GetAllHosts()
	if err != nil {
		return nil, fmt.Errorf("metrics: list hosts: %w", err)
	}

	out := make([]Sample, 0, len(hosts))
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry, ok, err := s.Store.GetHostTelemetry(host.ID)
		if err != nil {
			return nil, fmt.Errorf("metrics: read telemetry for %s: %w", host.ID, err)
		}
		if !ok {
			continue
		}
		values := decodeTelemetry(entry.TelemetryJSON)
		if len(values) == 0 {
			continue
		}
		out = append(out, Sample{HostID: host.ID, Metrics: values})
	}
	return out, nil
}

// decodeTelemetry parses a telemetry blob tolerantly: numbers are read as
// json.Number (or float64 if a caller pre-decoded them), everything else is
// ignored. It returns nil for an empty, non-object or malformed blob so one bad
// host never fails a snapshot.
func decodeTelemetry(raw json.RawMessage) map[string]float64 {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var blob map[string]any
	if err := dec.Decode(&blob); err != nil {
		return nil
	}

	out := make(map[string]float64, len(telemetryMetricSpecs))
	for key, spec := range telemetryByKey {
		value, ok := blob[key]
		if !ok {
			continue
		}
		number, ok := numericValue(value)
		if !ok {
			continue
		}
		out[spec.Metric] = number
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// numericValue accepts only a finite JSON number: a float64 or a json.Number.
// Numeric strings, booleans, null and non-finite values are rejected.
func numericValue(value any) (float64, bool) {
	switch n := value.(type) {
	case float64:
		if !finite(n) {
			return 0, false
		}
		return n, true
	case json.Number:
		f, err := n.Float64()
		if err != nil || !finite(f) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}
