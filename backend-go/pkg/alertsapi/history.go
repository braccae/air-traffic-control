package alertsapi

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Alert transition values persisted in alert_history.
const (
	TransitionFired    = "fired"
	TransitionResolved = "resolved"
)

// History retention and the history endpoint's limit bounds.
const (
	// historyRetention is the number of newest transitions kept on disk.
	historyRetention = 5000
	// defaultHistoryLimit applies when the request has no limit parameter.
	defaultHistoryLimit = 50
	// maxHistoryLimit caps one history response.
	maxHistoryLimit = 500
)

// HistoryEntry is one persisted alert transition. It is the wire shape of
// GET /api/alerts/history and the row shape of alert_history.
type HistoryEntry struct {
	ID         int64  `json:"id"`
	RecordedAt string `json:"recordedAt"`
	Transition string `json:"transition"`
	HostID     string `json:"hostId"`
	Hostname   string `json:"hostname"`
	Datacenter string `json:"datacenter"`
	Severity   string `json:"severity"`
	Kind       string `json:"kind"`
	Source     string `json:"source"`
	Message    string `json:"message"`
}

// HistoryFilter narrows one history read. Every zero field is ignored, so the
// zero value lists the newest entries up to Limit. Since and Until are
// inclusive bounds on recorded_at, compared as UTC RFC3339 strings - the exact
// format the notifier writes - so the comparison is lexicographic and correct.
type HistoryFilter struct {
	Limit      int
	HostID     string
	Kind       string
	Severity   string
	Transition string
	Since      time.Time
	Until      time.Time
}

// HistoryQuery is the read side the history endpoints serve. *HistoryStore
// implements it; handler tests use a fake.
type HistoryQuery interface {
	List(filter HistoryFilter) ([]HistoryEntry, error)
}

// HistoryStore persists alert transitions in the shared hosts-cache SQLite
// file. It owns only its own table: it never reads or writes the host cache
// tables or global_settings.
type HistoryStore struct {
	db *sql.DB
}

// OpenHistoryStore opens (creating if necessary) the SQLite database at dbPath
// and ensures the alert_history table and its index exist. WAL journaling and
// NORMAL synchronous mode follow the repository persistence rules.
func OpenHistoryStore(dbPath string) (*HistoryStore, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("alertsapi: history database path is required")
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open alert history db %s: %w", dbPath, err)
	}
	// One connection per store keeps WAL locking predictable while several
	// stores share the same file.
	db.SetMaxOpenConns(1)

	store := &HistoryStore{db: db}
	if err := store.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *HistoryStore) migrate() error {
	stmts := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA busy_timeout = 5000;",
		`CREATE TABLE IF NOT EXISTS alert_history (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			recorded_at TEXT NOT NULL,
			transition  TEXT NOT NULL,
			host_id     TEXT NOT NULL,
			hostname    TEXT NOT NULL,
			datacenter  TEXT NOT NULL,
			severity    TEXT NOT NULL,
			kind        TEXT NOT NULL,
			source      TEXT NOT NULL,
			message     TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS alert_history_recorded_at
			ON alert_history (recorded_at DESC, id DESC);`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("alert history migrate %q: %w", q, err)
		}
	}
	return nil
}

// Record inserts every entry in one transaction and prunes the table to the
// newest historyRetention rows. The AUTOINCREMENT id is monotonic, so the
// cutoff is simply the current maximum id minus the retention. An empty slice
// is a no-op.
func (s *HistoryStore) Record(entries []HistoryEntry) error {
	if len(entries) == 0 {
		return nil
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("alert history store unavailable")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin alert history tx: %w", err)
	}
	for _, entry := range entries {
		if _, err := tx.Exec(
			`INSERT INTO alert_history
			 (recorded_at, transition, host_id, hostname, datacenter, severity, kind, source, message)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			entry.RecordedAt, entry.Transition, entry.HostID, entry.Hostname,
			entry.Datacenter, entry.Severity, entry.Kind, entry.Source, entry.Message,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record alert history: %w", err)
		}
	}
	if _, err := tx.Exec(
		`DELETE FROM alert_history
		 WHERE id <= (SELECT MAX(id) FROM alert_history) - ?`, historyRetention,
	); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("prune alert history: %w", err)
	}
	return tx.Commit()
}

// List returns the newest entries first, narrowed by filter. The result is
// always a non-nil slice.
func (s *HistoryStore) List(filter HistoryFilter) ([]HistoryEntry, error) {
	entries := []HistoryEntry{}
	if s == nil || s.db == nil {
		return entries, fmt.Errorf("alert history store unavailable")
	}
	limit := filter.Limit
	if limit < 0 {
		limit = 0
	}

	query := `SELECT id, recorded_at, transition, host_id, hostname, datacenter, severity, kind, source, message
		FROM alert_history`
	conditions := []string{}
	args := []any{}
	for _, match := range []struct {
		column string
		value  string
	}{
		{"host_id", filter.HostID},
		{"kind", filter.Kind},
		{"severity", filter.Severity},
		{"transition", filter.Transition},
	} {
		if match.value == "" {
			continue
		}
		conditions = append(conditions, match.column+" = ?")
		args = append(args, match.value)
	}
	if !filter.Since.IsZero() {
		conditions = append(conditions, "recorded_at >= ?")
		args = append(args, filter.Since.UTC().Format(time.RFC3339))
	}
	if !filter.Until.IsZero() {
		conditions = append(conditions, "recorded_at <= ?")
		args = append(args, filter.Until.UTC().Format(time.RFC3339))
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return entries, fmt.Errorf("list alert history: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var entry HistoryEntry
		if err := rows.Scan(
			&entry.ID, &entry.RecordedAt, &entry.Transition, &entry.HostID,
			&entry.Hostname, &entry.Datacenter, &entry.Severity, &entry.Kind,
			&entry.Source, &entry.Message,
		); err != nil {
			return entries, fmt.Errorf("scan alert history: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return entries, fmt.Errorf("read alert history: %w", err)
	}
	return entries, nil
}

// Close releases the underlying database handle.
func (s *HistoryStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
