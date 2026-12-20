package metrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSource is a controllable Source: the first failures calls return err,
// later calls return samples.
type fakeSource struct {
	mu       sync.Mutex
	calls    int
	failures int
	err      error
	samples  []Sample
}

func (f *fakeSource) Snapshot(ctx context.Context) ([]Sample, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failures {
		return nil, f.err
	}
	return f.samples, nil
}

func (f *fakeSource) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// logSink captures Logf output from concurrent sampler goroutines.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSink) contains(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			return true
		}
	}
	return false
}

func (l *logSink) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprint(l.lines)
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func newTestSampler(store *Store, source Source) *Sampler {
	return &Sampler{
		Store:    store,
		Source:   source,
		Interval: 5 * time.Millisecond,
		Logf:     func(string, ...any) {},
	}
}

func TestSampleOnceRecords(t *testing.T) {
	store := openTestStore(t)
	ts := time.Unix(1_700_000_000, 0)
	source := &fakeSource{samples: []Sample{
		{HostID: "node-a", Metrics: map[string]float64{"a": 1, "b": 2, "nan": math.NaN()}},
		{HostID: "  ", Metrics: map[string]float64{"x": 1}},
		{HostID: "node-b"},
		{HostID: "node-c", Metrics: map[string]float64{"": 1}},
	}}
	sampler := &Sampler{Store: store, Source: source, Now: func() time.Time { return ts }}

	hosts, points, err := sampler.SampleOnce(context.Background())
	if err != nil {
		t.Fatalf("SampleOnce: %v", err)
	}
	if hosts != 1 || points != 2 {
		t.Fatalf("SampleOnce = (%d hosts, %d points), want (1, 2)", hosts, points)
	}

	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	want := []SummaryEntry{
		{Metric: "a", Last: 1, TS: ts.Unix()},
		{Metric: "b", Last: 2, TS: ts.Unix()},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("summary = %+v, want %+v", entries, want)
	}
}

func TestSampleOnceErrors(t *testing.T) {
	ctx := context.Background()
	source := &fakeSource{}

	if _, _, err := (&Sampler{Source: source}).SampleOnce(ctx); err == nil {
		t.Fatal("SampleOnce without a store = nil error")
	}
	if _, _, err := (&Sampler{Store: openTestStore(t)}).SampleOnce(ctx); err == nil {
		t.Fatal("SampleOnce without a source = nil error")
	}

	boom := errors.New("boom")
	if _, _, err := (&Sampler{Store: openTestStore(t), Source: &fakeSource{failures: 1, err: boom}}).SampleOnce(ctx); !errors.Is(err, boom) {
		t.Fatalf("SampleOnce source error = %v, want %v", err, boom)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := (&Sampler{Store: openTestStore(t), Source: source}).SampleOnce(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("SampleOnce cancelled = %v, want context.Canceled", err)
	}

	closed := openTestStore(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	closedSource := &fakeSource{samples: []Sample{{HostID: "node-a", Metrics: map[string]float64{"m": 1}}}}
	if _, _, err := (&Sampler{Store: closed, Source: closedSource}).SampleOnce(ctx); err == nil {
		t.Fatal("SampleOnce on a closed store = nil error")
	}
}

func TestRunRecordsAndStopsOnCancel(t *testing.T) {
	store := openTestStore(t)
	source := &fakeSource{samples: []Sample{{HostID: "node-a", Metrics: map[string]float64{"m": 1}}}}
	sampler := newTestSampler(store, source)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampler.Run(ctx)
	}()

	waitFor(t, 2*time.Second, func() bool { return source.callCount() >= 2 }, "the sampler to run twice")
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after the context was cancelled")
	}

	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(entries) != 1 || entries[0].Metric != "m" {
		t.Fatalf("summary = %+v, want one m sample", entries)
	}
}

func TestRunContinuesAfterSourceError(t *testing.T) {
	store := openTestStore(t)
	sink := &logSink{}
	boom := errors.New("boom")
	source := &fakeSource{
		failures: 2,
		err:      boom,
		samples:  []Sample{{HostID: "node-a", Metrics: map[string]float64{"m": 1}}},
	}
	sampler := newTestSampler(store, source)
	sampler.Logf = sink.logf

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampler.Run(ctx)
	}()

	waitFor(t, 2*time.Second, func() bool {
		entries, err := store.Summary(context.Background(), "node-a")
		return err == nil && len(entries) > 0
	}, "a sample after the source errors")
	cancel()
	<-done

	if !sink.contains("boom") {
		t.Fatalf("source error was not logged: %v", sink.all())
	}
}

