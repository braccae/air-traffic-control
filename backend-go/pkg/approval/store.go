// Package approval implements a SQLite-backed high-risk change approval workflow paired with pkg/auth RBAC.
package approval

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"air-traffic-control/backend/pkg/auth"
	_ "modernc.org/sqlite"
)

type RiskLevel string
type Status string

const (
	RiskLow, RiskMedium, RiskHigh, RiskCritical                                    RiskLevel = "low", "medium", "high", "critical"
	StatusPending, StatusApproved, StatusRejected, StatusCancelled, StatusExpired  Status    = "pending", "approved", "rejected", "cancelled", "expired"
	EventCreated, EventApproved, EventRejected, EventCancelled, EventPolicyUpdated           = "created", "approved", "rejected", "cancelled", "policy_updated"
	MinTTLSeconds, MaxTTLSeconds, DefaultTTLSeconds                                          = 60, 604800, 3600
)

var (
	ErrValidation   = errors.New("validation error")
	ErrUnauthorized = errors.New("authentication required")
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("approval request not found")
	ErrConflict     = errors.New("approval request is no longer pending")
	ErrExpired      = fmt.Errorf("%w: request expired", ErrConflict)
)

type validationError struct{ msg string }

func (e validationError) Error() string { return e.msg }
func (e validationError) Unwrap() error { return ErrValidation }

