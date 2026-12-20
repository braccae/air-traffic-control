package metrics

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This file pins the residual arms of the package: the error and edge branches
// the per-type tests do not reach. Arms that can not be reached at all are
// documented as ceilings in the PR body instead of being faked here.

// flipContext reports nil from its first Err call and err from every call
// after that. It lets a loop's in-loop context check fire deterministically
// after the pre-loop check, without a timer or a goroutine.
type flipContext struct {
	context.Context
	calls int
	err   error
}

func (c *flipContext) Err() error {
	c.calls++
	if c.calls == 1 {
		return nil
	}
	return c.err
}

func TestDefaultStepNonPositiveSpan(t *testing.T) {
	// api.go: a zero or negative span falls back to one second instead of
	// dividing by a non-positive bucket count.
	for _, span := range []time.Duration{0, -time.Second, -time.Hour} {
		if got := defaultStep(span); got != time.Second {
			t.Fatalf("defaultStep(%v) = %v, want %v", span, got, time.Second)
		}
	}
}

func TestSamplerIntervalFallsBackToDefault(t *testing.T) {
	// sampler.go: a zero-valued Sampler and a negative interval both use
	// DefaultInterval, while a positive one is kept.
	if got := (&Sampler{}).interval(); got != DefaultInterval {
		t.Fatalf("zero Sampler interval = %v, want %v", got, DefaultInterval)
	}
	if got := (&Sampler{Interval: -time.Second}).interval(); got != DefaultInterval {
		t.Fatalf("negative Sampler interval = %v, want %v", got, DefaultInterval)
	}
	if got := (&Sampler{Interval: time.Minute}).interval(); got != time.Minute {
		t.Fatalf("explicit Sampler interval = %v, want %v", got, time.Minute)
	}
}

// cancellingSource cancels the snapshot context as it returns, which models a
// shutdown that lands between the source call and the record loop.
type cancellingSource struct {
	cancel  context.CancelFunc
	samples []Sample
}

func (s cancellingSource) Snapshot(context.Context) ([]Sample, error) {
	s.cancel()
	return s.samples, nil
}

func TestSampleOnceStopsWhenContextCancelledDuringLoop(t *testing.T) {
	// sampler.go: the in-loop ctx.Err check returns the partial counts.
	store := openTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sampler := &Sampler{
		Store:  store,
		Source: cancellingSource{cancel: cancel, samples: []Sample{{HostID: "node-a", Metrics: map[string]float64{"m": 1}}}},
	}
	hosts, points, err := sampler.SampleOnce(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SampleOnce = (%d, %d, %v), want context.Canceled", hosts, points, err)
	}
	if hosts != 0 || points != 0 {
		t.Fatalf("SampleOnce counts = (%d, %d), want (0, 0) after the cancel", hosts, points)
	}
}

func TestPruneErrorIsLoggedAndSwallowed(t *testing.T) {
	// sampler.go: a store prune error is logged once and never returned.
	store := openTestStore(t)
	if err := store.db.Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}
	sink := &logSink{}
	sampler := &Sampler{
		Store: store,
		Now:   func() time.Time { return time.Unix(1_700_000_000, 0) },
		Logf:  sink.logf,
	}
	sampler.prune(context.Background())
	if !sink.contains("prune") {
		t.Fatalf("prune error was not logged: %v", sink.all())
	}
}

func TestTelemetrySourceStopsWhenContextCancelledDuringLoop(t *testing.T) {
	// source.go: one host is enough for the in-loop ctx.Err check to fire
	// after the pre-loop check passed.
	cache := openTestHostcache(t)
	seedHost(t, cache, "node-a")
	ctx := &flipContext{Context: context.Background(), err: context.Canceled}
	samples, err := TelemetrySource{Store: cache}.Snapshot(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot = (%v, %v), want context.Canceled", samples, err)
	}
	if samples != nil {
		t.Fatalf("Snapshot samples = %v, want nil", samples)
	}
}

func TestTelemetrySourceTelemetryReadError(t *testing.T) {
	// source.go: a host listing that succeeds followed by a telemetry read
	// failure wraps the host id and the store error.
	cache := openTestHostcache(t)
	seedHost(t, cache, "node-a")
	if _, err := cache.SQLDB().Exec(`DROP TABLE host_telemetry_cache`); err != nil {
		t.Fatalf("drop telemetry table: %v", err)
	}
	_, err := TelemetrySource{Store: cache}.Snapshot(context.Background())
	if err == nil || !strings.Contains(err.Error(), "read telemetry for node-a") {
		t.Fatalf("Snapshot error = %v, want one naming node-a", err)
	}
}

func TestOpenPragmaErrorNamesPragma(t *testing.T) {
	// store.go: an existing directory is not a database file, so MkdirAll
	// passes and the first pragma Exec fails on the unopenable handle.
	store, err := Open(t.TempDir())
	if err == nil {
		_ = store.Close()
		t.Fatal("Open(directory) = nil error, want a pragma error")
	}
	if !strings.Contains(err.Error(), "PRAGMA") {
		t.Fatalf("Open(directory) error = %v, want it to name PRAGMA", err)
	}
}

