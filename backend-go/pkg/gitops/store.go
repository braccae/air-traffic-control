package gitops

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const storeSchema = `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS gitops_revisions (id TEXT PRIMARY KEY, sha256 TEXT NOT NULL, raw_yaml TEXT NOT NULL, actor TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS gitops_revisions_created ON gitops_revisions (created_at DESC);
CREATE TABLE IF NOT EXISTS gitops_runs (id TEXT PRIMARY KEY, revision_id TEXT NOT NULL, mode TEXT NOT NULL, drifted_hosts INTEGER NOT NULL, staged_tasks INTEGER NOT NULL, summary_json TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS gitops_runs_created ON gitops_runs (created_at DESC);`

var (
	ErrNotFound   = errors.New("gitops record not found")
	ErrValidation = errors.New("gitops validation error")
)

// Revision is one immutable stored manifest revision.
type Revision struct {
	ID        string    `json:"id"`
	SHA256    string    `json:"sha256"`
	RawYAML   string    `json:"rawYAML"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"createdAt"`
}

// Run is one recorded reconciliation run.
type Run struct {
	ID           string    `json:"id"`
	RevisionID   string    `json:"revisionID"`
	Mode         string    `json:"mode"`
	DriftedHosts int       `json:"driftedHosts"`
	StagedTasks  int       `json:"stagedTasks"`
	SummaryJSON  string    `json:"summaryJSON"`
	CreatedAt    time.Time `json:"createdAt"`
}

type StoreOptions struct {
	Now func() time.Time
}

// Store persists manifest revisions and reconciliation runs in SQLite (WAL, 0600).
type Store struct {
	db  *sql.DB
	now func() time.Time
}

func validationError(msg string) error { return fmt.Errorf("%w: %s", ErrValidation, msg) }

// OpenStore opens or creates the GitOps SQLite store.
func OpenStore(dbPath string, opts StoreOptions) (*Store, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, validationError("database path is required")
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		if err := os.Chmod(dbPath, 0o600); err != nil {
			return nil, errors.New("gitops: chmod db file failed")
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(storeSchema); err != nil {
		_ = db.Close()
		return nil, err
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{db: db, now: opts.Now}, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s != nil && s.db != nil {
		return s.db.Close()
	}
	return nil
}

func newID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// AddRevision persists a manifest revision, filling defaults.
func (s *Store) AddRevision(ctx context.Context, rev Revision) (Revision, error) {
	if strings.TrimSpace(rev.RawYAML) == "" {
		return Revision{}, validationError("raw YAML is required")
	}
	if rev.ID == "" {
		rev.ID = newID("rev_")
	}
	if rev.SHA256 == "" {
		rev.SHA256 = Digest([]byte(rev.RawYAML))
	}
	if rev.Actor = strings.TrimSpace(rev.Actor); rev.Actor == "" {
		rev.Actor = "api"
	}
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = s.now()
	}
	rev.CreatedAt = rev.CreatedAt.UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO gitops_revisions (id, sha256, raw_yaml, actor, created_at) VALUES (?,?,?,?,?)`, rev.ID, rev.SHA256, rev.RawYAML, rev.Actor, rev.CreatedAt.UnixNano())
	return rev, err
}

const selectRevision = `SELECT id, sha256, raw_yaml, actor, created_at FROM gitops_revisions`

func scanRevision(row interface{ Scan(...any) error }) (Revision, error) {
	var r Revision
	var ns int64
	if err := row.Scan(&r.ID, &r.SHA256, &r.RawYAML, &r.Actor, &ns); errors.Is(err, sql.ErrNoRows) {
		return Revision{}, ErrNotFound
	} else if err != nil {
		return Revision{}, err
	}
	r.CreatedAt = time.Unix(0, ns).UTC()
	return r, nil
}

// LatestRevision returns the newest stored revision.
func (s *Store) LatestRevision(ctx context.Context) (Revision, error) {
	return scanRevision(s.db.QueryRowContext(ctx, selectRevision+` ORDER BY created_at DESC, rowid DESC LIMIT 1`))
}

// ListRevisions lists revisions newest first; limit <= 0 returns all.
func (s *Store) ListRevisions(ctx context.Context, limit int) ([]Revision, error) {
	q, args := selectRevision+` ORDER BY created_at DESC, rowid DESC`, []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Revision{}
	for rows.Next() {
		rev, err := scanRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

// AddRun persists a reconciliation run, filling defaults.
func (s *Store) AddRun(ctx context.Context, run Run) (Run, error) {
	if strings.TrimSpace(run.RevisionID) == "" {
		return Run{}, validationError("revision ID is required")
	}
	if run.Mode != ModeDryRun && run.Mode != ModeStaged {
		return Run{}, validationError("invalid reconciliation mode")
	}
	if run.ID == "" {
		run.ID = newID("run_")
	}
	if run.SummaryJSON == "" {
		run.SummaryJSON = "{}"
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = s.now()
	}
	run.CreatedAt = run.CreatedAt.UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO gitops_runs (id, revision_id, mode, drifted_hosts, staged_tasks, summary_json, created_at) VALUES (?,?,?,?,?,?,?)`, run.ID, run.RevisionID, run.Mode, run.DriftedHosts, run.StagedTasks, run.SummaryJSON, run.CreatedAt.UnixNano())
	return run, err
}

const selectRun = `SELECT id, revision_id, mode, drifted_hosts, staged_tasks, summary_json, created_at FROM gitops_runs`

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var ns int64
	if err := row.Scan(&r.ID, &r.RevisionID, &r.Mode, &r.DriftedHosts, &r.StagedTasks, &r.SummaryJSON, &ns); errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	} else if err != nil {
		return Run{}, err
	}
	r.CreatedAt = time.Unix(0, ns).UTC()
	return r, nil
}

// LatestRun returns the newest recorded reconciliation run.
func (s *Store) LatestRun(ctx context.Context) (Run, error) {
	return scanRun(s.db.QueryRowContext(ctx, selectRun+` ORDER BY created_at DESC, rowid DESC LIMIT 1`))
}
