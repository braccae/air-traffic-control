package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// AuthMethod records how a session was created.
type AuthMethod string

const (
	// MethodOIDC is an OpenID Connect login.
	MethodOIDC AuthMethod = "oidc"
	// MethodLocal is a local username/password login.
	MethodLocal AuthMethod = "local"
	// MethodOpen is the principal used when authentication is not configured.
	// It exists only while no auth is enabled; it is never persisted.
	MethodOpen AuthMethod = "open"
)

// Principal is the authenticated identity attached to a request.
type Principal struct {
	Username    string     `json:"username"`
	DisplayName string     `json:"displayName,omitempty"`
	Email       string     `json:"email,omitempty"`
	Role        Role       `json:"role"`
	Method      AuthMethod `json:"method"`
	Subject     string     `json:"subject,omitempty"`
}

// Action names shared with the websocket layer. The terminal spawns a real PTY
// on a managed host, so it is an operator action, never a viewer one.
const (
	ActionTerminal = "terminal"
	ActionRead     = "read"
)

// Can reports whether the principal may perform an action. Unknown actions
// are denied: a new action must be classified explicitly before it is allowed.
func (p Principal) Can(action string) bool {
	switch action {
	case ActionTerminal:
		return p.Role.AtLeast(RoleOperator)
	case ActionRead:
		return p.Role.AtLeast(RoleViewer)
	default:
		return false
	}
}

// Session is a server-side login session. Only the SHA-256 hash of the cookie
// token is stored, so a database leak does not leak live session tokens.
type Session struct {
	TokenHash  string
	Principal  Principal
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastSeenAt time.Time
}

// Expired reports whether the session is past its expiry at now.
func (s Session) Expired(now time.Time) bool { return !now.Before(s.ExpiresAt) }

// HashToken returns the hex SHA-256 of a session token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SessionStore persists login sessions.
type SessionStore interface {
	CreateSession(ctx context.Context, s Session) error
	GetSession(ctx context.Context, tokenHash string) (Session, bool, error)
	TouchSession(ctx context.Context, tokenHash string, now time.Time) error
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteSessionsForUser(ctx context.Context, username string) (int64, error)
	DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error)
}

// LocalUser is a username/password account. Only a bcrypt hash is stored.
type LocalUser struct {
	Username     string
	PasswordHash string
	Role         Role
	DisplayName  string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// UserStore persists local fallback accounts.
type UserStore interface {
	GetUser(ctx context.Context, username string) (LocalUser, bool, error)
	UpsertUser(ctx context.Context, u LocalUser) error
	DeleteUser(ctx context.Context, username string) error
	ListUsers(ctx context.Context) ([]LocalUser, error)
	CountUsers(ctx context.Context) (int, error)
}

// ---------------------------------------------------------------------------
// SQLite stores
// ---------------------------------------------------------------------------

// EnsureSchema creates the auth-owned tables in the shared hosts-cache
// database. It is idempotent and safe to call on every boot.
func EnsureSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("auth: nil database handle")
	}
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS auth_sessions (
	token_hash  TEXT PRIMARY KEY,
	username    TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	email       TEXT NOT NULL DEFAULT '',
	role        TEXT NOT NULL,
	method      TEXT NOT NULL,
	subject     TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS auth_sessions_expires ON auth_sessions(expires_at);
CREATE TABLE IF NOT EXISTS auth_local_users (
	username      TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,
	role          TEXT NOT NULL,
	display_name  TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL,
	updated_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS api_tokens (
	id           TEXT PRIMARY KEY,
	token_hash   TEXT NOT NULL UNIQUE,
	name         TEXT NOT NULL,
	role         TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	last_used_at INTEGER NOT NULL DEFAULT 0,
	expires_at   INTEGER NOT NULL DEFAULT 0
);`)
	if err != nil {
		return fmt.Errorf("auth: ensure schema: %w", err)
	}
	return nil
}

// SQLSessionStore implements SessionStore on the shared SQLite database.
type SQLSessionStore struct{ DB *sql.DB }

func (s *SQLSessionStore) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO auth_sessions
		(token_hash, username, display_name, email, role, method, subject, created_at, expires_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.TokenHash, sess.Principal.Username, sess.Principal.DisplayName, sess.Principal.Email,
		string(sess.Principal.Role), string(sess.Principal.Method), sess.Principal.Subject,
		sess.CreatedAt.Unix(), sess.ExpiresAt.Unix(), sess.LastSeenAt.Unix())
	if err != nil {
		return fmt.Errorf("auth: create session: %w", err)
	}
	return nil
}

func (s *SQLSessionStore) GetSession(ctx context.Context, tokenHash string) (Session, bool, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT token_hash, username, display_name, email, role, method, subject,
		created_at, expires_at, last_seen_at FROM auth_sessions WHERE token_hash = ?`, tokenHash)
	return scanSession(row)
}

