package webhooks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Store persists webhook subscriptions. Secrets are part of the stored record
// because delivery must sign with them; the API clears them before listing.
type Store interface {
	List(ctx context.Context) ([]Subscription, error)
	Create(ctx context.Context, sub Subscription) error
	Delete(ctx context.Context, id string) (bool, error)
	Get(ctx context.Context, id string) (Subscription, bool, error)
}

// SQLStore is the SQLite-backed Store. The secret column holds the plaintext
// signing secret: the database file is operator-only (0600) and the list API
// never returns it.
type SQLStore struct{ DB *sql.DB }

// EnsureSchema creates the subscriptions table. It is idempotent.
func (s *SQLStore) EnsureSchema() error {
	if s == nil || s.DB == nil {
		return errors.New("webhooks: nil database handle")
	}
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS webhook_subscriptions (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL,
		events TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
		secret TEXT NOT NULL, created_at INTEGER NOT NULL)`)
	if err != nil {
		return fmt.Errorf("webhooks: ensure schema: %w", err)
	}
	return nil
}

func (s *SQLStore) Create(ctx context.Context, sub Subscription) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO webhook_subscriptions
		(id, name, url, events, enabled, secret, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		sub.ID, sub.Name, sub.URL, strings.Join(sub.Events, ","), boolInt(sub.Enabled), sub.Secret, sub.CreatedAt.Unix())
	if err != nil {
		return fmt.Errorf("webhooks: create subscription: %w", err)
	}
	return nil
}

func (s *SQLStore) Get(ctx context.Context, id string) (Subscription, bool, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT id, name, url, events, enabled, secret, created_at
		FROM webhook_subscriptions WHERE id = ?`, id)
	return scanSubscription(row)
}

func (s *SQLStore) Delete(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM webhook_subscriptions WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("webhooks: delete subscription: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("webhooks: delete subscription: %w", err)
	}
	return n > 0, nil
}

func (s *SQLStore) List(ctx context.Context) ([]Subscription, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, url, events, enabled, secret, created_at
		FROM webhook_subscriptions ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("webhooks: list subscriptions: %w", err)
	}
	defer rows.Close()
	var out []Subscription
	for rows.Next() {
		if sub, ok, err := scanSubscription(rows); err != nil {
			return nil, err
		} else if ok {
			out = append(out, sub)
		}
	}
	return out, rows.Err()
}

// rowScanner is the shared shape of *sql.Row and *sql.Rows.
type rowScanner interface{ Scan(dest ...any) error }

func scanSubscription(row rowScanner) (Subscription, bool, error) {
	var (
		sub     Subscription
		events  string
		enabled int
		created int64
	)
	err := row.Scan(&sub.ID, &sub.Name, &sub.URL, &events, &enabled, &sub.Secret, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Subscription{}, false, nil
	}
	if err != nil {
		return Subscription{}, false, fmt.Errorf("webhooks: read subscription: %w", err)
	}
	sub.Events, sub.Enabled, sub.CreatedAt = splitEvents(events), enabled != 0, time.Unix(created, 0)
	return sub, true, nil
}

// splitEvents decodes the comma-separated event filter column.
func splitEvents(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// MemoryStore is a thread-safe in-memory Store for tests and DB-less mode.
// List returns subscriptions in insertion order.
type MemoryStore struct {
	mu   sync.Mutex
	subs []Subscription
}

// NewMemoryStore returns an empty memory store.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

func (m *MemoryStore) List(context.Context) ([]Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Subscription(nil), m.subs...), nil
}

func (m *MemoryStore) Create(_ context.Context, sub Subscription) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.subs {
		if existing.ID == sub.ID {
			return fmt.Errorf("webhooks: subscription %q already exists", sub.ID)
		}
	}
	m.subs = append(m.subs, sub)
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, sub := range m.subs {
		if sub.ID == id {
			m.subs = append(m.subs[:i], m.subs[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) Get(_ context.Context, id string) (Subscription, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sub := range m.subs {
		if sub.ID == id {
			return sub, true, nil
		}
	}
	return Subscription{}, false, nil
}
