package snmpclient

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/secrets"
)

// fakeVaultStore is the minimal secrets.Store used to exercise the real
// default secret lookup without touching the coordinator vault.
type fakeVaultStore struct {
	vars map[string]hostcache.VaultVariable
}

func (s fakeVaultStore) GetVaultVariable(name string) (hostcache.VaultVariable, bool, error) {
	v, ok := s.vars[name]
	return v, ok, nil
}

func (s fakeVaultStore) RecordVaultAuditEvent(hostcache.VaultAuditEvent) error { return nil }

func TestDefaultSecretLookup(t *testing.T) {
	secrets.SetDefault(nil)
	t.Cleanup(func() { secrets.SetDefault(nil) })

	if _, err := DefaultSecretLookup(context.Background(), "snmp_community"); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("without a resolver = %v, want a not-configured error", err)
	}
	secrets.SetDefault(secrets.NewResolver(secrets.Options{
		Store: fakeVaultStore{vars: map[string]hostcache.VaultVariable{
			"snmp_community": {Name: "snmp_community", VaultBlock: "$ANSIBLE_VAULT;1.1;AES256\n00"},
		}},
		Decrypt: func(context.Context, string, string) (string, error) { return "resolved-community", nil },
	}))
	if got, err := DefaultSecretLookup(context.Background(), "snmp_community"); err != nil || got != "resolved-community" {
		t.Fatalf("DefaultSecretLookup = %q, %v", got, err)
	}
}

func TestNormalizeVersionTable(t *testing.T) {
	for _, raw := range []string{"2", "2c", "v2", "v2c", " V2C "} {
		if got, err := normalizeVersion(raw, false); err != nil || got != Version2c {
			t.Errorf("normalizeVersion(%q) = %q, %v; want 2c", raw, got, err)
		}
	}
	if _, err := normalizeVersion("4", false); err == nil {
		t.Error("unsupported version must fail")
	}
}

func TestParseBoundedIntTable(t *testing.T) {
	if n, err := parseBoundedInt("", "retries", 0, 5, 1); err != nil || n != 1 {
		t.Errorf("empty = %d, %v; want the default 1", n, err)
	}
	if n, err := parseBoundedInt(" 3 ", "retries", 0, 5, 1); err != nil || n != 3 {
		t.Errorf("valid = %d, %v", n, err)
	}
	for _, raw := range []string{"6", "-1", "many"} {
		if _, err := parseBoundedInt(raw, "retries", 0, 5, 1); err == nil {
			t.Errorf("%q must fail", raw)
		}
	}
}

func TestNormalizeSecurityLevelTable(t *testing.T) {
	cases := []struct {
		name             string
		raw              string
		hasAuth, hasPriv bool
		want, wantErr    string
	}{
		{"derived none", "", false, false, "noAuthNoPriv", ""},
		{"derived auth", "", true, false, "authNoPriv", ""},
		{"derived priv both", "", true, true, "authPriv", ""},
		{"derived priv only", "", false, true, "", "privacy passphrase"},
		{"explicit none", "noAuthNoPriv", false, false, "noAuthNoPriv", ""},
		{"explicit none conflict", "noauthnopriv", true, false, "", "conflicts"},
		{"explicit auth", "authNoPriv", true, false, "authNoPriv", ""},
		{"explicit auth needs auth", "authNoPriv", false, false, "", "requires an authentication"},
		{"explicit auth conflict priv", "authNoPriv", true, true, "", "conflicts"},
		{"explicit priv", "auth-priv", true, true, "authPriv", ""},
		{"explicit priv needs auth", "authPriv", false, true, "", "requires an authentication"},
		{"explicit priv needs priv", "authPriv", true, false, "", "requires a privacy"},
		{"unknown", "sometimes", false, false, "", "invalid SNMPv3 security level"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeSecurityLevel(tc.raw, tc.hasAuth, tc.hasPriv)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("= %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestResolveSecretSources(t *testing.T) {
	ctx := context.Background()
	lookup := fakeLookup(map[string]string{"community": "vault-community", "empty": "   "})

	if val, src, ok, err := resolveSecret(ctx, lookup, "community", "", ""); err != nil || !ok || val != "vault-community" || src != "vault:community" {
		t.Errorf("explicit vault = %q, %q, %v, %v", val, src, ok, err)
	}
	if _, _, ok, err := resolveSecret(ctx, lookup, "empty", "", ""); err == nil || !ok || !strings.Contains(err.Error(), "empty value") {
		t.Errorf("empty vault value = ok %v, err %v", ok, err)
	}
	t.Setenv(EnvCommunity, "  ")
	if _, _, ok, err := resolveSecret(ctx, lookup, "", "", EnvCommunity); err != nil || ok {
		t.Errorf("blank env = ok %v, err %v; want not configured", ok, err)
	}
}

func TestMaskSourceNeverLeaks(t *testing.T) {
	cases := map[string]string{
		"vault:snmp_community": plugin.MaskedSecretValue("snmp_community"),
		"env:" + EnvCommunity:  plugin.SecretMaskPrefix + " (env: " + EnvCommunity + ")",
		"":                     plugin.SecretMaskPrefix,
		"inline-secret-value":  plugin.SecretMaskPrefix,
	}
	for source, want := range cases {
		got := maskSource(source)
		if got != want || strings.Contains(got, "inline-secret-value") {
			t.Errorf("maskSource(%q) = %q, want %q", source, got, want)
		}
	}
}

func TestResolveConfigNilLookupAndContext(t *testing.T) {
	t.Setenv(EnvCommunity, "env-community")
	cfg, err := ResolveConfig(nil, facts(nil), nil)
	if err != nil || cfg.Community != "env-community" {
		t.Fatalf("ResolveConfig = %+v, %v", cfg, err)
	}
}

func TestResolveConfigRejectsInvalidHost(t *testing.T) {
	for _, host := range []string{"bad host", "10.0.0.1/24", "line\nbreak"} {
		if _, err := ResolveConfig(context.Background(), facts(map[string]string{OverrideHost: host}), fakeLookup(nil)); err == nil || !strings.Contains(err.Error(), "invalid SNMP host") {
			t.Errorf("host %q error = %v", host, err)
		}
	}
}

func TestResolveConfigV3SecretFailures(t *testing.T) {
	if _, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideV3User: "u", OverrideV3AuthVaultVar: "gone",
	}), fakeLookup(nil)); err == nil || !strings.Contains(err.Error(), "authentication passphrase unavailable") {
		t.Errorf("auth error = %v", err)
	}
	if _, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideV3User: "u", OverrideV3PrivVaultVar: "gone",
	}), fakeLookup(nil)); err == nil || !strings.Contains(err.Error(), "privacy passphrase unavailable") {
		t.Errorf("priv error = %v", err)
	}
}

func TestResolveConfigRetriesAndRepetitionsOverride(t *testing.T) {
	// Ceiling: config.go:435-436 (the `default` arm returning "unsupported SNMP
	// version") is unreachable: cfg.Version comes from normalizeVersion, which
	// only returns Version2c or Version3, and an unknown override string fails
	// earlier inside normalizeVersion.
	t.Setenv(EnvCommunity, "c")
	cfg, err := ResolveConfig(context.Background(), facts(map[string]string{
		OverrideRetries: "3", OverrideMaxRepetitions: "50",
	}), fakeLookup(nil))
	if err != nil || cfg.Retries != 3 || cfg.MaxRepetitions != 50 {
		t.Fatalf("ResolveConfig = %+v, %v; want retries 3 repetitions 50", cfg, err)
	}
}