// Request is one persisted approval workflow item.
type Request struct {
	ID            string     `json:"id"`
	Kind          string     `json:"kind"`
	Title         string     `json:"title"`
	TargetHost    string     `json:"targetHost,omitempty"`
	Action        string     `json:"action"`
	PayloadJSON   string     `json:"payloadJSON,omitempty"`
	RiskLevel     RiskLevel  `json:"riskLevel"`
	Status        Status     `json:"status"`
	RequestedBy   string     `json:"requestedBy"`
	RequestedRole auth.Role  `json:"requestedRole"`
	DecidedBy     string     `json:"decidedBy,omitempty"`
	DecidedRole   auth.Role  `json:"decidedRole,omitempty"`
	DecisionNote  string     `json:"decisionNote,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	DecidedAt     *time.Time `json:"decidedAt,omitempty"`
}
type Policy struct {
	RequireApprovalForHighRisk bool     `json:"requireApprovalForHighRisk"`
	RequireSecondApprover      bool     `json:"requireSecondApprover"`
	DefaultTTLSeconds          int      `json:"defaultTTLSeconds"`
	AllowedApproverRoles       []string `json:"allowedApproverRoles"`
}
type CreateInput struct {
	Kind       string          `json:"kind"`
	Title      string          `json:"title"`
	TargetHost string          `json:"targetHost"`
	Action     string          `json:"action"`
	Payload    json.RawMessage `json:"payload"`
	RiskLevel  RiskLevel       `json:"riskLevel"`
	TTLSeconds *int            `json:"ttlSeconds"`
}
type ListFilter struct {
	Status                  Status
	RequestedBy, TargetHost string
	Limit                   int
}
type AuditEvent struct {
	Event     string    `json:"event"`
	RequestID string    `json:"requestId,omitempty"`
	Status    Status    `json:"status,omitempty"`
	Actor     string    `json:"actor"`
	ActorRole auth.Role `json:"actorRole"`
	Note      string    `json:"note,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}
type StoreOptions struct {
	Now     func() time.Time
	OnEvent func(ctx context.Context, ev AuditEvent)
}
type Store struct {
	db      *sql.DB
	now     func() time.Time
	onEvent func(ctx context.Context, ev AuditEvent)
}

const schemaSQL = `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS approval_requests (id TEXT PRIMARY KEY, kind TEXT NOT NULL, title TEXT NOT NULL, target_host TEXT NOT NULL DEFAULT '', action TEXT NOT NULL, payload_json TEXT NOT NULL DEFAULT '', risk_level TEXT NOT NULL, status TEXT NOT NULL, requested_by TEXT NOT NULL, requested_role TEXT NOT NULL, decided_by TEXT NOT NULL DEFAULT '', decided_role TEXT NOT NULL DEFAULT '', decision_note TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, decided_at INTEGER);
CREATE INDEX IF NOT EXISTS approval_requests_status_created ON approval_requests (status, created_at DESC); CREATE INDEX IF NOT EXISTS approval_requests_expires ON approval_requests (status, expires_at);
CREATE TABLE IF NOT EXISTS approval_policy (id INTEGER PRIMARY KEY CHECK (id=1), require_approval_for_high_risk INTEGER NOT NULL, require_second_approver INTEGER NOT NULL, default_ttl_seconds INTEGER NOT NULL, allowed_approver_roles TEXT NOT NULL);
INSERT OR IGNORE INTO approval_policy VALUES (1, 1, 1, 3600, '["admin"]');`
const selectReqSQL = `SELECT id, kind, title, target_host, action, payload_json, risk_level, status, requested_by, requested_role, decided_by, decided_role, decision_note, created_at, expires_at, decided_at FROM approval_requests`

func (p Policy) RequiresApproval(r RiskLevel) bool {
	return p.RequireApprovalForHighRisk && (r == RiskHigh || r == RiskCritical)
}
func (p Policy) AllowsRole(r auth.Role) bool {
	return r.Valid() && slices.Contains(p.AllowedApproverRoles, string(r))
}
func validActor(p auth.Principal) bool { return strings.TrimSpace(p.Username) != "" && p.Role.Valid() }

// OpenStore opens (creating with 0600 permissions) the SQLite database in WAL mode.
func OpenStore(dbPath string, opts StoreOptions) (*Store, error) {
	if dbPath = strings.TrimSpace(dbPath); dbPath == "" {
		return nil, validationError{"database path is required"}
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, err
		}
		if f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
			return nil, err
		} else if _ = f.Close(); os.Chmod(dbPath, 0o600) != nil {
			return nil, errors.New("approval: chmod db file failed")
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{db: db, now: opts.Now, onEvent: opts.OnEvent}, nil
}

func (s *Store) Close() error {
	if s != nil && s.db != nil {
		return s.db.Close()
	}
	return nil
}
func (s *Store) GetPolicy(ctx context.Context) (Policy, error) { return loadPolicy(ctx, s.db) }
func (s *Store) emit(ctx context.Context, ev AuditEvent) {
	if s.onEvent != nil {
		s.onEvent(ctx, ev)
	}
}
func ValidatePolicy(p Policy) (Policy, error) {
	if p.DefaultTTLSeconds < MinTTLSeconds || p.DefaultTTLSeconds > MaxTTLSeconds {
		return Policy{}, validationError{"defaultTTLSeconds must be between 60 and 604800"}
	}
	roles := make([]string, 0, len(p.AllowedApproverRoles))
	for _, raw := range p.AllowedApproverRoles {
		r, ok := auth.ParseRole(raw)
		if !ok {
			return Policy{}, validationError{"allowedApproverRoles must contain only admin, operator, or viewer"}
		}
		if rs := string(r); !slices.Contains(roles, rs) {
			roles = append(roles, rs)
		}
	}
	if len(roles) == 0 {
		return Policy{}, validationError{"allowedApproverRoles must contain at least one valid role"}
	}
	p.AllowedApproverRoles = roles
	return p, nil
}
func (s *Store) UpdatePolicy(ctx context.Context, p Policy, actor auth.Principal) (Policy, error) {
	if !validActor(actor) {
		return Policy{}, ErrUnauthorized
	}
	if actor.Role != auth.RoleAdmin {
		return Policy{}, ErrForbidden
	}
	norm, err := ValidatePolicy(p)
	if err != nil {
		return Policy{}, err
	}
	rolesJSON, _ := json.Marshal(norm.AllowedApproverRoles)
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_policy SET require_approval_for_high_risk=?, require_second_approver=?, default_ttl_seconds=?, allowed_approver_roles=? WHERE id=1`,
		norm.RequireApprovalForHighRisk, norm.RequireSecondApprover, norm.DefaultTTLSeconds, string(rolesJSON)); err != nil {
		return Policy{}, err
	}
	s.emit(ctx, AuditEvent{Event: EventPolicyUpdated, Actor: strings.TrimSpace(actor.Username), ActorRole: actor.Role, Timestamp: s.now().UTC()})
	return norm, nil
}
func (s *Store) Create(ctx context.Context, in CreateInput, actor auth.Principal) (Request, error) {
	in.Kind, in.Title, in.Action, in.TargetHost = strings.TrimSpace(in.Kind), strings.TrimSpace(in.Title), strings.TrimSpace(in.Action), strings.TrimSpace(in.TargetHost)
	payload := strings.TrimSpace(string(in.Payload))
	if payload == "null" {
		payload = ""
	}
	switch {
	case !validActor(actor):
		return Request{}, ErrUnauthorized
	case !actor.Role.AtLeast(auth.RoleOperator):
		return Request{}, ErrForbidden
	case in.Kind == "" || utf8.RuneCountInString(in.Kind) > 64 || in.Title == "" || utf8.RuneCountInString(in.Title) > 200 || in.Action == "" || utf8.RuneCountInString(in.Action) > 128 || utf8.RuneCountInString(in.TargetHost) > 253:
		return Request{}, validationError{"invalid kind, title, action, or targetHost"}
	case !slices.Contains([]RiskLevel{RiskLow, RiskMedium, RiskHigh, RiskCritical}, in.RiskLevel):
		return Request{}, validationError{"riskLevel must be low, medium, high, or critical"}
	case len(payload) > 8192 || (payload != "" && !json.Valid([]byte(payload))):
		return Request{}, validationError{"payload must be valid JSON within size limit"}
	case in.TTLSeconds != nil && (*in.TTLSeconds < MinTTLSeconds || *in.TTLSeconds > MaxTTLSeconds):
		return Request{}, validationError{"ttlSeconds must be between 60 and 604800"}
	}
	pol, err := loadPolicy(ctx, s.db)
	if err != nil {
		return Request{}, err
	}
	ttlSec := pol.DefaultTTLSeconds
	if in.TTLSeconds != nil {
		ttlSec = *in.TTLSeconds
	}
	var rawID [16]byte
	_, _ = rand.Read(rawID[:])
	now := s.now().UTC()
	req := Request{ID: "apr_" + hex.EncodeToString(rawID[:]), Kind: in.Kind, Title: in.Title, TargetHost: in.TargetHost, Action: in.Action, PayloadJSON: payload, RiskLevel: in.RiskLevel, Status: StatusPending, RequestedBy: strings.TrimSpace(actor.Username), RequestedRole: actor.Role, CreatedAt: now, ExpiresAt: now.Add(time.Duration(ttlSec) * time.Second)}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO approval_requests (id, kind, title, target_host, action, payload_json, risk_level, status, requested_by, requested_role, created_at, expires_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		req.ID, req.Kind, req.Title, req.TargetHost, req.Action, req.PayloadJSON, string(req.RiskLevel), string(req.Status), req.RequestedBy, string(req.RequestedRole), req.CreatedAt.UnixNano(), req.ExpiresAt.UnixNano()); err != nil {
		return Request{}, err
	}
	s.emit(ctx, AuditEvent{Event: EventCreated, RequestID: req.ID, Status: req.Status, Actor: req.RequestedBy, ActorRole: req.RequestedRole, Timestamp: req.CreatedAt})
	return req, nil
}

func (s *Store) Get(ctx context.Context, id string) (Request, error) {
	if id = strings.TrimSpace(id); id == "" {
		return Request{}, ErrNotFound
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_requests SET status='expired' WHERE id=? AND status='pending' AND expires_at<=?`, id, s.now().UTC().UnixNano()); err != nil {
		return Request{}, err
	}
	return scanRequest(s.db.QueryRowContext(ctx, selectReqSQL+` WHERE id=?`, id))
}

