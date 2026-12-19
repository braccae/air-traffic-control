package metrics

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "metrics.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func mustRecord(t *testing.T, store *Store, host string, ts time.Time, samples map[string]float64) {
	t.Helper()
	if err := store.Record(context.Background(), host, ts, samples); err != nil {
		t.Fatalf("Record(%s, %s): %v", host, ts, err)
	}
}

// seedBuckets inserts n consecutive minute-aligned samples through one raw
// transaction, which keeps the limit/cap tests fast.
func seedBuckets(t *testing.T, store *Store, host, metric string, start time.Time, n int) {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO metric_samples (host_id, metric, ts, value) VALUES (?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare seed: %v", err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 0; i < n; i++ {
		if _, err := stmt.Exec(host, metric, start.Unix()+int64(i)*60, float64(i)); err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
}

func TestOpenIsIdempotentOnExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	mustRecord(t, first, "node-a", time.Unix(1_700_000_000, 0), map[string]float64{"cpu.usage": 12.5})
	if err := first.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}

	second, err := Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer func() { _ = second.Close() }()

	entries, err := second.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary after reopen: %v", err)
	}
	if len(entries) != 1 || entries[0].Metric != "cpu.usage" || entries[0].Last != 12.5 {
		t.Fatalf("reopened store lost data: %+v", entries)
	}
}

func TestOpenValidation(t *testing.T) {
	if _, err := Open("   "); err == nil {
		t.Fatal("Open with a blank path = nil error, want an error")
	}

	// A path below a regular file can not be created as a directory.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := Open(filepath.Join(file, "metrics.sqlite")); err == nil {
		t.Fatal("Open below a regular file = nil error, want an error")
	}
}

func TestOpenMemory(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	defer func() { _ = store.Close() }()

	mustRecord(t, store, "node-a", time.Unix(1_700_000_000, 0), map[string]float64{"load.avg_1m": 0.5})
	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(entries) != 1 || entries[0].Last != 0.5 {
		t.Fatalf("in-memory summary = %+v", entries)
	}
}

func TestRecordFiltersNonFiniteAndEmpty(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	ts := time.Unix(1_700_000_000, 0)

	if err := store.Record(ctx, "node-a", ts, map[string]float64{
		"nan": math.NaN(),
		"inf": math.Inf(1),
		"neg": math.Inf(-1),
		"":    1,
		"ok":  2,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	entries, err := store.Summary(ctx, "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	want := []SummaryEntry{{Metric: "ok", Last: 2, TS: ts.Unix()}}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("summary = %+v, want %+v", entries, want)
	}

	// Empty host and empty samples are no-ops, not errors.
	if err := store.Record(ctx, "  ", ts, map[string]float64{"x": 1}); err != nil {
		t.Fatalf("Record with empty host: %v", err)
	}
	if err := store.Record(ctx, "node-a", ts, nil); err != nil {
		t.Fatalf("Record with nil samples: %v", err)
	}
}

func TestRecordUpsertsDuplicate(t *testing.T) {
	store := openTestStore(t)
	ts := time.Unix(1_700_000_000, 0)
	mustRecord(t, store, "node-a", ts, map[string]float64{"m": 1})
	mustRecord(t, store, "node-a", ts, map[string]float64{"m": 9})

	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(entries) != 1 || entries[0].Last != 9 {
		t.Fatalf("duplicate did not upsert: %+v", entries)
	}

	buckets, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m",
		From: ts.Add(-time.Minute), To: ts.Add(time.Minute), Step: time.Minute,
	})
	if err != nil {
		t.Fatalf("QueryBuckets: %v", err)
	}
	if len(buckets) != 1 || buckets[0].Count != 1 {
		t.Fatalf("duplicate left extra rows: %+v", buckets)
	}
}

func TestQueryBucketsAggregates(t *testing.T) {
	store := openTestStore(t)
	// Aligned to a minute boundary so the epoch-aligned buckets start at base.
	base := time.Unix(1_700_000_040, 0)
	for offset, value := range map[int]float64{0: 10, 10: 20, 20: 30, 30: 40, 70: 50} {
		mustRecord(t, store, "node-a", base.Add(time.Duration(offset)*time.Second), map[string]float64{"cpu.usage": value})
	}
	// A different host and metric must not leak into the series.
	mustRecord(t, store, "node-b", base, map[string]float64{"cpu.usage": 999})
	mustRecord(t, store, "node-a", base, map[string]float64{"other": 999})

	buckets, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "cpu.usage",
		From: base, To: base.Add(2 * time.Minute), Step: time.Minute,
	})
	if err != nil {
		t.Fatalf("QueryBuckets: %v", err)
	}
	want := []Bucket{
		{TS: base.Unix(), Avg: 25, Min: 10, Max: 40, Count: 4},
		{TS: base.Unix() + 60, Avg: 50, Min: 50, Max: 50, Count: 1},
	}
	if !reflect.DeepEqual(buckets, want) {
		t.Fatalf("buckets = %+v, want %+v", buckets, want)
	}
}

