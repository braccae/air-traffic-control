// Package federation manages federated ATC peers, read-only peer queries, and HTTP APIs.
package federation

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const MaxNameLen, MaxURLLen, MaxTokenLen = 64, 2048, 4096

var (
	ErrNotFound     = errors.New("federation: peer not found")
	ErrConflict     = errors.New("federation: peer already exists")
	ErrInvalidInput = errors.New("federation: invalid input")
)

type StoreOptions struct {
	AllowInsecureHTTP bool
	Now               func() time.Time
}
type PeerView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	BaseURL   string    `json:"baseURL"`
	HasToken  bool      `json:"hasToken"`
	Enabled   bool      `json:"enabled"`
	Tags      []string  `json:"tags"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}
type PeerCredentials struct {
	PeerView
	AuthToken string `json:"-"`
}
type CreatePeerInput struct {
	Name      string   `json:"name"`
	BaseURL   string   `json:"baseURL"`
	AuthToken string   `json:"authToken,omitempty"`
	Enabled   *bool    `json:"enabled,omitempty"`
	Tags      []string `json:"tags,omitempty"`
}
type UpdatePeerInput struct {
	Name      *string   `json:"name,omitempty"`
	BaseURL   *string   `json:"baseURL,omitempty"`
	AuthToken *string   `json:"authToken,omitempty"`
	Enabled   *bool     `json:"enabled,omitempty"`
	Tags      *[]string `json:"tags,omitempty"`
}
type Store struct {
	db   *sql.DB
	opts StoreOptions
}

func (c PeerCredentials) String() string { return "Peer(" + c.ID + " " + c.Name + ")" }

func OpenStore(dbPath string, opts StoreOptions) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("federation: database path is required")
	}
	if dbPath != ":memory:" {
		f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			_ = f.Close()
			err = os.Chmod(dbPath, 0o600)
		}
		if err != nil {
			return nil, fmt.Errorf("federation: store file: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("federation: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	const schema = `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;
		CREATE TABLE IF NOT EXISTS federation_peers (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE, base_url TEXT NOT NULL UNIQUE, auth_token TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1, tags TEXT NOT NULL DEFAULT '[]', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("federation: migrate store: %w", err)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{db: db, opts: opts}, nil
}
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
func ValidateBaseURL(raw string, allowInsecureHTTP bool) (string, error) {
	t := strings.TrimSpace(raw)
	if hasControlChar(raw) || t == "" || len(t) > MaxURLLen || strings.ContainsAny(t, " \t?#") {
		return "", fmt.Errorf("%w: baseURL has invalid characters, query, fragment, or length", ErrInvalidInput)
	}
	u, err := url.Parse(t)
	if err != nil {
		return "", fmt.Errorf("%w: baseURL is not a valid URL", ErrInvalidInput)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	h := u.Hostname()
	loopback := h == "localhost" || h == "127.0.0.1" || h == "::1"
	switch {
	case u.User != nil:
		return "", fmt.Errorf("%w: baseURL must not include credentials", ErrInvalidInput)
	case (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || h == "":
		return "", fmt.Errorf("%w: baseURL must be an absolute https URL with a host", ErrInvalidInput)
	case u.Scheme == "http" && !allowInsecureHTTP && !loopback:
		return "", fmt.Errorf("%w: baseURL must use https unless targeting loopback", ErrInvalidInput)
	}
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/"), ""
	return strings.TrimRight(u.String(), "/"), nil
}
func (s *Store) Create(ctx context.Context, in CreatePeerInput) (PeerView, error) {
	return s.save(ctx, false, "", in.Name, in.BaseURL, in.AuthToken, pick(in.Enabled, true), in.Tags, time.Time{})
}
func (s *Store) Update(ctx context.Context, id string, in UpdatePeerInput) (PeerView, error) {
	ex, err := s.GetCredentials(ctx, id)
	if err != nil {
		return PeerView{}, err
	}
	return s.save(ctx, true, id, pick(in.Name, ex.Name), pick(in.BaseURL, ex.BaseURL), pick(in.AuthToken, ex.AuthToken), pick(in.Enabled, ex.Enabled), pick(in.Tags, ex.Tags), ex.CreatedAt)
}
func (s *Store) save(ctx context.Context, upd bool, id, rawName, rawURL, rawToken string, enabled bool, rawTags []string, createdAt time.Time) (PeerView, error) {
	if s == nil || s.db == nil {
		return PeerView{}, errors.New("federation: store unavailable")
	}
	name, baseURL, token, tags, err := validatePeer(rawName, rawURL, rawToken, rawTags, s.opts.AllowInsecureHTTP)
	if err != nil {
		return PeerView{}, err
	}
	now := s.opts.Now().UTC().Truncate(time.Second)
	tagsJSON, _ := json.Marshal(tags)
	if !upd {
		id, createdAt = rand.Text(), now
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO federation_peers (id,name,base_url,auth_token,enabled,tags,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name,base_url=excluded.base_url,auth_token=excluded.auth_token,enabled=excluded.enabled,tags=excluded.tags,updated_at=excluded.updated_at`,
		id, name, baseURL, token, enabled, string(tagsJSON), createdAt.Unix(), now.Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return PeerView{}, ErrConflict
		}
		return PeerView{}, fmt.Errorf("federation: save peer: %w", err)
	}
	return PeerView{ID: id, Name: name, BaseURL: baseURL, HasToken: token != "", Enabled: enabled, Tags: tags, CreatedAt: createdAt, UpdatedAt: now}, nil
}
func (s *Store) Get(ctx context.Context, id string) (PeerView, error) {
	c, err := s.GetCredentials(ctx, id)
	return c.PeerView, err
}
func (s *Store) GetCredentials(ctx context.Context, id string) (PeerCredentials, error) {
	list, err := s.queryPeers(ctx, " WHERE id=?", id)
	if err == nil && len(list) > 0 {
		return list[0], nil
	}
	if err == nil {
		err = ErrNotFound
	}
	return PeerCredentials{}, err
}
func (s *Store) List(ctx context.Context) ([]PeerView, error) {
	creds, err := s.queryPeers(ctx, "")
	out := make([]PeerView, len(creds))
	for i, c := range creds {
		out[i] = c.PeerView
	}
	return out, err
}
func (s *Store) ListEnabledCredentials(ctx context.Context) ([]PeerCredentials, error) {
	return s.queryPeers(ctx, " WHERE enabled=1")
}
func (s *Store) queryPeers(ctx context.Context, where string, args ...any) ([]PeerCredentials, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("federation: store unavailable")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,base_url,auth_token,enabled,tags,created_at,updated_at FROM federation_peers`+where+` ORDER BY name COLLATE BINARY ASC, id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("federation: query peers: %w", err)
	}
	defer rows.Close()
	out := []PeerCredentials{}
	for rows.Next() {
		var c PeerCredentials
		var tagsRaw string
		var cr, up int64
		if err := rows.Scan(&c.ID, &c.Name, &c.BaseURL, &c.AuthToken, &c.Enabled, &tagsRaw, &cr, &up); err != nil {
			return nil, fmt.Errorf("federation: scan peer: %w", err)
		}
		c.Tags = []string{}
		_ = json.Unmarshal([]byte(tagsRaw), &c.Tags)
		c.HasToken, c.CreatedAt, c.UpdatedAt = c.AuthToken != "", time.Unix(cr, 0).UTC(), time.Unix(up, 0).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}
func (s *Store) Delete(ctx context.Context, id string) error {
	if s == nil || s.db == nil {
		return errors.New("federation: store unavailable")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM federation_peers WHERE id=?`, id)
	if err != nil {
		return fmt.Errorf("federation: delete peer: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
func validatePeer(rawName, rawURL, rawToken string, rawTags []string, allowInsecure bool) (string, string, string, []string, error) {
	name, token := strings.TrimSpace(rawName), strings.TrimSpace(rawToken)
	if hasControlChar(rawName) || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > MaxNameLen {
		return "", "", "", nil, fmt.Errorf("%w: name must be 1-%d non-control characters", ErrInvalidInput, MaxNameLen)
	}
	baseURL, err := ValidateBaseURL(rawURL, allowInsecure)
	if err != nil {
		return "", "", "", nil, err
	}
	if hasControlChar(rawToken) || len(token) > MaxTokenLen {
		return "", "", "", nil, fmt.Errorf("%w: authToken is invalid", ErrInvalidInput)
	}
	tags := append([]string{}, rawTags...)
	return name, baseURL, token, tags, nil
}
func pick[T any](p *T, cur T) T {
	if p != nil {
		return *p
	}
	return cur
}
func isCtrl(r rune) bool           { return r < 0x20 || r == 0x7f }
func hasControlChar(s string) bool { return strings.IndexFunc(s, isCtrl) >= 0 }
