package ssh

import (
	"context"
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/secrets"
)

func TestCredentialFingerprint(t *testing.T) {
	agentFP := credentialFingerprint(Config{}, nil)
	if agentFP != "agent" {
		t.Fatalf("no credential = %q, want agent", agentFP)
	}

	keyFP := credentialFingerprint(Config{PrivateKey: []byte("client-key")}, nil)
	if !strings.HasPrefix(keyFP, "key-") {
		t.Fatalf("private key fingerprint = %q, want key- prefix", keyFP)
	}
	pwFP := credentialFingerprint(Config{Password: "hunter2"}, nil)
	if !strings.HasPrefix(pwFP, "pw-") {
		t.Fatalf("password fingerprint = %q, want pw- prefix", pwFP)
	}
	if keyFP == pwFP || keyFP == agentFP || pwFP == agentFP {
		t.Fatalf("fingerprints must differ: agent=%q key=%q pw=%q", agentFP, keyFP, pwFP)
	}

	// A vault secret wins over literal credentials and keeps plaintext out.
	secFP := credentialFingerprint(Config{Password: "hunter2"}, &secrets.Secret{Value: "vault-value"})
	if len(secFP) != 16 || secFP == pwFP || strings.Contains(secFP, "vault-value") {
		t.Fatalf("vault fingerprint = %q, want a distinct 16-char digest", secFP)
	}
}

func TestOfferAuthMethods(t *testing.T) {
	methods, err := OfferAuthMethods(Config{Password: "pw"})
	if err != nil {
		t.Fatalf("OfferAuthMethods: %v", err)
	}
	if !slices.Contains(nonAgentMethods(methods), "password") {
		t.Fatalf("methods = %v, want password", methods)
	}

	if _, err := OfferAuthMethods(Config{VaultSecretID: "missing"}); err == nil {
		t.Fatal("expected an error when no vault resolver is installed")
	}

	store := &fakeVaultStore{vars: map[string]hostcache.VaultVariable{
		"bad_key": {Name: "bad_key", VaultBlock: "block", UpdatedAt: 1},
	}}
	installVaultResolver(t, store, func(context.Context, string, string) (string, error) {
		return "-----BEGIN OPENSSH PRIVATE KEY-----\nnot a key\n-----END OPENSSH PRIVATE KEY-----", nil
	})
	if _, err := OfferAuthMethods(Config{VaultSecretID: "bad_key"}); err == nil ||
		!strings.Contains(err.Error(), "not a usable SSH private key") {
		t.Fatalf("expected an unusable-key error, got %v", err)
	}
}
