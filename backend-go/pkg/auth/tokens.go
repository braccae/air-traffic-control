package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// MethodToken marks a principal authenticated by an API token.
const MethodToken AuthMethod = "token"

const (
	apiTokenPrefix  = "atc_"
	apiTokenBytes   = 32
	apiTokenIDBytes = 16
	maxTokenNameLen = 64
)

// APIToken is a named, role-scoped credential. The plaintext token is never
// stored: only its SHA-256 hash lives in the store.
type APIToken struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Role       Role      `json:"role"`
	CreatedAt  time.Time `json:"createdAt"`
	LastUsedAt time.Time `json:"lastUsedAt,omitempty"` // zero = never used
	ExpiresAt  time.Time `json:"expiresAt,omitempty"`  // zero = never expires
}

// Expired reports whether the token is past its expiry at now. A zero expiry
// never expires.
func (t APIToken) Expired(now time.Time) bool {
	return !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt)
}

// TokenStore persists API tokens keyed by the hash of the plaintext token.
type TokenStore interface {
	CreateToken(ctx context.Context, t APIToken, tokenHash string) error
	GetToken(ctx context.Context, tokenHash string) (APIToken, bool, error)
	TouchToken(ctx context.Context, tokenHash string, now time.Time) error
	DeleteToken(ctx context.Context, id string) error
	ListTokens(ctx context.Context) ([]APIToken, error)
	DeleteExpiredTokens(ctx context.Context, now time.Time) (int64, error)
}

// unixOrZero encodes an optional timestamp: the zero time is stored as 0 so it
// round-trips as "never" instead of year 1.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// timeFromUnix decodes the optional-timestamp convention used by the store.
func timeFromUnix(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

// ---------------------------------------------------------------------------
// SQLite store
// ---------------------------------------------------------------------------

// SQLTokenStore implements TokenStore on the shared SQLite database.
type SQLTokenStore struct{ DB *sql.DB }

func (s *SQLTokenStore) CreateToken(ctx context.Context, t APIToken, tokenHash string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO api_tokens
		(id, token_hash, name, role, created_at, last_used_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.ID, tokenHash, t.Name, string(t.Role), t.CreatedAt.Unix(),
		unixOrZero(t.LastUsedAt), unixOrZero(t.ExpiresAt))
	if err != nil {
		return fmt.Errorf("auth: create API token: %w", err)
	}
	return nil
}

func (s *SQLTokenStore) GetToken(ctx context.Context, tokenHash string) (APIToken, bool, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT id, name, role, created_at, last_used_at, expires_at
		FROM api_tokens WHERE token_hash = ?`, tokenHash)
	return scanAPIToken(row)
}

func (s *SQLTokenStore) TouchToken(ctx context.Context, tokenHash string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE token_hash = ?`, now.Unix(), tokenHash)
	return err
}

func (s *SQLTokenStore) DeleteToken(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	return err
}

func (s *SQLTokenStore) ListTokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, role, created_at, last_used_at, expires_at
		FROM api_tokens ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		tok, ok, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, tok)
		}
	}
	return out, rows.Err()
}

