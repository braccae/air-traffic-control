package snmpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

func fakeLookup(values map[string]string) SecretLookup {
	return func(_ context.Context, name string) (string, error) {
		if v, ok := values[name]; ok {
			return v, nil
		}
		return "", fmt.Errorf("vault variable %q not found", name)
	}
}

func facts(overrides map[string]string) plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:    "node-1",
		OSFamily:  "router_switch",
		HostRoute: "192.168.1.2",
		Overrides: overrides,
	}
}

func TestResolveConfigV2cFromVault(t *testing.T) {
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideCommunityVaultVar: "snmp_switch_community",
		OverridePort:              "1161",
	}), fakeLookup(map[string]string{"snmp_switch_community": "s3cret-community"}))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Version != Version2c {
		t.Errorf("version = %q, want %q", cfg.Version, Version2c)
	}
	if cfg.Host != "192.168.1.2" || cfg.Port != 1161 {
		t.Errorf("target = %s:%d, want 192.168.1.2:1161", cfg.Host, cfg.Port)
	}
	if cfg.Community != "s3cret-community" {
		t.Errorf("community not resolved from vault")
	}
	if cfg.CommunitySource != "vault:snmp_switch_community" {
		t.Errorf("source = %q", cfg.CommunitySource)
	}
	if cfg.Timeout != DefaultTimeout || cfg.Retries != DefaultRetries {
		t.Errorf("defaults not applied: timeout=%v retries=%d", cfg.Timeout, cfg.Retries)
	}
}

func TestResolveConfigV2cFromEnvironment(t *testing.T) {
	t.Setenv(EnvCommunity, "env-community")
	cfg, err := ResolveConfig(context.Background(), facts(nil), fakeLookup(nil))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Community != "env-community" || cfg.CommunitySource != "env:"+EnvCommunity {
		t.Errorf("community = %q source = %q", cfg.Community, cfg.CommunitySource)
	}
}

func TestResolveConfigV2cFromNodeVaultSecret(t *testing.T) {
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{
		"vaultSecretId": "switch_secret",
	}), fakeLookup(map[string]string{"switch_secret": "node-community"}))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Community != "node-community" || cfg.CommunitySource != "vault:switch_secret" {
		t.Errorf("community = %q source = %q", cfg.Community, cfg.CommunitySource)
	}
}

func TestResolveConfigV2cMissingCommunity(t *testing.T) {
	_, err := ResolveConfig(context.Background(), facts(nil), fakeLookup(nil))
	if err == nil {
		t.Fatal("expected an error when no community is configured")
	}
	for _, want := range []string{OverrideCommunityVaultVar, EnvCommunity} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestResolveConfigV2cVaultFailureIsLoud(t *testing.T) {
	_, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideCommunityVaultVar: "missing_var",
	}), fakeLookup(nil))
	if err == nil || !strings.Contains(err.Error(), "missing_var") {
		t.Fatalf("expected the missing vault variable in the error, got %v", err)
	}
}

func TestResolveConfigV3AuthPriv(t *testing.T) {
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideVersion:        "3",
		OverrideV3User:         "monitor",
		OverrideV3AuthVaultVar: "snmp_v3_auth",
		OverrideV3PrivVaultVar: "snmp_v3_priv",
		OverrideV3Context:      "mgmt",
	}), fakeLookup(map[string]string{
		"snmp_v3_auth": "auth-pass",
		"snmp_v3_priv": "priv-pass",
	}))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Version != Version3 {
		t.Fatalf("version = %q, want 3", cfg.Version)
	}
	if cfg.V3.SecurityLevel != "authPriv" {
		t.Errorf("security level = %q, want authPriv", cfg.V3.SecurityLevel)
	}
	if cfg.V3.AuthProtocol != "SHA" || cfg.V3.PrivProtocol != "AES" {
		t.Errorf("protocols = %s/%s, want SHA/AES", cfg.V3.AuthProtocol, cfg.V3.PrivProtocol)
	}
	if cfg.V3.AuthPassphrase != "auth-pass" || cfg.V3.PrivPassphrase != "priv-pass" {
		t.Errorf("passphrases not resolved")
	}
	if cfg.V3.ContextName != "mgmt" {
		t.Errorf("context = %q, want mgmt", cfg.V3.ContextName)
	}
}

func TestResolveConfigV3VersionAutoDetectedFromUser(t *testing.T) {
	t.Setenv(EnvV3AuthPassphrase, "auth-pass")
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideV3User: "monitor",
	}), fakeLookup(nil))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Version != Version3 || cfg.V3.SecurityLevel != "authNoPriv" {
		t.Errorf("version = %q level = %q, want 3/authNoPriv", cfg.Version, cfg.V3.SecurityLevel)
	}
}

