// Package snmpclient is the daemon-side SNMP transport shared by the
// connection/snmp and network/snmp plugins. It speaks SNMP v2c and v3 (USM
// authentication and privacy) to network devices, never issues SET requests,
// and keeps community strings and USM passphrases out of every serialized
// form: Config always marshals as its masked shape.
//
// Network devices are not SSH hosts. There is no shell, no agent and no
// Ansible queue on a switch, so SNMP is a read-only polling transport that
// runs from the ATC daemon over UDP directly to the device.
package snmpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/secrets"
)

// Version is the SNMP protocol version this package speaks.
type Version string

const (
	// Version2c is SNMP v2c (community-based, GETBULK capable).
	Version2c Version = "2c"
	// Version3 is SNMP v3 with the User-based Security Model (USM).
	Version3 Version = "3"
)

// Node override keys (stored in a node's pluginOverrides and surfaced on
// plugin.HostFacts.Overrides). Non-secret settings are plain values; secret
// material is referenced by the *name* of an Ansible Vault variable or read
// from the process environment, never stored inline.
const (
	// OverrideHost overrides the device address (defaults to HostRoute).
	OverrideHost = "snmp_host"
	// OverridePort is the SNMP UDP port (default 161).
	OverridePort = "snmp_port"
	// OverrideVersion selects "2c" or "3" (auto-detected when unset).
	OverrideVersion = "snmp_version"
	// OverrideTimeout is a Go duration for one request/response (default 3s).
	OverrideTimeout = "snmp_timeout"
	// OverrideRetries is the per-request retry count (default 1).
	OverrideRetries = "snmp_retries"
	// OverrideMaxRepetitions caps GETBULK repetitions per walk (default 20).
	OverrideMaxRepetitions = "snmp_max_repetitions"
	// OverrideCommunityVaultVar names the vault variable holding the v2c
	// community string.
	OverrideCommunityVaultVar = "snmp_community_vault_var"
	// OverrideV3User is the USM user name.
	OverrideV3User = "snmp_v3_user"
	// OverrideV3SecurityLevel is noAuthNoPriv, authNoPriv or authPriv.
	OverrideV3SecurityLevel = "snmp_v3_security_level"
	// OverrideV3AuthProtocol is MD5, SHA, SHA224, SHA256, SHA384 or SHA512.
	OverrideV3AuthProtocol = "snmp_v3_auth_protocol"
	// OverrideV3AuthVaultVar names the vault variable holding the USM auth
	// passphrase.
	OverrideV3AuthVaultVar = "snmp_v3_auth_vault_var"
	// OverrideV3PrivProtocol is DES, AES, AES192, AES256, AES192C or AES256C.
	OverrideV3PrivProtocol = "snmp_v3_priv_protocol"
	// OverrideV3PrivVaultVar names the vault variable holding the USM privacy
	// passphrase.
	OverrideV3PrivVaultVar = "snmp_v3_priv_vault_var"
	// OverrideV3Context is the optional SNMPv3 context name.
	OverrideV3Context = "snmp_v3_context"
)

// Environment fallbacks for secret material. They exist so a switch can be
// polled without persisting anything in SQLite.
const (
	// EnvCommunity holds the v2c community string.
	EnvCommunity = "ATC_SNMP_COMMUNITY"
	// EnvV3AuthPassphrase holds the USM authentication passphrase.
	EnvV3AuthPassphrase = "ATC_SNMP_V3_AUTH_PASSPHRASE"
	// EnvV3PrivPassphrase holds the USM privacy passphrase.
	EnvV3PrivPassphrase = "ATC_SNMP_V3_PRIV_PASSPHRASE"
)

// Defaults applied when the node does not override them.
const (
	// DefaultPort is the standard SNMP agent port.
	DefaultPort uint16 = 161
	// DefaultTimeout bounds one request/response exchange.
	DefaultTimeout = 3 * time.Second
	// DefaultRetries retries a timed-out request once.
	DefaultRetries = 1
	// DefaultMaxRepetitions caps GETBULK repetitions per walk request.
	DefaultMaxRepetitions uint32 = 20
)