func TestRunPrunesOnStart(t *testing.T) {
	store := openTestStore(t)
	now := time.Now()
	mustRecord(t, store, "node-a", now.Add(-2*time.Hour), map[string]float64{"old.metric": 1})

	source := &fakeSource{samples: []Sample{{HostID: "node-a", Metrics: map[string]float64{"new.metric": 2}}}}
	sampler := &Sampler{
		Store:     store,
		Source:    source,
		Interval:  time.Hour, // only the immediate sample runs in this test
		Retention: time.Hour,
		Now:       func() time.Time { return now },
		Logf:      func(string, ...any) {},
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampler.Run(ctx)
	}()

	waitFor(t, 2*time.Second, func() bool {
		entries, err := store.Summary(context.Background(), "node-a")
		return err == nil && len(entries) == 1 && entries[0].Metric == "new.metric"
	}, "the old sample to be pruned and the new one recorded")
	cancel()
	<-done
}

func TestPruneDueOnlyAfterAnHour(t *testing.T) {
	store := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	sampler := &Sampler{
		Store:     store,
		Source:    &fakeSource{},
		Retention: time.Hour,
		Now:       func() time.Time { return now },
		Logf:      func(string, ...any) {},
	}
	mustRecord(t, store, "node-a", now.Add(-90*time.Minute), map[string]float64{"m": 1})

	lastPrune := now
	sampler.pruneDue(context.Background(), &lastPrune)
	if entries, _ := store.Summary(context.Background(), "node-a"); len(entries) != 1 {
		t.Fatalf("pruned before an hour elapsed: %+v", entries)
	}

	now = now.Add(2 * time.Hour)
	sampler.pruneDue(context.Background(), &lastPrune)
	if entries, _ := store.Summary(context.Background(), "node-a"); len(entries) != 0 {
		t.Fatalf("hourly prune did not delete the old sample: %+v", entries)
	}
	if !lastPrune.Equal(now) {
		t.Fatalf("lastPrune = %v, want %v", lastPrune, now)
	}
}

func TestRunReturnsImmediatelyOnCancelledContext(t *testing.T) {
	store := openTestStore(t)
	source := &fakeSource{samples: []Sample{{HostID: "node-a", Metrics: map[string]float64{"m": 1}}}}
	sampler := newTestSampler(store, source)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sampler.Run(ctx)

	if calls := source.callCount(); calls != 0 {
		t.Fatalf("Run sampled %d times with an already-cancelled context", calls)
	}
}

func TestRunWithoutDependenciesDoesNotPanic(t *testing.T) {
	(&Sampler{}).Run(context.Background())
	var nilSampler *Sampler
	nilSampler.Run(context.Background())
}

func TestParseInterval(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr string
	}{
		{name: "empty is the default", raw: "", want: DefaultInterval},
		{name: "whitespace is the default", raw: "  ", want: DefaultInterval},
		{name: "not a duration", raw: "abc", wantErr: `metrics interval: parse "abc"`},
		{name: "below the minimum", raw: "5s", wantErr: "metrics interval: 5s is outside [10s, 24h]"},
		{name: "above the maximum", raw: "9000h", wantErr: "metrics interval: 9000h is outside [10s, 24h]"},
		{name: "valid", raw: "30m", want: 30 * time.Minute},
		{name: "valid with surrounding space", raw: " 30m ", want: 30 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseInterval(tt.raw)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseInterval(%q) error = %v, want one containing %q", tt.raw, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseInterval(%q): %v", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("ParseInterval(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestParseRetention(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr string
	}{
		{name: "empty is the default", raw: "", want: DefaultRetention},
		{name: "whitespace is the default", raw: "  ", want: DefaultRetention},
		{name: "not a duration", raw: "abc", wantErr: `metrics retention: parse "abc"`},
		{name: "below the minimum", raw: "30m", wantErr: "metrics retention: 30m is outside [1h, 8760h]"},
		{name: "above the maximum", raw: "9000h", wantErr: "metrics retention: 9000h is outside [1h, 8760h]"},
		{name: "valid", raw: "30h", want: 30 * time.Hour},
		{name: "valid with surrounding space", raw: " 30h ", want: 30 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRetention(tt.raw)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseRetention(%q) error = %v, want one containing %q", tt.raw, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRetention(%q): %v", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("ParseRetention(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestRunKeepsSamplesWithinCustomRetention(t *testing.T) {
	store := openTestStore(t)
	now := time.Now()
	// 90 minutes old is inside the 2h retention, so the start prune must keep
	// it. 3 hours old is outside it, so the same prune must drop it - that half
	// fails if the custom retention is ignored in favour of the 7d default.
	mustRecord(t, store, "node-a", now.Add(-90*time.Minute), map[string]float64{"kept.metric": 1})
	mustRecord(t, store, "node-a", now.Add(-3*time.Hour), map[string]float64{"dropped.metric": 2})

	sampler := &Sampler{
		Store:     store,
		Source:    &fakeSource{},
		Interval:  time.Hour, // only the start prune matters in this test
		Retention: 2 * time.Hour,
		Now:       func() time.Time { return now },
		Logf:      func(string, ...any) {},
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampler.Run(ctx)
	}()

	waitFor(t, 2*time.Second, func() bool {
		entries, err := store.Summary(context.Background(), "node-a")
		return err == nil && len(entries) == 1 && entries[0].Metric == "kept.metric"
	}, "the 90 minute sample to survive the start prune")
	cancel()
	<-done
}