func TestQueryBucketsBoundaries(t *testing.T) {
	store := openTestStore(t)
	base := time.Unix(1_700_000_040, 0)
	mustRecord(t, store, "node-a", base.Add(-time.Second), map[string]float64{"m": 1})
	mustRecord(t, store, "node-a", base, map[string]float64{"m": 2})
	mustRecord(t, store, "node-a", base.Add(59*time.Second), map[string]float64{"m": 3})
	mustRecord(t, store, "node-a", base.Add(60*time.Second), map[string]float64{"m": 4})

	buckets, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m",
		From: base, To: base.Add(60 * time.Second), Step: time.Minute,
	})
	if err != nil {
		t.Fatalf("QueryBuckets: %v", err)
	}
	// [from, to): the sample before from and the one exactly at to are out.
	want := []Bucket{{TS: base.Unix(), Avg: 2.5, Min: 2, Max: 3, Count: 2}}
	if !reflect.DeepEqual(buckets, want) {
		t.Fatalf("buckets = %+v, want %+v", buckets, want)
	}
}

func TestQueryBucketsEmptyResultIsNonNil(t *testing.T) {
	store := openTestStore(t)
	buckets, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "nope",
		From: time.Unix(0, 0), To: time.Unix(3600, 0), Step: time.Minute,
	})
	if err != nil {
		t.Fatalf("QueryBuckets: %v", err)
	}
	if buckets == nil || len(buckets) != 0 {
		t.Fatalf("buckets = %#v, want a non-nil empty slice", buckets)
	}

	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if entries == nil || len(entries) != 0 {
		t.Fatalf("summary = %#v, want a non-nil empty slice", entries)
	}
}

func TestQueryBucketsLimitDefaultAndCap(t *testing.T) {
	store := openTestStore(t)
	base := time.Unix(1_700_000_040, 0)
	seedBuckets(t, store, "node-a", "m", base, MaxLimit+1)

	// A zero limit means the default.
	buckets, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m", From: base, To: base.Add(time.Duration(MaxLimit+1) * time.Minute), Step: time.Minute,
	})
	if err != nil {
		t.Fatalf("QueryBuckets default: %v", err)
	}
	if len(buckets) != DefaultLimit {
		t.Fatalf("default limit returned %d buckets, want %d", len(buckets), DefaultLimit)
	}

	// An oversized limit is capped at MaxLimit.
	buckets, err = store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m", From: base, To: base.Add(time.Duration(MaxLimit+1) * time.Minute), Step: time.Minute,
		Limit: 100000,
	})
	if err != nil {
		t.Fatalf("QueryBuckets capped: %v", err)
	}
	if len(buckets) != MaxLimit {
		t.Fatalf("capped limit returned %d buckets, want %d", len(buckets), MaxLimit)
	}

	// Explicit small limit.
	buckets, err = store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m", From: base, To: base.Add(time.Hour), Step: time.Minute, Limit: 3,
	})
	if err != nil {
		t.Fatalf("QueryBuckets small: %v", err)
	}
	if len(buckets) != 3 {
		t.Fatalf("limit 3 returned %d buckets", len(buckets))
	}
	for i := 1; i < len(buckets); i++ {
		if buckets[i].TS <= buckets[i-1].TS {
			t.Fatalf("buckets are not ascending: %+v", buckets)
		}
	}
}

func TestQueryBucketsStepFloor(t *testing.T) {
	store := openTestStore(t)
	ts := time.Unix(1_700_000_000, 0)
	mustRecord(t, store, "node-a", ts, map[string]float64{"m": 1})
	mustRecord(t, store, "node-a", ts.Add(time.Second), map[string]float64{"m": 2})

	// A sub-second step is meaningless on a seconds store: it floors to one
	// second, so each of the two samples gets its own bucket.
	buckets, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m", From: ts.Add(-time.Second), To: ts.Add(time.Minute), Step: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("QueryBuckets: %v", err)
	}
	want := []Bucket{
		{TS: ts.Unix(), Avg: 1, Min: 1, Max: 1, Count: 1},
		{TS: ts.Unix() + 1, Avg: 2, Min: 2, Max: 2, Count: 1},
	}
	if !reflect.DeepEqual(buckets, want) {
		t.Fatalf("buckets = %+v, want %+v", buckets, want)
	}
}

func TestQueryValidation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.QueryBuckets(ctx, BucketQuery{Metric: "m"}); err == nil {
		t.Fatal("QueryBuckets without a host = nil error")
	}
	if _, err := store.QueryBuckets(ctx, BucketQuery{HostID: "node-a"}); err == nil {
		t.Fatal("QueryBuckets without a metric = nil error")
	}
	if _, err := store.Summary(ctx, " "); err == nil {
		t.Fatal("Summary without a host = nil error")
	}
}