// SecretLookup resolves a named vault variable to plaintext. It exists as a
// parameter so tests can run without the coordinator vault; production passes
// nil and gets secrets.Resolve.
type SecretLookup func(ctx context.Context, name string) (string, error)

// DefaultSecretLookup resolves vault variables through the coordinator's
// process-wide secret resolver.
func DefaultSecretLookup(ctx context.Context, name string) (string, error) {
	sec, err := secrets.Resolve(ctx, name)
	if err != nil {
		return "", err
	}
	return sec.Value, nil
}

// V3Config holds USM parameters. AuthPassphrase and PrivPassphrase are secret
// and are always replaced by a mask when the config is serialized.
type V3Config struct {
	User           string
	SecurityLevel  string
	AuthProtocol   string
	AuthPassphrase string
	AuthSource     string
	PrivProtocol   string
	PrivPassphrase string
	PrivSource     string
	ContextName    string
}

// Config is a resolved SNMP target. It contains plaintext secrets in memory;
// never log it directly - MarshalJSON/SafeString always emit the masked form.
type Config struct {
	Host            string
	Port            uint16
	Version         Version
	Community       string
	CommunitySource string
	Timeout         time.Duration
	Retries         int
	MaxRepetitions  uint32
	V3              V3Config
}

// MaskedV3 is the serialization-safe shape of V3Config.
type MaskedV3 struct {
	User          string `json:"user,omitempty"`
	SecurityLevel string `json:"securityLevel,omitempty"`
	AuthProtocol  string `json:"authProtocol,omitempty"`
	AuthSecret    string `json:"authSecret,omitempty"`
	PrivProtocol  string `json:"privProtocol,omitempty"`
	PrivSecret    string `json:"privSecret,omitempty"`
	ContextName   string `json:"contextName,omitempty"`
}

// MaskedConfig is the serialization-safe shape of Config.
type MaskedConfig struct {
	Host      string   `json:"host"`
	Port      uint16   `json:"port"`
	Version   string   `json:"version"`
	Community string   `json:"community,omitempty"`
	Timeout   string   `json:"timeout"`
	Retries   int      `json:"retries"`
	V3        MaskedV3 `json:"v3,omitempty"`
}

// maskSource renders a secret provenance label without the secret itself.
func maskSource(source string) string {
	switch {
	case strings.HasPrefix(source, "vault:"):
		return plugin.MaskedSecretValue(strings.TrimPrefix(source, "vault:"))
	case strings.HasPrefix(source, "env:"):
		return plugin.SecretMaskPrefix + " (env: " + strings.TrimPrefix(source, "env:") + ")"
	default:
		return plugin.SecretMaskPrefix
	}
}

// Masked returns the safe representation of the configuration.
func (c Config) Masked() MaskedConfig {
	m := MaskedConfig{
		Host:    c.Host,
		Port:    c.Port,
		Version: string(c.Version),
		Timeout: c.Timeout.String(),
		Retries: c.Retries,
	}
	if c.Community != "" {
		m.Community = maskSource(c.CommunitySource)
	}
	if c.Version == Version3 {
		m.V3 = MaskedV3{
			User:          c.V3.User,
			SecurityLevel: c.V3.SecurityLevel,
			AuthProtocol:  c.V3.AuthProtocol,
			PrivProtocol:  c.V3.PrivProtocol,
			ContextName:   c.V3.ContextName,
		}
		if c.V3.AuthPassphrase != "" {
			m.V3.AuthSecret = maskSource(c.V3.AuthSource)
		}
		if c.V3.PrivPassphrase != "" {
			m.V3.PrivSecret = maskSource(c.V3.PrivSource)
		}
	}
	return m
}

// MarshalJSON guarantees secrets can never be serialized by accident.
func (c Config) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.Masked())
}

// SafeString is the log-safe representation of the configuration.
func (c Config) SafeString() string {
	return fmt.Sprintf("snmp %s:%d v%s", c.Host, c.Port, c.Version)
}

