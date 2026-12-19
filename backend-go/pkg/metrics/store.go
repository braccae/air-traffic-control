// Package metrics keeps a small time-series history of the numeric
// measurements ATC already caches per host, and serves it read-only over HTTP.
//
// The package never probes a host: it only samples the telemetry blob that the
// read-only API already wrote to hosts-cache.sqlite. Samples live in their own
// SQLite database (metrics.sqlite next to the host cache) with one row per
// (host, metric, timestamp), and old rows are pruned on a retention window.
//
// Timestamps are stored as Unix seconds (UTC). The sampling cadence is a
// minute, so sub-second precision would only add noise; all API parameters and
// responses use the same unit.
package metrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// DefaultLimit caps a bucket query when the caller does not choose one.
	DefaultLimit = 500
	// MaxLimit is the hard cap for a bucket query.
	MaxLimit = 5000
)

// schemaDDL is applied on every Open. It is idempotent so an existing store is
// reused as-is.
const schemaDDL = `
CREATE TABLE IF NOT EXISTS metric_samples (
	host_id TEXT NOT NULL,
	metric  TEXT NOT NULL,
	ts      INTEGER NOT NULL,
	value   REAL NOT NULL,
	PRIMARY KEY (host_id, metric, ts)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_metric_samples_ts ON metric_samples (ts);
`

// Store is the SQLite-backed sample store. It owns its own database handle
// (separate from the host cache) and is safe for concurrent use: database/sql
// pools the connections.
type Store struct {
	path string
	db   *sql.DB
}

// Open opens (creating if needed) the metrics database at path and applies the
// schema. The special path ":memory:" opens a private in-memory database: it is
// backed by a single pooled connection so every query sees the same data.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("metrics: empty database path")
	}

	inMemory := path == ":memory:"
	if !inMemory {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("metrics: create directory for %s: %w", path, err)
			}
		}
	}

	dsn := "file:" + path + "?mode=rwc"
	if inMemory {
		dsn = ":memory:"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("metrics: open %s: %w", path, err)
	}
	if inMemory {
		// A plain ":memory:" database is per connection, so keep exactly one
		// connection alive for the lifetime of the store.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(5)
		db.SetMaxIdleConns(3)
	}

	// WAL plus a busy timeout so a concurrent reader (the API) never blocks a
	// writer (the sampler) for long. In-memory databases silently keep their
	// own journal mode, which is fine.
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("metrics: %s: %w", strings.TrimSuffix(pragma, ";"), err)
		}
	}

	if _, err := db.Exec(schemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("metrics: apply schema: %w", err)
	}

	return &Store{path: path, db: db}, nil
}

// Path returns the database path this store was opened with.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Close releases the database handle. It is idempotent, and using the store
// afterwards returns database/sql's "database is closed" error instead of
// panicking.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// usable validates the receiver and the caller's context before touching the
// database. A nil or closed store surfaces as an error from database/sql.
func (s *Store) usable(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("metrics: store is not open")
	}
	return ctx.Err()
}

// Record writes one host's metric values at ts in a single transaction.
// Duplicate (host, metric, ts) rows upsert the newest value; non-finite values,
// empty metric names, an empty host id and an empty sample set are skipped.
func (s *Store) Record(ctx context.Context, hostID string, ts time.Time, samples map[string]float64) error {
	if err := s.usable(ctx); err != nil {
		return err
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || len(samples) == 0 {
		return nil
	}

	// Sort so the write order is deterministic and the same batch always
	// touches the rows in the same sequence.
	names := make([]string, 0, len(samples))
	for name, value := range samples {
		if strings.TrimSpace(name) == "" || !finite(value) {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO metric_samples (host_id, metric, ts, value)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(host_id, metric, ts) DO UPDATE SET value = excluded.value`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	unix := ts.Unix()
	for _, name := range names {
		if _, err := stmt.ExecContext(ctx, hostID, name, unix, samples[name]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BucketQuery selects one host's metric series over [From, To), grouped into
// Step-sized buckets. A zero Step means one second; Limit defaults to
// DefaultLimit and is capped at MaxLimit.
type BucketQuery struct {
	HostID string
	Metric string
	From   time.Time
	To     time.Time
	Step   time.Duration
	Limit  int
}

// Bucket is one aggregated step of a series. TS is the bucket start (Unix
// seconds, aligned to the step boundary).
type Bucket struct {
	TS    int64   `json:"ts"`
	Avg   float64 `json:"avg"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Count int64   `json:"count"`
}

// QueryBuckets aggregates one host metric into Step-sized buckets over
// [From, To), ordered by bucket timestamp ascending. The result is never nil.
func (s *Store) QueryBuckets(ctx context.Context, q BucketQuery) ([]Bucket, error) {
	if err := s.usable(ctx); err != nil {
		return nil, err
	}
	hostID := strings.TrimSpace(q.HostID)
	if hostID == "" {
		return nil, errors.New("metrics: host id is required")
	}
	metric := strings.TrimSpace(q.Metric)
	if metric == "" {
		return nil, errors.New("metrics: metric is required")
	}

	step := int64(q.Step / time.Second)
	if step < 1 {
		step = 1
	}
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT (ts / ?) * ? AS bucket,
		       AVG(value), MIN(value), MAX(value), COUNT(*)
		FROM metric_samples
		WHERE host_id = ? AND metric = ? AND ts >= ? AND ts < ?
		GROUP BY bucket
		ORDER BY bucket ASC
		LIMIT ?`,
		step, step, hostID, metric, q.From.Unix(), q.To.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Bucket, 0)
	for rows.Next() {
		var b Bucket
		if err := rows.Scan(&b.TS, &b.Avg, &b.Min, &b.Max, &b.Count); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// SummaryEntry is the newest sample of one metric for a host.
type SummaryEntry struct {
	Metric string  `json:"metric"`
	Last   float64 `json:"last"`
	TS     int64   `json:"ts"`
}

// Summary returns the newest sample per metric for one host, ordered by metric
// name. The result is never nil.
func (s *Store) Summary(ctx context.Context, hostID string) ([]SummaryEntry, error) {
	if err := s.usable(ctx); err != nil {
		return nil, err
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil, errors.New("metrics: host id is required")
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT m.metric, m.value, m.ts
		FROM metric_samples m
		JOIN (
			SELECT metric, MAX(ts) AS ts
			FROM metric_samples
			WHERE host_id = ?
			GROUP BY metric
		) latest ON latest.metric = m.metric AND latest.ts = m.ts
		WHERE m.host_id = ?
		ORDER BY m.metric ASC`, hostID, hostID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]SummaryEntry, 0)
	for rows.Next() {
		var e SummaryEntry
		if err := rows.Scan(&e.Metric, &e.Last, &e.TS); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Prune deletes every sample older than the cutoff and returns the number of
// deleted rows.
func (s *Store) Prune(ctx context.Context, olderThan time.Time) (int64, error) {
	if err := s.usable(ctx); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM metric_samples WHERE ts < ?`, olderThan.Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// finite reports whether v is a usable measurement (not NaN and not ±Inf).
func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
