package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EnrollmentRecord is the persisted metadata of a one-time enrollment token.
// Only the token hash is stored; the plaintext token is returned to the
// operator once, at creation time.
type EnrollmentRecord struct {
	HostID    string     `json:"hostId"`
	TokenHash string     `json:"tokenHash"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt time.Time  `json:"expiresAt"`
	UsedAt    *time.Time `json:"usedAt,omitempty"`
}

// EnrollmentStore mints and consumes one-time agent enrollment tokens.
type EnrollmentStore interface {
	Create(ctx context.Context, hostID string, ttl time.Duration) (token string, record EnrollmentRecord, err error)
	Consume(ctx context.Context, token string) (hostID string, err error)
}

type enrollmentState struct {
	Tokens map[string]EnrollmentRecord `json:"tokens"`
}

// FileEnrollmentStore persists hashed enrollment tokens to a JSON file with
// mode 0600. Tokens are single use and expire.
type FileEnrollmentStore struct {
	path string
	mu   sync.Mutex
	data enrollmentState
	now  func() time.Time
}

var _ EnrollmentStore = (*FileEnrollmentStore)(nil)

// OpenFileEnrollmentStore loads (or initializes) the store at path.
func OpenFileEnrollmentStore(path string) (*FileEnrollmentStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("agent: enrollment store path is required")
	}
	s := &FileEnrollmentStore{
		path: path,
		data: enrollmentState{Tokens: map[string]EnrollmentRecord{}},
		now:  time.Now,
	}
	raw, ok, err := readFileIfExists(path)
	if err != nil {
		return nil, err
	}
	if ok {
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("agent: parse enrollment store %s: %w", path, err)
		}
		if s.data.Tokens == nil {
			s.data.Tokens = map[string]EnrollmentRecord{}
		}
	}
	return s, nil
}

func (s *FileEnrollmentStore) saveLocked() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("agent: marshal enrollment store: %w", err)
	}
	return writeFileAtomic(s.path, raw, 0o600)
}

// Create mints a new token for hostID. The plaintext token is returned once
// and never persisted.
func (s *FileEnrollmentStore) Create(ctx context.Context, hostID string, ttl time.Duration) (string, EnrollmentRecord, error) {
	if err := ctx.Err(); err != nil {
		return "", EnrollmentRecord{}, err
	}
	hostID = strings.TrimSpace(hostID)
	if !hostIDPattern.MatchString(hostID) {
		return "", EnrollmentRecord{}, fmt.Errorf("agent: enrollment: invalid host ID %q", hostID)
	}
	if ttl <= 0 {
		ttl = DefaultEnrollmentTokenTTL
	}
	token, err := randomToken(32)
	if err != nil {
		return "", EnrollmentRecord{}, err
	}
	rec := EnrollmentRecord{
		HostID:    hostID,
		TokenHash: hashToken(token),
		CreatedAt: s.now(),
		ExpiresAt: s.now().Add(ttl),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// Drop expired records so the file does not grow without bound.
	for hash, existing := range s.data.Tokens {
		if s.now().After(existing.ExpiresAt) {
			delete(s.data.Tokens, hash)
		}
	}
	s.data.Tokens[rec.TokenHash] = rec
	if err := s.saveLocked(); err != nil {
		return "", EnrollmentRecord{}, err
	}
	return token, rec, nil
}

// Consume validates and burns a token, returning the host it was minted for.
// Unknown, expired and already used tokens share one error so callers learn
// nothing about which case applied.
func (s *FileEnrollmentStore) Consume(ctx context.Context, token string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ErrEnrollmentTokenInvalid
	}
	hash := hashToken(token)

	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.data.Tokens[hash]
	if !ok {
		return "", ErrEnrollmentTokenInvalid
	}
	if rec.UsedAt != nil || s.now().After(rec.ExpiresAt) {
		return "", ErrEnrollmentTokenInvalid
	}
	now := s.now()
	rec.UsedAt = &now
	s.data.Tokens[hash] = rec
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return rec.HostID, nil
}

// EnrollmentPath is the conventional location of the enrollment store inside
// the CA directory.
func EnrollmentPath(caDir string) string {
	return filepath.Join(caDir, "enrollment.json")
}
