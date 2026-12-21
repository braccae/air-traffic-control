// Package auditapi records every mutating /api request in the shared
// hosts-cache SQLite file and serves the trail read-only over HTTP.
//
// It is deliberately narrow: one row per POST/PUT/PATCH/DELETE under /api/,
// carrying the authenticated principal, the method, the path and the response
// status. Request bodies, query strings, headers, cookies and client addresses
// are never read or stored.
package auditapi

import (
	"database/sql"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"
)

// Retention is the number of newest entries kept on disk.
const Retention = 5000

// Limit bounds shared by the store and the read API.
const (
	// DefaultLimit applies when a query does not ask for a limit.
	DefaultLimit = 50
	// MaxLimit caps one response.
	MaxLimit = 500
)

// Entry is one recorded API mutation: the audit_log row and the wire shape of
// GET /api/audit.
type Entry struct {
	ID        int64  `json:"id"`
	Timestamp string `json:"ts"`
	Actor     string `json:"actor"`
	Role      string `json:"role"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Status    int    `json:"status"`
}

// Query filters List. The zero value means the newest DefaultLimit entries.
type Query struct {
	// Limit is the maximum number of entries returned. Values above MaxLimit
	// are clamped, zero means DefaultLimit and negative values clamp to one.
	Limit int
	// Actor and Method filter exactly when non-empty.
	Actor  string
	Method string
	// SinceID pages backwards: only entries with a smaller id are returned.
	SinceID int64
}

// Store persists API mutations in the shared hosts-cache SQLite file. It owns
// only its own audit_log table: it never reads or writes the host cache tables.
type Store struct {
	db *sql.DB
}

// OpenAuditStore opens (creating if necessary) the SQLite database at dbPath
// and ensures the audit_log table and its index exist. WAL journaling and
// NORMAL synchronous mode follow the repository persistence rules.
func OpenAuditStore(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("auditapi: database path is required")
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open audit db %s: %w", dbPath, err)
	}
	// One connection per store keeps WAL locking predictable while several
	// stores share the same file.
	db.SetMaxOpenConns(1)

	store := &Store{db: db}
	if err := store.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) migrate() error {
	stmts := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA busy_timeout = 5000;",
		`CREATE TABLE IF NOT EXISTS audit_log (
			id     INTEGER PRIMARY KEY AUTOINCREMENT,
			ts     TEXT NOT NULL,
			actor  TEXT NOT NULL,
			role   TEXT NOT NULL,
			method TEXT NOT NULL,
			path   TEXT NOT NULL,
			status INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS audit_log_ts ON audit_log (ts DESC, id DESC);`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("audit log migrate %q: %w", q, err)
		}
	}
	return nil
}

// Record inserts one entry and prunes the table to the newest Retention rows.
// The AUTOINCREMENT id is monotonic, so the cutoff is the current maximum id
// minus the retention.
func (s *Store) Record(entry Entry) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("audit store unavailable")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin audit tx: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO audit_log (ts, actor, role, method, path, status)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		entry.Timestamp, entry.Actor, entry.Role, entry.Method, entry.Path, entry.Status,
	); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("record audit entry: %w", err)
	}
	if _, err := tx.Exec(
		`DELETE FROM audit_log
		 WHERE id <= (SELECT MAX(id) FROM audit_log) - ?`, Retention,
	); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("prune audit log: %w", err)
	}
	return tx.Commit()
}

// List returns the newest entries first. The result is always a non-nil slice.
func (s *Store) List(query Query) ([]Entry, error) {
	entries := []Entry{}
	if s == nil || s.db == nil {
		return entries, fmt.Errorf("audit store unavailable")
	}

	limit := query.Limit
	switch {
	case limit == 0:
		limit = DefaultLimit
	case limit < 0:
		limit = 1
	case limit > MaxLimit:
		limit = MaxLimit
	}

	where := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if query.Actor != "" {
		where = append(where, "actor = ?")
		args = append(args, query.Actor)
	}
	if query.Method != "" {
		where = append(where, "method = ?")
		args = append(args, query.Method)
	}
	if query.SinceID > 0 {
		where = append(where, "id < ?")
		args = append(args, query.SinceID)
	}

	statement := `SELECT id, ts, actor, role, method, path, status FROM audit_log`
	if len(where) > 0 {
		statement += " WHERE " + strings.Join(where, " AND ")
	}
	statement += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.Query(statement, args...)
	if err != nil {
		return entries, fmt.Errorf("list audit log: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var entry Entry
		if err := rows.Scan(
			&entry.ID, &entry.Timestamp, &entry.Actor, &entry.Role,
			&entry.Method, &entry.Path, &entry.Status,
		); err != nil {
			return entries, fmt.Errorf("scan audit log: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return entries, fmt.Errorf("read audit log: %w", err)
	}
	return entries, nil
}

// Close releases the underlying database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