func TestResolveConfigV3LevelConflicts(t *testing.T) {
	cases := []struct {
		name     string
		over     map[string]string
		env      map[string]string
		wantErrs []string
	}{
		{
			name:     "priv without auth",
			over:     map[string]string{OverrideV3User: "u", OverrideV3PrivVaultVar: "priv"},
			env:      nil,
			wantErrs: []string{"privacy passphrase"},
		},
		{
			name:     "explicit authPriv without priv",
			over:     map[string]string{OverrideV3User: "u", OverrideV3SecurityLevel: "authPriv"},
			env:      map[string]string{EnvV3AuthPassphrase: "a"},
			wantErrs: []string{"privacy passphrase"},
		},
		{
			name:     "explicit noAuthNoPriv with auth",
			over:     map[string]string{OverrideV3User: "u", OverrideV3SecurityLevel: "noAuthNoPriv"},
			env:      map[string]string{EnvV3AuthPassphrase: "a"},
			wantErrs: []string{"conflicts"},
		},
		{
			name:     "missing user",
			over:     map[string]string{OverrideVersion: "3"},
			env:      map[string]string{EnvV3AuthPassphrase: "a"},
			wantErrs: []string{OverrideV3User},
		},
		{
			name:     "bad level",
			over:     map[string]string{OverrideV3User: "u", OverrideV3SecurityLevel: "sometimes"},
			env:      nil,
			wantErrs: []string{"invalid SNMPv3 security level"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			lookup := fakeLookup(map[string]string{"priv": "p"})
			_, err := ResolveConfig(context.Background(), facts(tc.over), lookup)
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range tc.wantErrs {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestResolveConfigInvalidValues(t *testing.T) {
	cases := []struct {
		name string
		over map[string]string
		want string
	}{
		{"port", map[string]string{OverridePort: "70000"}, "SNMP port"},
		{"version", map[string]string{OverrideVersion: "4"}, "unsupported SNMP version"},
		{"timeout", map[string]string{OverrideTimeout: "soon"}, OverrideTimeout},
		{"retries", map[string]string{OverrideRetries: "9"}, OverrideRetries},
		{"repetitions", map[string]string{OverrideMaxRepetitions: "0"}, OverrideMaxRepetitions},
		{"auth protocol", map[string]string{OverrideV3User: "u", OverrideV3AuthProtocol: "ROT13"}, "auth protocol"},
		{"priv protocol", map[string]string{OverrideV3User: "u", OverrideV3PrivProtocol: "ROT13"}, "privacy protocol"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvCommunity, "c")
			_, err := ResolveConfig(context.Background(), facts(tc.over), fakeLookup(nil))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestResolveConfigHostRequired(t *testing.T) {
	_, err := ResolveConfig(context.Background(), plugin.HostFacts{Overrides: map[string]string{}}, fakeLookup(nil))
	if err == nil || !strings.Contains(err.Error(), OverrideHost) {
		t.Fatalf("error = %v, want a missing-host error", err)
	}
}

func TestResolveConfigExplicitHostOverride(t *testing.T) {
	t.Setenv(EnvCommunity, "c")
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{OverrideHost: "10.20.30.40"}), fakeLookup(nil))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Host != "10.20.30.40" {
		t.Errorf("host = %q, want the override", cfg.Host)
	}
}

func TestResolveConfigTimeoutOverride(t *testing.T) {
	t.Setenv(EnvCommunity, "c")
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{OverrideTimeout: "750ms"}), fakeLookup(nil))
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if cfg.Timeout != 750*time.Millisecond {
		t.Errorf("timeout = %v, want 750ms", cfg.Timeout)
	}
}

func TestConfigMarshalAlwaysMasksSecrets(t *testing.T) {
	cfg := Config{
		Host:            "192.168.1.2",
		Port:            161,
		Version:         Version3,
		Timeout:         DefaultTimeout,
		Community:       "v2-community-secret",
		CommunitySource: "vault:snmp_community",
		V3: V3Config{
			User:           "monitor",
			SecurityLevel:  "authPriv",
			AuthProtocol:   "SHA",
			AuthPassphrase: "auth-secret-value",
			AuthSource:     "vault:snmp_auth",
			PrivProtocol:   "AES",
			PrivPassphrase: "priv-secret-value",
			PrivSource:     "env:" + EnvV3PrivPassphrase,
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	text := string(raw)
	for _, secret := range []string{"v2-community-secret", "auth-secret-value", "priv-secret-value"} {
		if strings.Contains(text, secret) {
			t.Errorf("marshaled config leaks secret %q: %s", secret, text)
		}
	}
	for _, want := range []string{
		plugin.MaskedSecretValue("snmp_community"),
		plugin.MaskedSecretValue("snmp_auth"),
		"•••••••• (env: " + EnvV3PrivPassphrase + ")",
		`"user":"monitor"`,
		`"version":"3"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("marshaled config missing %q: %s", want, text)
		}
	}
}

func TestConfigSafeStringHasNoSecrets(t *testing.T) {
	cfg := Config{Host: "10.0.0.1", Port: 161, Version: Version2c, Community: "secret"}
	if got := cfg.SafeString(); strings.Contains(got, "secret") {
		t.Errorf("SafeString leaks the community: %q", got)
	}
}
