package agent

import (
	"os"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/agent"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// Settings field names for the connection/agent datacenter page.
const (
	FieldEnabled                   = "enabled"
	FieldListenAddress             = "listenAddress"
	FieldServerName                = "serverName"
	FieldCADirectory               = "caDirectory"
	FieldCertificateTTLHours       = "certificateTtlHours"
	FieldEnrollmentTokenTTLMinutes = "enrollmentTokenTtlMinutes"
	FieldMaxInflight               = "maxInflightRequests"
	FieldRequestsPerMinute         = "requestsPerMinute"
	FieldAuditLogPath              = "auditLogPath"
	FieldExecTimeoutSeconds        = "execTimeoutSeconds"
	FieldMaxOutputBytes            = "maxOutputBytes"
)

// Defaults for the agent transport settings.
const (
	DefaultEnabled                   = false
	DefaultListenAddress             = "127.0.0.1:18091"
	DefaultServerName                = agent.DefaultServerName
	DefaultCADirectory               = "data/agent-ca"
	DefaultCertificateTTLHours       = 24
	DefaultEnrollmentTokenTTLMinutes = 60
	DefaultMaxInflight               = agent.DefaultMaxInflight
	DefaultRequestsPerMinute         = agent.DefaultRequestsPerMinute
	DefaultAuditLogPath              = "data/agent-audit.jsonl"
	DefaultExecTimeoutSeconds        = int(agent.DefaultExecTimeout / time.Second)
	DefaultMaxOutputBytes            = int(agent.DefaultMaxOutputBytes)
)

// Environment overrides for deployment without a database.
const (
	EnvEnabled    = "ATC_AGENT_ENABLED"
	EnvListen     = "ATC_AGENT_LISTEN"
	EnvServerName = "ATC_AGENT_SERVER_NAME"
	EnvCADir      = "ATC_AGENT_CA_DIR"
	EnvAuditLog   = "ATC_AGENT_AUDIT_LOG"
)

// CategorizedSettingsPage declares the agent transport settings.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(SettingsPageID, "ATC Agent Transport Defaults").
		WithIcon(meta.Icon).
		WithCategory(string(meta.Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("Opt-in reverse agent transport: listener, certificate lifetime, per-session limits and audit trail. SSH stays the default transport for every host that does not select connection/agent.").
		BoolField(
			FieldEnabled,
			"Enable the ATC Agent gRPC Listener",
			DefaultEnabled,
			settingsframework.WithDescription("Start the mTLS gRPC listener agents dial into. Off by default: the agent transport is opt-in."),
		).
		StringField(
			FieldListenAddress,
			"Agent gRPC Listen Address",
			DefaultListenAddress,
			settingsframework.WithPlaceholder("0.0.0.0:18091 or the ATC WireGuard address"),
			settingsframework.WithDescription("TCP address the agent listener binds. Use the ATC end of the WireGuard link when hosts connect over wg."),
		).
		StringField(
			FieldServerName,
			"TLS Server Name",
			DefaultServerName,
			settingsframework.WithDescription("Name agents verify ATC against; it is placed in the server certificate."),
		).
		StringField(
			FieldCADirectory,
			"Certificate Authority Directory",
			DefaultCADirectory,
			settingsframework.WithDescription("Directory holding the ATC agent CA, issued/revoked certificate state and enrollment tokens (key mode 0600)."),
		).
		IntField(
			FieldCertificateTTLHours,
			"Per-Host Certificate TTL (Hours)",
			DefaultCertificateTTLHours,
			settingsframework.WithMinMax(1, 720),
			settingsframework.WithDescription("Lifetime of issued agent certificates; they are renewed over the live stream at half-life."),
		).
		IntField(
			FieldEnrollmentTokenTTLMinutes,
			"Enrollment Token TTL (Minutes)",
			DefaultEnrollmentTokenTTLMinutes,
			settingsframework.WithMinMax(5, 10080),
			settingsframework.WithDescription("Lifetime of one-time enrollment tokens."),
		).
		IntField(
			FieldMaxInflight,
			"Max In-Flight Requests per Agent",
			DefaultMaxInflight,
			settingsframework.WithMinMax(1, 64),
			settingsframework.WithDescription("Concurrency cap for requests multiplexed over one agent session."),
		).
		IntField(
			FieldRequestsPerMinute,
			"Requests per Minute per Agent",
			DefaultRequestsPerMinute,
			settingsframework.WithMinMax(1, 100000),
			settingsframework.WithDescription("Token-bucket rate limit applied per agent session."),
		).
		StringField(
			FieldAuditLogPath,
			"Audit Trail Path",
			DefaultAuditLogPath,
			settingsframework.WithDescription("JSONL audit trail recording every agent action (exec, file read/write, certificate lifecycle)."),
		).
		IntField(
			FieldExecTimeoutSeconds,
			"Default Command Timeout (Seconds)",
			DefaultExecTimeoutSeconds,
			settingsframework.WithMinMax(1, 3600),
			settingsframework.WithDescription("Timeout applied when a request does not specify one."),
		).
		IntField(
			FieldMaxOutputBytes,
			"Max Captured Output (Bytes)",
			DefaultMaxOutputBytes,
			settingsframework.WithMinMax(1024, 64<<20),
			settingsframework.WithDescription("Cap on command output returned over the agent stream."),
		).
		BuildCategorized()
}

// SettingsPage returns the underlying legacy settings page.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

func settingsAdapter() *settingsframework.StoreAdapter {
	return settingsframework.NewStoreAdapter(nil)
}

func envString(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}

// settingString resolves env override, then the persisted setting, then def.
func settingString(env, field, def string) string {
	if v := envString(env); v != "" {
		return v
	}
	return strings.TrimSpace(settingsAdapter().StringOrDefault(SettingsPageID, field, def))
}

func settingInt(field string, def int) int {
	return settingsAdapter().IntOrDefault(SettingsPageID, field, def)
}

// AgentEnabled reports whether the ATC-side agent listener should start.
func AgentEnabled() bool {
	if raw := envString(EnvEnabled); raw != "" {
		switch strings.ToLower(raw) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return settingsAdapter().BoolOrDefault(SettingsPageID, FieldEnabled, DefaultEnabled)
}

// EffectiveServerConfig builds the agent server configuration from
// environment overrides and the persisted settings page.
func EffectiveServerConfig() agent.Config {
	certTTL := settingInt(FieldCertificateTTLHours, DefaultCertificateTTLHours)
	if certTTL <= 0 {
		certTTL = DefaultCertificateTTLHours
	}
	tokenTTL := settingInt(FieldEnrollmentTokenTTLMinutes, DefaultEnrollmentTokenTTLMinutes)
	if tokenTTL <= 0 {
		tokenTTL = DefaultEnrollmentTokenTTLMinutes
	}
	return agent.Config{
		Listen:             settingString(EnvListen, FieldListenAddress, DefaultListenAddress),
		CADir:              settingString(EnvCADir, FieldCADirectory, DefaultCADirectory),
		ServerName:         settingString(EnvServerName, FieldServerName, DefaultServerName),
		CertificateTTL:     time.Duration(certTTL) * time.Hour,
		EnrollmentTokenTTL: time.Duration(tokenTTL) * time.Minute,
		MaxInflight:        settingInt(FieldMaxInflight, DefaultMaxInflight),
		RequestsPerMinute:  settingInt(FieldRequestsPerMinute, DefaultRequestsPerMinute),
		AuditLogPath:       settingString(EnvAuditLog, FieldAuditLogPath, DefaultAuditLogPath),
		ExecTimeout:        time.Duration(settingInt(FieldExecTimeoutSeconds, DefaultExecTimeoutSeconds)) * time.Second,
		MaxOutputBytes:     int64(settingInt(FieldMaxOutputBytes, DefaultMaxOutputBytes)),
	}
}
