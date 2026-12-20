package metrics

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	// DefaultInterval is the sampling cadence when Sampler.Interval is unset.
	DefaultInterval = 60 * time.Second
	// DefaultRetention is how long samples are kept when Sampler.Retention is
	// unset.
	DefaultRetention = 7 * 24 * time.Hour
	// pruneEvery is how often Run prunes while it is sampling.
	pruneEvery = time.Hour
)

// Accepted bounds for the ATC_METRICS_INTERVAL and ATC_METRICS_RETENTION
// settings. They are exact: a value below the minimum or above the maximum is
// rejected rather than clamped.
const (
	MinInterval  = 10 * time.Second
	MaxInterval  = 24 * time.Hour
	MinRetention = time.Hour
	MaxRetention = 365 * 24 * time.Hour
)

// ParseInterval parses ATC_METRICS_INTERVAL. Empty means DefaultInterval.
func ParseInterval(raw string) (time.Duration, error) {
	return parseBoundedDuration("metrics interval", raw, DefaultInterval, MinInterval, MaxInterval)
}

// ParseRetention parses ATC_METRICS_RETENTION. Empty means DefaultRetention.
func ParseRetention(raw string) (time.Duration, error) {
	return parseBoundedDuration("metrics retention", raw, DefaultRetention, MinRetention, MaxRetention)
}

// parseBoundedDuration is the single implementation behind both settings
// parsers, so their trimming, default, error wording and bounds can not drift.
func parseBoundedDuration(name, raw string, def, low, high time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: parse %q: %w", name, raw, err)
	}
	if d < low || d > high {
		return 0, fmt.Errorf("%s: %s is outside [%s, %s]", name, shortDuration(d), shortDuration(low), shortDuration(high))
	}
	return d, nil
}

// shortDuration renders d without Go's zero minute/second tail, so a bound
// reads as "24h" instead of "24h0m0s".
func shortDuration(d time.Duration) string {
	s := d.String()
	if d > 0 && d%time.Minute == 0 {
		s = strings.TrimSuffix(s, "0s")
	}
	if d > 0 && d%time.Hour == 0 {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// Sample is one host's metric values at one point in time.
type Sample struct {
	HostID  string
	Metrics map[string]float64
}

// Source produces the samples a Sampler records. Implementations must not
// probe hosts on their own beyond what the daemon already does; the telemetry
// source only reads the host cache.
type Source interface {
	Snapshot(ctx context.Context) ([]Sample, error)
}

// Sampler periodically records Source snapshots into Store and prunes old
// samples. Zero-valued fields fall back to defaults, so the daemon can run
// with `&Sampler{Store: store, Source: source}`.
type Sampler struct {
	Store     *Store
	Source    Source
	Interval  time.Duration
	Retention time.Duration
	Now       func() time.Time
	Logf      func(string, ...any)
}

func (s *Sampler) interval() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	return DefaultInterval
}

func (s *Sampler) retention() time.Duration {
	if s.Retention > 0 {
		return s.Retention
	}
	return DefaultRetention
}

func (s *Sampler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sampler) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// SampleOnce takes one snapshot and records it. It returns the number of hosts
// recorded and the number of finite metric points written. A source error is
// returned to the caller; Run logs it and keeps going.
func (s *Sampler) SampleOnce(ctx context.Context) (hosts, points int, err error) {
	if s == nil || s.Store == nil {
		return 0, 0, errors.New("metrics: sampler store is required")
	}
	if s.Source == nil {
		return 0, 0, errors.New("metrics: sampler source is required")
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}

	samples, err := s.Source.Snapshot(ctx)
	if err != nil {
		return 0, 0, err
	}

	ts := s.now()
	for _, sample := range samples {
		if err := ctx.Err(); err != nil {
			return hosts, points, err
		}
		if strings.TrimSpace(sample.HostID) == "" || len(sample.Metrics) == 0 {
			continue
		}
		n := countFinite(sample.Metrics)
		if n == 0 {
			continue
		}
		if err := s.Store.Record(ctx, sample.HostID, ts, sample.Metrics); err != nil {
			return hosts, points, fmt.Errorf("metrics: record host %s: %w", sample.HostID, err)
		}
		hosts++
		points += n
	}
	return hosts, points, nil
}

// countFinite mirrors Store.Record's filtering so the reported point count is
// the number of values that were actually written.
func countFinite(samples map[string]float64) int {
	n := 0
	for name, value := range samples {
		if strings.TrimSpace(name) != "" && finite(value) {
			n++
		}
	}
	return n
}

// Run samples immediately and then every Interval until ctx is cancelled. It
// prunes once at start and then hourly. Source and store errors are logged and
// never stop the loop, so a broken host can not crash the daemon.
func (s *Sampler) Run(ctx context.Context) {
	if s == nil {
		log.Printf("metrics sampler: sampler is nil")
		return
	}
	if s.Store == nil || s.Source == nil {
		s.logf("metrics sampler: store and source are required")
		return
	}
	if err := ctx.Err(); err != nil {
		return
	}

	s.prune(ctx)
	lastPrune := s.now()

	ticker := time.NewTicker(s.interval())
	defer ticker.Stop()

	s.sampleOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sampleOnce(ctx)
			s.pruneDue(ctx, &lastPrune)
		}
	}
}

// pruneDue prunes once an hour has elapsed on the sampler clock.
func (s *Sampler) pruneDue(ctx context.Context, lastPrune *time.Time) {
	now := s.now()
	if now.Sub(*lastPrune) < pruneEvery {
		return
	}
	s.prune(ctx)
	*lastPrune = now
}

// sampleOnce is SampleOnce with its errors logged instead of returned.
func (s *Sampler) sampleOnce(ctx context.Context) {
	if _, _, err := s.SampleOnce(ctx); err != nil {
		// A cancelled context is the normal shutdown path, not a failure.
		if ctx.Err() == nil {
			s.logf("metrics sampler: %v", err)
		}
	}
}

// prune drops samples older than the retention window. Prune errors are logged
// and otherwise ignored: history must never take the daemon down.
func (s *Sampler) prune(ctx context.Context) {
	cutoff := s.now().Add(-s.retention())
	n, err := s.Store.Prune(ctx, cutoff)
	if err != nil {
		if ctx.Err() == nil {
			s.logf("metrics sampler: prune: %v", err)
		}
		return
	}
	if n > 0 {
		s.logf("metrics sampler: pruned %d sample(s) older than %s", n, cutoff.UTC().Format(time.RFC3339))
	}
}