func TestOpenSchemaError(t *testing.T) {
	// store.go: the pragmas succeed on a writable file, then the schema DDL
	// fails because metric_samples already exists as a view (a corrupt store).
	path := filepath.Join(t.TempDir(), "metrics.sqlite")
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rwc")
	if err != nil {
		t.Fatalf("seed open: %v", err)
	}
	if _, err := db.Exec(`CREATE VIEW metric_samples AS SELECT 1 AS host_id, 'm' AS metric, 1 AS ts, 1.0 AS value`); err != nil {
		_ = db.Close()
		t.Fatalf("seed view: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("seed close: %v", err)
	}
	store, err := Open(path)
	if err == nil {
		_ = store.Close()
		t.Fatal("Open(corrupt store) = nil error, want a schema error")
	}
	if !strings.Contains(err.Error(), "apply schema") {
		t.Fatalf("Open(corrupt store) error = %v, want it to name the schema", err)
	}
}

func TestPathReturnsOpenedPath(t *testing.T) {
	// store.go: the non-nil Path arm returns the exact path Open was given.
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	defer func() { _ = store.Close() }()
	if got := store.Path(); got != ":memory:" {
		t.Fatalf("Path = %q, want :memory:", got)
	}
}

func TestRecordAllSamplesFilteredIsNoOp(t *testing.T) {
	// store.go: when every sample is filtered out the transaction is skipped.
	store := openTestStore(t)
	ts := time.Unix(1_700_000_000, 0)
	if err := store.Record(context.Background(), "node-a", ts, map[string]float64{"": 1, "nan": math.NaN()}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	entries, err := store.Summary(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("summary = %+v, want nothing recorded", entries)
	}
}

func TestRecordPrepareError(t *testing.T) {
	// store.go: the transaction starts but the insert statement can not be
	// prepared once the table is gone.
	store := openTestStore(t)
	if _, err := store.db.Exec(`DROP TABLE metric_samples`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if err := store.Record(context.Background(), "node-a", time.Unix(1_700_000_000, 0), map[string]float64{"m": 1}); err == nil {
		t.Fatal("Record on a store without its table = nil error")
	}
}

func TestRecordExecError(t *testing.T) {
	// store.go: a trigger rejection makes the prepared insert fail mid-loop.
	store := openTestStore(t)
	if _, err := store.db.Exec(`CREATE TRIGGER reject_sample BEFORE INSERT ON metric_samples BEGIN SELECT RAISE(ABORT, 'reject sample'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	err := store.Record(context.Background(), "node-a", time.Unix(1_700_000_000, 0), map[string]float64{"m": 1})
	if err == nil || !strings.Contains(err.Error(), "reject sample") {
		t.Fatalf("Record error = %v, want the trigger rejection", err)
	}
}

// replaceSamplesWithView drops the real table and puts a view of the same name
// in its place. It is the corrupt-store probe for the row-scan error arms: the
// queries still run, but a column comes back NULL where the real schema would
// guarantee a value.
func replaceSamplesWithView(t *testing.T, store *Store, valueExpr string) {
	t.Helper()
	if _, err := store.db.Exec(`DROP TABLE metric_samples`); err != nil {
		t.Fatalf("drop metric_samples: %v", err)
	}
	ddl := `CREATE VIEW metric_samples AS SELECT 'node-a' AS host_id, 'm' AS metric, 1 AS ts, ` + valueExpr + ` AS value`
	if _, err := store.db.Exec(ddl); err != nil {
		t.Fatalf("create view: %v", err)
	}
}

func TestQueryBucketsScanError(t *testing.T) {
	// store.go: the aggregate row has a NULL average, which can not scan into
	// a float64.
	store := openTestStore(t)
	replaceSamplesWithView(t, store, "NULL")
	_, err := store.QueryBuckets(context.Background(), BucketQuery{
		HostID: "node-a", Metric: "m",
		From: time.Unix(0, 0), To: time.Unix(10, 0), Step: time.Second,
	})
	if err == nil {
		t.Fatal("QueryBuckets over a NULL aggregate = nil error, want a scan error")
	}
}

func TestSummaryScanError(t *testing.T) {
	// store.go: the joined row has a NULL value, which can not scan into a
	// float64.
	store := openTestStore(t)
	replaceSamplesWithView(t, store, "NULL")
	_, err := store.Summary(context.Background(), "node-a")
	if err == nil {
		t.Fatal("Summary over a NULL value = nil error, want a scan error")
	}
}

// rowsAffectedError is a sql.Result whose RowsAffected fails, which the sqlite
// driver never produces.
type rowsAffectedError struct{}

func (rowsAffectedError) LastInsertId() (int64, error) { return 0, nil }
func (rowsAffectedError) RowsAffected() (int64, error) {
	return 0, errors.New("rows affected unavailable")
}

// execResultConnector is a minimal database/sql connector that hands back
// rowsAffectedError for every Exec, so the Prune result-error arm is testable.
type execResultConnector struct{}

func (execResultConnector) Connect(context.Context) (driver.Conn, error) {
	return execResultConn{}, nil
}
func (execResultConnector) Driver() driver.Driver { return execResultDriver{} }

type execResultDriver struct{}

func (execResultDriver) Open(string) (driver.Conn, error) { return execResultConn{}, nil }

type execResultConn struct{}

func (execResultConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (execResultConn) Close() error              { return nil }
func (execResultConn) Begin() (driver.Tx, error) { return nil, errors.New("begin not supported") }
func (execResultConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return rowsAffectedError{}, nil
}

func TestPruneRowsAffectedError(t *testing.T) {
	// store.go: Prune propagates a result whose RowsAffected fails.
	db := sql.OpenDB(execResultConnector{})
	defer func() { _ = db.Close() }()
	store := &Store{db: db}
	if _, err := store.Prune(context.Background(), time.Unix(0, 0)); err == nil {
		t.Fatal("Prune with a failing RowsAffected = nil error")
	}
}