// normalizeVersion maps operator spellings onto a supported Version. When raw
// is empty it defaults to v3 if a USM user is configured, else v2c.
func normalizeVersion(raw string, hasV3User bool) (Version, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		if hasV3User {
			return Version3, nil
		}
		return Version2c, nil
	case "2", "2c", "v2", "v2c":
		return Version2c, nil
	case "3", "v3":
		return Version3, nil
	default:
		return "", fmt.Errorf("unsupported SNMP version %q: use %q or %q", raw, Version2c, Version3)
	}
}

func parsePort(raw string) (uint16, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("invalid SNMP port %q: must be 1-65535", raw)
	}
	return uint16(n), nil
}

func parseBoundedInt(raw, label string, min, max, def int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("invalid %s %q: must be %d-%d", label, raw, min, max)
	}
	return n, nil
}

// resolveSecret resolves a secret from an explicit vault variable, an optional
// fallback vault variable (the node's vaultSecretId), or an environment
// variable. The returned source is a non-secret provenance label.
func resolveSecret(ctx context.Context, lookup SecretLookup, vaultVar, fallbackVaultVar, envVar string) (value, source string, configured bool, err error) {
	for _, name := range []string{strings.TrimSpace(vaultVar), strings.TrimSpace(fallbackVaultVar)} {
		if name == "" {
			continue
		}
		val, lookupErr := lookup(ctx, name)
		if lookupErr != nil {
			return "", "", true, fmt.Errorf("vault variable %q: %w", name, lookupErr)
		}
		if strings.TrimSpace(val) == "" {
			return "", "", true, fmt.Errorf("vault variable %q resolved to an empty value", name)
		}
		return val, "vault:" + name, true, nil
	}
	if envVar != "" {
		if val := os.Getenv(envVar); strings.TrimSpace(val) != "" {
			return val, "env:" + envVar, true, nil
		}
	}
	return "", "", false, nil
}

// normalizeSecurityLevel canonicalizes the USM security level. An empty value
// is derived from the configured credentials.
func normalizeSecurityLevel(raw string, hasAuth, hasPriv bool) (string, error) {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""))
	if norm == "" {
		switch {
		case hasPriv && hasAuth:
			return "authPriv", nil
		case hasPriv && !hasAuth:
			return "", fmt.Errorf("SNMPv3 privacy passphrase configured without an authentication passphrase (authPriv requires both)")
		case hasAuth:
			return "authNoPriv", nil
		default:
			return "noAuthNoPriv", nil
		}
	}

	switch norm {
	case "noauthnopriv":
		if hasAuth || hasPriv {
			return "", fmt.Errorf("SNMPv3 security level noAuthNoPriv conflicts with configured auth/priv credentials")
		}
		return "noAuthNoPriv", nil
	case "authnopriv":
		if !hasAuth {
			return "", fmt.Errorf("SNMPv3 security level authNoPriv requires an authentication passphrase")
		}
		if hasPriv {
			return "", fmt.Errorf("SNMPv3 security level authNoPriv conflicts with a configured privacy passphrase")
		}
		return "authNoPriv", nil
	case "authpriv":
		if !hasAuth {
			return "", fmt.Errorf("SNMPv3 security level authPriv requires an authentication passphrase")
		}
		if !hasPriv {
			return "", fmt.Errorf("SNMPv3 security level authPriv requires a privacy passphrase")
		}
		return "authPriv", nil
	default:
		return "", fmt.Errorf("invalid SNMPv3 security level %q: use noAuthNoPriv, authNoPriv or authPriv", raw)
	}
}

