// Package agent implements ATC's opt-in reverse agent transport: a small
// agent daemon on a managed host dials out to ATC over mTLS gRPC, and ATC
// multiplexes command execution and file operations over that single stream.
//
// The transport exists for hosts where SSH is unwanted. It is opt-in per host
// and SSH stays the default; see docs/agent-daemon.md and the deliberate
// exception documented in AGENTS.md.
package agent

import (
	"fmt"
	"net"
	"strings"
	"time"
)

// Defaults applied by Config.withDefaults when a field is zero.
const (
	DefaultServerName          = "atc-agent"
	DefaultCertificateTTL      = 24 * time.Hour
	DefaultEnrollmentTokenTTL  = time.Hour
	DefaultMaxInflight         = 4
	DefaultRequestsPerMinute   = 120
	DefaultExecTimeout         = 60 * time.Second
	DefaultMaxOutputBytes      = 1 << 20 // 1 MiB
	DefaultHeartbeatInterval   = 30 * time.Second
	DefaultHandshakeTimeout    = 10 * time.Second
	DefaultShutdownGracePeriod = 5 * time.Second
	DefaultMaxMessageBytes     = 8 << 20 // 8 MiB
)

// Config configures the ATC-side agent gRPC server.
type Config struct {
	// Listen is the TCP address the agent gRPC server binds, e.g. ":18091"
	// or "10.99.0.1:18091" for the ATC end of a WireGuard link. Required.
	Listen string
	// CADir holds the ATC agent CA, its state (issued/revoked), and
	// enrollment tokens. Required.
	CADir string
	// ServerName is the TLS name agents verify ATC against. It is placed in
	// the server certificate's DNS SANs together with localhost.
	ServerName string
	// CertificateTTL bounds the lifetime of issued per-host certificates.
	CertificateTTL time.Duration
	// EnrollmentTokenTTL bounds the lifetime of one-time enrollment tokens.
	EnrollmentTokenTTL time.Duration
	// MaxInflight caps concurrent requests per agent session.
	MaxInflight int
	// RequestsPerMinute caps request starts per agent session.
	RequestsPerMinute int
	// AuditLogPath is the JSONL audit trail for agent actions. Required:
	// every agent action is recorded.
	AuditLogPath string
	// ExecTimeout is the default command timeout when a request omits one.
	ExecTimeout time.Duration
	// MaxOutputBytes caps captured command output per exec request.
	MaxOutputBytes int64
	// HeartbeatInterval is advertised to agents in ServerHello.
	HeartbeatInterval time.Duration
	// HandshakeTimeout bounds the initial stream handshake.
	HandshakeTimeout time.Duration
	// RenewalLead is how long before certificate expiry ATC pushes a renewed
	// certificate. Zero renews at half of the remaining lifetime.
	RenewalLead time.Duration
}

// WithDefaults returns a copy with zero fields filled from the package
// defaults. Listen, CADir and AuditLogPath have no defaults.
func (c Config) WithDefaults() Config {
	if strings.TrimSpace(c.ServerName) == "" {
		c.ServerName = DefaultServerName
	}
	if c.CertificateTTL <= 0 {
		c.CertificateTTL = DefaultCertificateTTL
	}
	if c.EnrollmentTokenTTL <= 0 {
		c.EnrollmentTokenTTL = DefaultEnrollmentTokenTTL
	}
	if c.MaxInflight <= 0 {
		c.MaxInflight = DefaultMaxInflight
	}
	if c.RequestsPerMinute <= 0 {
		c.RequestsPerMinute = DefaultRequestsPerMinute
	}
	if c.ExecTimeout <= 0 {
		c.ExecTimeout = DefaultExecTimeout
	}
	if c.MaxOutputBytes <= 0 {
		c.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if c.HandshakeTimeout <= 0 {
		c.HandshakeTimeout = DefaultHandshakeTimeout
	}
	return c
}

// Validate checks the required fields and rejects unusable values.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Listen) == "" {
		return fmt.Errorf("agent: listen address is required")
	}
	if _, _, err := net.SplitHostPort(strings.TrimSpace(c.Listen)); err != nil {
		return fmt.Errorf("agent: invalid listen address %q: %w", c.Listen, err)
	}
	if strings.TrimSpace(c.CADir) == "" {
		return fmt.Errorf("agent: CA directory is required")
	}
	if strings.TrimSpace(c.AuditLogPath) == "" {
		return fmt.Errorf("agent: audit log path is required")
	}
	if c.CertificateTTL < time.Minute {
		return fmt.Errorf("agent: certificate TTL %s is too short (minimum 1m)", c.CertificateTTL)
	}
	if c.MaxInflight < 1 {
		return fmt.Errorf("agent: max inflight requests must be at least 1")
	}
	if c.RequestsPerMinute < 1 {
		return fmt.Errorf("agent: requests per minute must be at least 1")
	}
	if c.MaxOutputBytes < 1024 {
		return fmt.Errorf("agent: max output bytes must be at least 1024")
	}
	return nil
}