func TestSummaryNewestPerMetricSorted(t *testing.T) {
	store := openTestStore(t)
	base := time.Unix(1_700_000_000, 0)
	mustRecord(t, store, "node-a", base, map[string]float64{"b": 1, "a": 10, "c": 100})
	mustRecord(t, store, "node-a", base.Add(time.Minute), map[string]float64{"b": 2, "a": 20})
	mustRecord(t, store, "node-other", base.Add(2*time.Minute), map[string]float64{"a": 999})

	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	want := []SummaryEntry{
		{Metric: "a", Last: 20, TS: base.Add(time.Minute).Unix()},
		{Metric: "b", Last: 2, TS: base.Add(time.Minute).Unix()},
		{Metric: "c", Last: 100, TS: base.Unix()},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("summary = %+v, want %+v", entries, want)
	}
}

func TestPrune(t *testing.T) {
	store := openTestStore(t)
	base := time.Unix(1_700_000_000, 0)
	mustRecord(t, store, "node-a", base, map[string]float64{"old": 1})
	mustRecord(t, store, "node-a", base.Add(100*time.Second), map[string]float64{"new": 2})

	n, err := store.Prune(context.Background(), base.Add(50*time.Second))
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if n != 1 {
		t.Fatalf("Prune deleted %d rows, want 1", n)
	}
	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(entries) != 1 || entries[0].Metric != "new" {
		t.Fatalf("summary after prune = %+v", entries)
	}

	// Nothing left to prune.
	if n, err := store.Prune(context.Background(), base.Add(50*time.Second)); err != nil || n != 0 {
		t.Fatalf("second Prune = (%d, %v), want (0, nil)", n, err)
	}
}

func TestClosedStoreReturnsErrors(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "metrics.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Close is idempotent.
	if err := store.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	ctx := context.Background()
	ts := time.Unix(1_700_000_000, 0)
	if err := store.Record(ctx, "node-a", ts, map[string]float64{"m": 1}); err == nil {
		t.Fatal("Record on a closed store = nil error")
	}
	if _, err := store.QueryBuckets(ctx, BucketQuery{HostID: "node-a", Metric: "m"}); err == nil {
		t.Fatal("QueryBuckets on a closed store = nil error")
	}
	if _, err := store.Summary(ctx, "node-a"); err == nil {
		t.Fatal("Summary on a closed store = nil error")
	}
	if _, err := store.Prune(ctx, ts); err == nil {
		t.Fatal("Prune on a closed store = nil error")
	}
}

func TestNilStoreReturnsErrors(t *testing.T) {
	var store *Store
	if err := store.Close(); err != nil {
		t.Fatalf("nil Close = %v, want nil", err)
	}
	if got := store.Path(); got != "" {
		t.Fatalf("nil Path = %q, want empty", got)
	}
	ctx := context.Background()
	if err := store.Record(ctx, "node-a", time.Unix(0, 0), map[string]float64{"m": 1}); err == nil {
		t.Fatal("Record on a nil store = nil error")
	}
	if _, err := store.QueryBuckets(ctx, BucketQuery{HostID: "node-a", Metric: "m"}); err == nil {
		t.Fatal("QueryBuckets on a nil store = nil error")
	}
	if _, err := store.Summary(ctx, "node-a"); err == nil {
		t.Fatal("Summary on a nil store = nil error")
	}
	if _, err := store.Prune(ctx, time.Unix(0, 0)); err == nil {
		t.Fatal("Prune on a nil store = nil error")
	}
}

func TestMethodsHonourCancelledContext(t *testing.T) {
	store := openTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ts := time.Unix(1_700_000_000, 0)

	if err := store.Record(ctx, "node-a", ts, map[string]float64{"m": 1}); err == nil {
		t.Fatal("Record with a cancelled context = nil error")
	}
	if _, err := store.QueryBuckets(ctx, BucketQuery{HostID: "node-a", Metric: "m"}); err == nil {
		t.Fatal("QueryBuckets with a cancelled context = nil error")
	}
	if _, err := store.Summary(ctx, "node-a"); err == nil {
		t.Fatal("Summary with a cancelled context = nil error")
	}
	if _, err := store.Prune(ctx, ts); err == nil {
		t.Fatal("Prune with a cancelled context = nil error")
	}
}

// TestSchemaShape locks the table definition the docs promise.
func TestSchemaShape(t *testing.T) {
	store := openTestStore(t)
	var ddl string
	if err := store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'metric_samples'`).Scan(&ddl); err != nil {
		t.Fatalf("read schema: %v", err)
	}
	for _, want := range []string{"host_id", "metric", "ts", "value", "PRIMARY KEY (host_id, metric, ts)", "WITHOUT ROWID"} {
		if !strings.Contains(ddl, want) {
			t.Fatalf("schema %q does not contain %q", ddl, want)
		}
	}
	var index string
	if err := store.db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_metric_samples_ts'`).Scan(&index); err != nil {
		t.Fatalf("read index: %v", err)
	}
}