func (s *SQLTokenStore) DeleteExpiredTokens(ctx context.Context, now time.Time) (int64, error) {
	// expires_at = 0 means "never expires" and must never be removed.
	res, err := s.DB.ExecContext(ctx, `DELETE FROM api_tokens WHERE expires_at > 0 AND expires_at <= ?`, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func scanAPIToken(row rowScanner) (APIToken, bool, error) {
	var (
		tok       APIToken
		role      string
		created   int64
		lastUsed  int64
		expiresAt int64
	)
	err := row.Scan(&tok.ID, &tok.Name, &role, &created, &lastUsed, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, false, nil
	}
	if err != nil {
		return APIToken{}, false, fmt.Errorf("auth: read API token: %w", err)
	}
	tok.Role = NormalizeRole(role, "")
	tok.CreatedAt = time.Unix(created, 0)
	tok.LastUsedAt = timeFromUnix(lastUsed)
	tok.ExpiresAt = timeFromUnix(expiresAt)
	return tok, true, nil
}

// ---------------------------------------------------------------------------
// In-memory store (offline tests and DB-less mode)
// ---------------------------------------------------------------------------

// MemoryTokenStore is a thread-safe in-memory TokenStore.
type MemoryTokenStore struct {
	mu     sync.RWMutex
	tokens map[string]APIToken // keyed by token hash
}

// NewMemoryTokenStore returns an empty memory token store.
func NewMemoryTokenStore() *MemoryTokenStore {
	return &MemoryTokenStore{tokens: make(map[string]APIToken)}
}

func (m *MemoryTokenStore) CreateToken(_ context.Context, t APIToken, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.tokens[tokenHash]; exists {
		return errors.New("auth: API token hash already exists")
	}
	m.tokens[tokenHash] = t
	return nil
}

func (m *MemoryTokenStore) GetToken(_ context.Context, tokenHash string) (APIToken, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tokens[tokenHash]
	return t, ok, nil
}

func (m *MemoryTokenStore) TouchToken(_ context.Context, tokenHash string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tokens[tokenHash]; ok {
		t.LastUsedAt = now
		m.tokens[tokenHash] = t
	}
	return nil
}

func (m *MemoryTokenStore) DeleteToken(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for hash, t := range m.tokens {
		if t.ID == id {
			delete(m.tokens, hash)
		}
	}
	return nil
}

func (m *MemoryTokenStore) ListTokens(_ context.Context) ([]APIToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]APIToken, 0, len(m.tokens))
	for _, t := range m.tokens {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryTokenStore) DeleteExpiredTokens(_ context.Context, now time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for hash, t := range m.tokens {
		if t.Expired(now) {
			delete(m.tokens, hash)
			n++
		}
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// Generation
// ---------------------------------------------------------------------------

// randomURLToken returns n crypto-random bytes as raw url-safe base64.
func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// newAPIToken mints a token: the returned plaintext is the only copy that will
// ever exist, and id is an independent random identifier (never the token or
// its hash).
func newAPIToken(name string, role Role, expiresAt, now time.Time) (APIToken, string, error) {
	secret, err := randomURLToken(apiTokenBytes)
	if err != nil {
		return APIToken{}, "", err
	}
	id, err := randomURLToken(apiTokenIDBytes)
	if err != nil {
		return APIToken{}, "", err
	}
	return APIToken{
		ID:        id,
		Name:      name,
		Role:      role,
		CreatedAt: now,
		ExpiresAt: expiresAt,
	}, apiTokenPrefix + secret, nil
}

// ---------------------------------------------------------------------------
// Middleware support
// ---------------------------------------------------------------------------

// bearerToken returns the Authorization Bearer value, or "" when absent.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
}

// loadAPIToken authenticates a request from an API token. The token is read
// ONLY from the Authorization header: a browser session cookie must never
// authenticate through this path.
func (a *API) loadAPIToken(r *http.Request) (Principal, bool) {
	raw := bearerToken(r)
	if raw == "" {
		return Principal{}, false
	}
	hash := HashToken(raw)
	tok, ok, err := a.tokens.GetToken(r.Context(), hash)
	if err != nil {
		log.Printf("auth: API token lookup failed: %v", err)
		return Principal{}, false
	}
	if !ok {
		return Principal{}, false
	}
	now := a.now()
	if tok.Expired(now) {
		_ = a.tokens.DeleteToken(r.Context(), tok.ID)
		return Principal{}, false
	}
	_ = a.tokens.TouchToken(r.Context(), hash, now)
	return Principal{
		Username:    "token:" + tok.Name,
		DisplayName: "API token " + tok.Name,
		Role:        tok.Role,
		Method:      MethodToken,
	}, true
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// createdAPIToken is the POST response: the token view plus the plaintext,
// which is shown exactly once.
type createdAPIToken struct {
	APIToken
	Token string `json:"token"`
}

// handleTokens implements GET and POST /api/auth/tokens.
func (a *API) handleTokens(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		tokens, err := a.tokens.ListTokens(r.Context())
		if err != nil {
			log.Printf("auth: list API tokens failed: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "could not list API tokens")
			return
		}
		if tokens == nil {
			tokens = []APIToken{}
		}
		writeJSON(w, http.StatusOK, tokens)
	case http.MethodPost:
		a.createAPIToken(w, r)
	default:
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// createAPIToken implements POST /api/auth/tokens.
func (a *API) createAPIToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		Role      string `json:"role"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	name := strings.TrimSpace(body.Name)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxTokenNameLen {
		writeAPIError(w, http.StatusBadRequest, "name must be 1-64 characters")
		return
	}

	role := RoleViewer
	if strings.TrimSpace(body.Role) != "" {
		parsed, ok := ParseRole(body.Role)
		if !ok {
			writeAPIError(w, http.StatusBadRequest, "role must be admin, operator or viewer")
			return
		}
		role = parsed
	}

	var expiresAt time.Time
	if raw := strings.TrimSpace(body.ExpiresAt); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "expiresAt must be an RFC3339 timestamp")
			return
		}
		if !parsed.After(a.now()) {
			writeAPIError(w, http.StatusBadRequest, "expiresAt must be in the future")
			return
		}
		expiresAt = parsed
	}

	tok, plaintext, err := newAPIToken(name, role, expiresAt, a.now())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not create the token")
		return
	}
	if err := a.tokens.CreateToken(r.Context(), tok, HashToken(plaintext)); err != nil {
		log.Printf("auth: create API token failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not create the token")
		return
	}
	writeJSON(w, http.StatusCreated, createdAPIToken{APIToken: tok, Token: plaintext})
}

// handleTokenRoutes implements DELETE /api/auth/tokens/{id}.
func (a *API) handleTokenRoutes(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	if r.Method != http.MethodDelete {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/auth/tokens/")
	if id == "" || strings.Contains(id, "/") {
		writeAPIError(w, http.StatusNotFound, "token not found")
		return
	}

	// The store interface deletes by id without reporting whether the row
	// existed, so resolve existence first to answer an unknown id with 404.
	tokens, err := a.tokens.ListTokens(r.Context())
	if err != nil {
		log.Printf("auth: list API tokens failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not delete the token")
		return
	}
	found := false
	for _, t := range tokens {
		if t.ID == id {
			found = true
			break
		}
	}
	if !found {
		writeAPIError(w, http.StatusNotFound, "token not found")
		return
	}
	if err := a.tokens.DeleteToken(r.Context(), id); err != nil {
		log.Printf("auth: delete API token failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not delete the token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
