package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Audit event names. Keep them stable: operators grep the JSONL trail.
const (
	AuditSessionOpened      = "session.opened"
	AuditSessionClosed      = "session.closed"
	AuditSessionRejected    = "session.rejected"
	AuditExec               = "exec"
	AuditFileRead           = "file.read"
	AuditFileWrite          = "file.write"
	AuditCertificateIssued  = "certificate.issued"
	AuditCertificateRevoked = "certificate.revoked"
	AuditEnrollmentCreated  = "enrollment.created"
	AuditRequestDenied      = "request.denied"
)

// AuditEvent is one line of the agent audit trail.
type AuditEvent struct {
	Time       time.Time `json:"time"`
	Event      string    `json:"event"`
	HostID     string    `json:"hostId,omitempty"`
	RequestID  string    `json:"requestId,omitempty"`
	Operation  string    `json:"operation,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	ExitCode   int       `json:"exitCode,omitempty"`
	Error      string    `json:"error,omitempty"`
	DurationMS int64     `json:"durationMs,omitempty"`
	RemoteAddr string    `json:"remoteAddr,omitempty"`
}

// AuditLogger records agent actions. Implementations must be safe for
// concurrent use.
type AuditLogger interface {
	Log(event AuditEvent) error
	Close() error
}

// JSONLAuditLog appends one JSON object per line to a file. The file is
// created with mode 0600.
type JSONLAuditLog struct {
	mu   sync.Mutex
	path string
	file *os.File
}

var _ AuditLogger = (*JSONLAuditLog)(nil)

// OpenJSONLAuditLog opens (or creates) the audit trail at path.
func OpenJSONLAuditLog(path string) (*JSONLAuditLog, error) {
	if path == "" {
		return nil, fmt.Errorf("agent: audit log path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("agent: create audit log directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("agent: open audit log %s: %w", path, err)
	}
	return &JSONLAuditLog{path: path, file: file}, nil
}

// Log appends one event and flushes it so a crash cannot hide recent actions.
func (l *JSONLAuditLog) Log(event AuditEvent) error {
	if l == nil {
		return nil
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	} else {
		event.Time = event.Time.UTC()
	}
	line, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("agent: marshal audit event: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return fmt.Errorf("agent: audit log is closed")
	}
	if _, err := l.file.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("agent: write audit event: %w", err)
	}
	if err := l.file.Sync(); err != nil {
		return fmt.Errorf("agent: sync audit event: %w", err)
	}
	return nil
}

// Path returns the audit file location.
func (l *JSONLAuditLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Close closes the audit file. It is idempotent.
func (l *JSONLAuditLog) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