// ResolveConfig builds a Config for a node from its plugin overrides, the
// node's vault secret reference and the process environment. Secrets are only
// ever read through lookup (vault) or os.Getenv; an inline secret in the
// overrides map is ignored by design.
func ResolveConfig(ctx context.Context, h plugin.HostFacts, lookup SecretLookup) (Config, error) {
	if lookup == nil {
		lookup = DefaultSecretLookup
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ov := h.Overrides

	host := strings.TrimSpace(firstNonEmpty(ov[OverrideHost], h.HostRoute))
	if host == "" {
		return Config{}, fmt.Errorf("SNMP host is not configured: set a host route or the %s node override", OverrideHost)
	}
	if strings.ContainsAny(host, " \t\r\n/") {
		return Config{}, fmt.Errorf("invalid SNMP host %q", host)
	}

	cfg := Config{
		Host:           host,
		Port:           DefaultPort,
		Timeout:        DefaultTimeout,
		Retries:        DefaultRetries,
		MaxRepetitions: DefaultMaxRepetitions,
	}

	if raw := strings.TrimSpace(ov[OverridePort]); raw != "" {
		port, err := parsePort(raw)
		if err != nil {
			return Config{}, err
		}
		cfg.Port = port
	}

	version, err := normalizeVersion(ov[OverrideVersion], strings.TrimSpace(ov[OverrideV3User]) != "")
	if err != nil {
		return Config{}, err
	}
	cfg.Version = version

	if raw := strings.TrimSpace(ov[OverrideTimeout]); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 || d > time.Minute {
			return Config{}, fmt.Errorf("invalid %s %q: use a Go duration between 1ms and 1m (e.g. 3s)", OverrideTimeout, raw)
		}
		cfg.Timeout = d
	}

	retries, err := parseBoundedInt(ov[OverrideRetries], OverrideRetries, 0, 5, DefaultRetries)
	if err != nil {
		return Config{}, err
	}
	cfg.Retries = retries

	reps, err := parseBoundedInt(ov[OverrideMaxRepetitions], OverrideMaxRepetitions, 1, 100, int(DefaultMaxRepetitions))
	if err != nil {
		return Config{}, err
	}
	cfg.MaxRepetitions = uint32(reps)

	switch cfg.Version {
	case Version2c:
		val, source, configured, err := resolveSecret(ctx, lookup,
			ov[OverrideCommunityVaultVar], ov["vaultSecretId"], EnvCommunity)
		if err != nil {
			return Config{}, fmt.Errorf("SNMP community unavailable: %w", err)
		}
		if !configured {
			return Config{}, fmt.Errorf(
				"SNMP community is not configured: set the %s node override to a vault variable name or export %s",
				OverrideCommunityVaultVar, EnvCommunity)
		}
		cfg.Community, cfg.CommunitySource = val, source

	case Version3:
		cfg.V3.User = strings.TrimSpace(ov[OverrideV3User])
		cfg.V3.ContextName = strings.TrimSpace(ov[OverrideV3Context])
		if cfg.V3.User == "" {
			return Config{}, fmt.Errorf("SNMPv3 user is not configured: set the %s node override", OverrideV3User)
		}

		authVal, authSource, authSet, err := resolveSecret(ctx, lookup,
			ov[OverrideV3AuthVaultVar], "", EnvV3AuthPassphrase)
		if err != nil {
			return Config{}, fmt.Errorf("SNMPv3 authentication passphrase unavailable: %w", err)
		}
		privVal, privSource, privSet, err := resolveSecret(ctx, lookup,
			ov[OverrideV3PrivVaultVar], "", EnvV3PrivPassphrase)
		if err != nil {
			return Config{}, fmt.Errorf("SNMPv3 privacy passphrase unavailable: %w", err)
		}

		level, err := normalizeSecurityLevel(ov[OverrideV3SecurityLevel], authSet, privSet)
		if err != nil {
			return Config{}, err
		}
		cfg.V3.SecurityLevel = level
		cfg.V3.AuthPassphrase, cfg.V3.AuthSource = authVal, authSource
		cfg.V3.PrivPassphrase, cfg.V3.PrivSource = privVal, privSource

		authProto, err := NormalizeAuthProtocol(firstNonEmpty(ov[OverrideV3AuthProtocol], "SHA"))
		if err != nil {
			return Config{}, err
		}
		cfg.V3.AuthProtocol = authProto

		privProto, err := NormalizePrivProtocol(firstNonEmpty(ov[OverrideV3PrivProtocol], "AES"))
		if err != nil {
			return Config{}, err
		}
		cfg.V3.PrivProtocol = privProto

	default:
		return Config{}, fmt.Errorf("unsupported SNMP version %q", cfg.Version)
	}

	return cfg, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