func (s *Store) List(ctx context.Context, f ListFilter) ([]Request, error) {
	if f.Status != "" && !slices.Contains([]Status{StatusPending, StatusApproved, StatusRejected, StatusCancelled, StatusExpired}, f.Status) {
		return nil, validationError{"invalid status filter"}
	}
	limit := 50
	if f.Limit > 0 {
		limit = min(f.Limit, 500)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_requests SET status='expired' WHERE status='pending' AND expires_at<=?`, s.now().UTC().UnixNano()); err != nil {
		return nil, err
	}
	st, rb, th := string(f.Status), strings.TrimSpace(f.RequestedBy), strings.TrimSpace(f.TargetHost)
	rows, err := s.db.QueryContext(ctx, selectReqSQL+` WHERE (?='' OR status=?) AND (?='' OR requested_by=?) AND (?='' OR target_host=?) ORDER BY created_at DESC, id DESC LIMIT ?`, st, st, rb, rb, th, th, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Request{}
	for rows.Next() {
		if req, err := scanRequest(rows); err != nil {
			return nil, err
		} else {
			out = append(out, req)
		}
	}
	return out, rows.Err()
}

func (s *Store) Approve(ctx context.Context, id, note string, a auth.Principal) (Request, error) {
	return s.decide(ctx, id, StatusApproved, note, a)
}
func (s *Store) Reject(ctx context.Context, id, note string, a auth.Principal) (Request, error) {
	return s.decide(ctx, id, StatusRejected, note, a)
}
func (s *Store) Cancel(ctx context.Context, id, note string, a auth.Principal) (Request, error) {
	return s.decide(ctx, id, StatusCancelled, note, a)
}

func (s *Store) decide(ctx context.Context, id string, target Status, note string, actor auth.Principal) (Request, error) {
	note, id = strings.TrimSpace(note), strings.TrimSpace(id)
	switch {
	case !validActor(actor):
		return Request{}, ErrUnauthorized
	case utf8.RuneCountInString(note) > 500:
		return Request{}, validationError{"note exceeds maximum length"}
	case id == "":
		return Request{}, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, err
	}
	defer func() { _ = tx.Rollback() }()
	pol, err := loadPolicy(ctx, tx)
	if err != nil {
		return Request{}, err
	}
	if (target == StatusApproved || target == StatusRejected) && !pol.AllowsRole(actor.Role) {
		return Request{}, ErrForbidden
	}
	req, err := scanRequest(tx.QueryRowContext(ctx, selectReqSQL+` WHERE id=?`, id))
	if err != nil {
		return Request{}, err
	}
	actorName := strings.TrimSpace(actor.Username)
	if target == StatusCancelled && actorName != req.RequestedBy && actor.Role != auth.RoleAdmin {
		return Request{}, ErrForbidden
	}
	now := s.now().UTC()
	if req.Status != StatusPending {
		return Request{}, ErrConflict
	}
	if !now.Before(req.ExpiresAt) {
		if _, err := tx.ExecContext(ctx, `UPDATE approval_requests SET status='expired' WHERE id=? AND status='pending'`, req.ID); err != nil {
			return Request{}, err
		}
		if err := tx.Commit(); err != nil {
			return Request{}, err
		}
		return Request{}, ErrExpired
	}
	if target == StatusApproved && pol.RequireSecondApprover && actorName == req.RequestedBy {
		return Request{}, ErrForbidden
	}
	res, err := tx.ExecContext(ctx, `UPDATE approval_requests SET status=?, decided_by=?, decided_role=?, decision_note=?, decided_at=? WHERE id=? AND status='pending'`,
		string(target), actorName, string(actor.Role), note, now.UnixNano(), req.ID)
	if err != nil {
		return Request{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Request{}, ErrConflict
	}
	if err := tx.Commit(); err != nil {
		return Request{}, err
	}
	req.Status, req.DecidedBy, req.DecidedRole, req.DecisionNote, req.DecidedAt = target, actorName, actor.Role, note, &now
	s.emit(ctx, AuditEvent{Event: string(target), RequestID: req.ID, Status: req.Status, Actor: req.DecidedBy, ActorRole: req.DecidedRole, Note: note, Timestamp: now})
	return req, nil
}

func scanRequest(row interface{ Scan(...any) error }) (Request, error) {
	var r Request
	var cNs, eNs int64
	var dNs sql.NullInt64
	if err := row.Scan(&r.ID, &r.Kind, &r.Title, &r.TargetHost, &r.Action, &r.PayloadJSON, &r.RiskLevel, &r.Status, &r.RequestedBy, &r.RequestedRole, &r.DecidedBy, &r.DecidedRole, &r.DecisionNote, &cNs, &eNs, &dNs); errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	} else if err != nil {
		return Request{}, err
	}
	r.CreatedAt, r.ExpiresAt = time.Unix(0, cNs).UTC(), time.Unix(0, eNs).UTC()
	if dNs.Valid {
		t := time.Unix(0, dNs.Int64).UTC()
		r.DecidedAt = &t
	}
	return r, nil
}

func loadPolicy(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (Policy, error) {
	var p Policy
	var rolesRaw string
	if err := q.QueryRowContext(ctx, `SELECT require_approval_for_high_risk, require_second_approver, default_ttl_seconds, allowed_approver_roles FROM approval_policy WHERE id=1`).Scan(&p.RequireApprovalForHighRisk, &p.RequireSecondApprover, &p.DefaultTTLSeconds, &rolesRaw); err != nil {
		return Policy{}, err
	}
	return p, json.Unmarshal([]byte(rolesRaw), &p.AllowedApproverRoles)
}