func (s *SQLSessionStore) TouchSession(ctx context.Context, tokenHash string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at = ? WHERE token_hash = ?`, now.Unix(), tokenHash)
	return err
}

func (s *SQLSessionStore) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *SQLSessionStore) DeleteSessionsForUser(ctx context.Context, username string) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM auth_sessions WHERE username = ?`, normalizeUsername(username))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *SQLSessionStore) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// rowScanner is the shared shape of *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanSession(row rowScanner) (Session, bool, error) {
	var (
		sess     Session
		role     string
		method   string
		created  int64
		expires  int64
		lastSeen int64
	)
	err := row.Scan(&sess.TokenHash, &sess.Principal.Username, &sess.Principal.DisplayName,
		&sess.Principal.Email, &role, &method, &sess.Principal.Subject, &created, &expires, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("auth: read session: %w", err)
	}
	sess.Principal.Role = NormalizeRole(role, "")
	sess.Principal.Method = AuthMethod(method)
	sess.CreatedAt = time.Unix(created, 0)
	sess.ExpiresAt = time.Unix(expires, 0)
	sess.LastSeenAt = time.Unix(lastSeen, 0)
	return sess, true, nil
}

// SQLUserStore implements UserStore on the shared SQLite database.
type SQLUserStore struct{ DB *sql.DB }

func (s *SQLUserStore) GetUser(ctx context.Context, username string) (LocalUser, bool, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT username, password_hash, role, display_name, created_at, updated_at
		FROM auth_local_users WHERE username = ?`, normalizeUsername(username))
	return scanUser(row)
}

func (s *SQLUserStore) UpsertUser(ctx context.Context, u LocalUser) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO auth_local_users
		(username, password_hash, role, display_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET
			password_hash = excluded.password_hash,
			role = excluded.role,
			display_name = excluded.display_name,
			updated_at = excluded.updated_at`,
		normalizeUsername(u.Username), u.PasswordHash, string(u.Role), u.DisplayName,
		u.CreatedAt.Unix(), u.UpdatedAt.Unix())
	if err != nil {
		return fmt.Errorf("auth: save local user: %w", err)
	}
	return nil
}

func (s *SQLUserStore) DeleteUser(ctx context.Context, username string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM auth_local_users WHERE username = ?`, normalizeUsername(username))
	return err
}

func (s *SQLUserStore) ListUsers(ctx context.Context) ([]LocalUser, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT username, password_hash, role, display_name, created_at, updated_at
		FROM auth_local_users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LocalUser
	for rows.Next() {
		u, ok, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, rows.Err()
}

func (s *SQLUserStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM auth_local_users`).Scan(&n)
	return n, err
}

func scanUser(row rowScanner) (LocalUser, bool, error) {
	var (
		u       LocalUser
		role    string
		created int64
		updated int64
	)
	err := row.Scan(&u.Username, &u.PasswordHash, &role, &u.DisplayName, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return LocalUser{}, false, nil
	}
	if err != nil {
		return LocalUser{}, false, fmt.Errorf("auth: read local user: %w", err)
	}
	u.Role = NormalizeRole(role, RoleViewer)
	u.CreatedAt = time.Unix(created, 0)
	u.UpdatedAt = time.Unix(updated, 0)
	return u, true, nil
}

func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

// ---------------------------------------------------------------------------
// In-memory stores (offline tests and DB-less mode)
// ---------------------------------------------------------------------------

// MemoryStore is a thread-safe in-memory SessionStore + UserStore. It is used
// by unit tests and by the daemon only when no database is available.
type MemoryStore struct {
	mu       sync.RWMutex
	sessions map[string]Session
	users    map[string]LocalUser
}

// NewMemoryStore returns an empty memory store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		sessions: make(map[string]Session),
		users:    make(map[string]LocalUser),
	}
}

func (m *MemoryStore) CreateSession(_ context.Context, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[s.TokenHash] = s
	return nil
}

func (m *MemoryStore) GetSession(_ context.Context, tokenHash string) (Session, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[tokenHash]
	return s, ok, nil
}

func (m *MemoryStore) TouchSession(_ context.Context, tokenHash string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[tokenHash]; ok {
		s.LastSeenAt = now
		m.sessions[tokenHash] = s
	}
	return nil
}

func (m *MemoryStore) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

func (m *MemoryStore) DeleteSessionsForUser(_ context.Context, username string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	username = normalizeUsername(username)
	var n int64
	for k, s := range m.sessions {
		if normalizeUsername(s.Principal.Username) == username {
			delete(m.sessions, k)
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) DeleteExpiredSessions(_ context.Context, now time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for k, s := range m.sessions {
		if s.Expired(now) {
			delete(m.sessions, k)
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) GetUser(_ context.Context, username string) (LocalUser, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[normalizeUsername(username)]
	return u, ok, nil
}

func (m *MemoryStore) UpsertUser(_ context.Context, u LocalUser) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u.Username = normalizeUsername(u.Username)
	m.users[u.Username] = u
	return nil
}

func (m *MemoryStore) DeleteUser(_ context.Context, username string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.users, normalizeUsername(username))
	return nil
}

func (m *MemoryStore) ListUsers(_ context.Context) ([]LocalUser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]LocalUser, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (m *MemoryStore) CountUsers(_ context.Context) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.users), nil
}
