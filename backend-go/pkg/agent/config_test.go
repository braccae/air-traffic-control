package agent_test

import (
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/agent"
)

// validAgentConfig is the smallest configuration Validate accepts: every
// required field set and every bounded field at its documented minimum.
func validAgentConfig() agent.Config {
	return agent.Config{
		Listen:             "127.0.0.1:18091",
		CADir:              "/var/lib/atc-agent/ca",
		AuditLogPath:       "/var/log/atc-agent/audit.jsonl",
		ServerName:         "atc-agent",
		CertificateTTL:     time.Minute,
		EnrollmentTokenTTL: time.Minute,
		MaxInflight:        1,
		RequestsPerMinute:  1,
		MaxOutputBytes:     1024,
	}
}

func TestConfigWithDefaultsFillsEveryZeroField(t *testing.T) {
	got := agent.Config{}.WithDefaults()

	checks := []struct {
		field string
		got   any
		want  any
	}{
		{"ServerName", got.ServerName, agent.DefaultServerName},
		{"CertificateTTL", got.CertificateTTL, agent.DefaultCertificateTTL},
		{"EnrollmentTokenTTL", got.EnrollmentTokenTTL, agent.DefaultEnrollmentTokenTTL},
		{"MaxInflight", got.MaxInflight, agent.DefaultMaxInflight},
		{"RequestsPerMinute", got.RequestsPerMinute, agent.DefaultRequestsPerMinute},
		{"ExecTimeout", got.ExecTimeout, agent.DefaultExecTimeout},
		{"MaxOutputBytes", got.MaxOutputBytes, int64(agent.DefaultMaxOutputBytes)},
		{"HeartbeatInterval", got.HeartbeatInterval, agent.DefaultHeartbeatInterval},
		{"HandshakeTimeout", got.HandshakeTimeout, agent.DefaultHandshakeTimeout},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want the default %v", c.field, c.got, c.want)
		}
	}
	// Listen, CADir and AuditLogPath are required and deliberately undefaulted.
	if got.Listen != "" || got.CADir != "" || got.AuditLogPath != "" {
		t.Errorf("required fields gained defaults: %+v", got)
	}
	// RenewalLead has no default: zero keeps the half-lifetime renewal rule.
	if got.RenewalLead != 0 {
		t.Errorf("RenewalLead = %s, want 0", got.RenewalLead)
	}

	// A whitespace-only server name counts as unset.
	if padded := (agent.Config{ServerName: "   "}).WithDefaults(); padded.ServerName != agent.DefaultServerName {
		t.Errorf("whitespace ServerName = %q, want the default", padded.ServerName)
	}
}

func TestConfigWithDefaultsPreservesExplicitValues(t *testing.T) {
	cfg := agent.Config{
		Listen:             "10.99.0.1:18091",
		CADir:              "/srv/ca",
		AuditLogPath:       "/srv/audit.jsonl",
		ServerName:         "custom-agent",
		CertificateTTL:     2 * time.Hour,
		EnrollmentTokenTTL: 30 * time.Minute,
		MaxInflight:        9,
		RequestsPerMinute:  240,
		ExecTimeout:        5 * time.Minute,
		MaxOutputBytes:     2 << 20,
		HeartbeatInterval:  15 * time.Second,
		HandshakeTimeout:   7 * time.Second,
		RenewalLead:        10 * time.Minute,
	}
	if got := cfg.WithDefaults(); got != cfg {
		t.Errorf("WithDefaults changed explicit values:\n got %+v\nwant %+v", got, cfg)
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*agent.Config)
		want   string // "" means Validate must accept the config
	}{
		{name: "valid", mutate: nil},
		{
			name: "valid with padded listen address",
			mutate: func(c *agent.Config) {
				c.Listen = "  127.0.0.1:18091  "
			},
		},
		{
			name:   "empty listen",
			mutate: func(c *agent.Config) { c.Listen = "  " },
			want:   "listen address is required",
		},
		{
			name:   "listen without a port",
			mutate: func(c *agent.Config) { c.Listen = "127.0.0.1" },
			want:   "invalid listen address",
		},
		{
			name:   "empty CA directory",
			mutate: func(c *agent.Config) { c.CADir = "\t" },
			want:   "CA directory is required",
		},
		{
			name:   "empty audit log path",
			mutate: func(c *agent.Config) { c.AuditLogPath = "" },
			want:   "audit log path is required",
		},
		{
			name:   "certificate TTL below one minute",
			mutate: func(c *agent.Config) { c.CertificateTTL = time.Minute - time.Nanosecond },
			want:   "certificate TTL",
		},
		{
			name:   "zero max inflight",
			mutate: func(c *agent.Config) { c.MaxInflight = 0 },
			want:   "max inflight requests must be at least 1",
		},
		{
			name:   "negative max inflight",
			mutate: func(c *agent.Config) { c.MaxInflight = -3 },
			want:   "max inflight requests must be at least 1",
		},
		{
			name:   "zero requests per minute",
			mutate: func(c *agent.Config) { c.RequestsPerMinute = 0 },
			want:   "requests per minute must be at least 1",
		},
		{
			name:   "max output below one KiB",
			mutate: func(c *agent.Config) { c.MaxOutputBytes = 1023 },
			want:   "max output bytes must be at least 1024",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validAgentConfig()
			if tt.mutate != nil {
				tt.mutate(&cfg)
			}
			err := cfg.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want an error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}
