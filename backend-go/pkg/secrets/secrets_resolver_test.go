package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/vaultapi"
)

func TestSecretMasked(t *testing.T) {
	tests := []struct {
		name       string
		secretName string
		want       string
	}{
		{"named", "ssh_key", vaultapi.VaultValueMask + " (vault: ssh_key)"},
		{"empty name", "", vaultapi.VaultValueMask},
		{"padded name", "  db_password  ", vaultapi.VaultValueMask + " (vault: db_password)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Secret{Name: tc.secretName, Value: "plaintext-must-not-appear"}.Masked()
			if got != tc.want {
				t.Errorf("Masked() = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "plaintext-must-not-appear") {
				t.Errorf("Masked() leaked the secret value: %q", got)
			}
		})
	}
}

func TestNotFoundErrorMessage(t *testing.T) {
	msg := (&NotFoundError{Name: "missing_secret"}).Error()
	if !strings.Contains(msg, `"missing_secret"`) {
		t.Errorf("error should quote the variable name, got %q", msg)
	}
	if !strings.Contains(msg, "Settings") {
		t.Errorf("error should point at the Settings UI, got %q", msg)
	}
}

func TestNewResolverDefaults(t *testing.T) {
	t.Setenv("USER", "")
	r := NewResolver(Options{})
	if r.ttl != DefaultCacheTTL {
		t.Errorf("ttl = %v, want %v", r.ttl, DefaultCacheTTL)
	}
	if r.actor != "atc-coordinator" {
		t.Errorf("actor = %q, want fallback atc-coordinator", r.actor)
	}
	if r.host != "n/a" {
		t.Errorf("host = %q, want n/a", r.host)
	}
	if r.now == nil {
		t.Error("now should default to time.Now")
	}
	if r.decrypt == nil {
		t.Error("decrypt should default to the ansible-vault implementation")
	}
	if r.cache == nil {
		t.Error("cache should be initialized")
	}
}

func TestNewResolverUsesUserEnvForActor(t *testing.T) {
	t.Setenv("USER", "operator")
	if got := NewResolver(Options{}).actor; got != "operator" {
		t.Errorf("actor = %q, want operator from USER", got)
	}
}

func TestNewResolverExplicitOptionsWin(t *testing.T) {
	t.Setenv("USER", "operator")
	fixed := time.Unix(1234, 0)
	r := NewResolver(Options{
		CacheTTL: time.Minute,
		Actor:    "service-account",
		Host:     "node-1",
		Now:      func() time.Time { return fixed },
	})
	if r.ttl != time.Minute {
		t.Errorf("ttl = %v, want 1m", r.ttl)
	}
	if r.actor != "service-account" {
		t.Errorf("actor = %q, want service-account", r.actor)
	}
	if r.host != "node-1" {
		t.Errorf("host = %q, want node-1", r.host)
	}
	if !r.now().Equal(fixed) {
		t.Errorf("now() = %v, want %v", r.now(), fixed)
	}
}

func TestExists(t *testing.T) {
	store := newFakeStore()
	store.set("present", "block", 1)
	r := NewResolver(Options{Store: store})

	if ok, err := r.Exists("present"); err != nil || !ok {
		t.Errorf("Exists(present) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := r.Exists("missing"); err != nil || ok {
		t.Errorf("Exists(missing) = %v, %v; want false, nil", ok, err)
	}
	if ok, err := r.Exists("   "); err != nil || ok {
		t.Errorf("Exists(blank) = %v, %v; want false, nil", ok, err)
	}

	store.getErr = errors.New("db unavailable")
	if _, err := r.Exists("present"); err == nil || !strings.Contains(err.Error(), "db unavailable") {
		t.Errorf("Exists should propagate the store error, got %v", err)
	}
}

func TestExistsUnconfigured(t *testing.T) {
	var nilResolver *Resolver
	if _, err := nilResolver.Exists("x"); err == nil {
		t.Error("nil resolver should error")
	}
	if _, err := NewResolver(Options{}).Exists("x"); err == nil {
		t.Error("resolver without a store should error")
	}
}

func TestResolveWithNilStore(t *testing.T) {
	if _, err := NewResolver(Options{}).Resolve(context.Background(), "x"); err == nil {
		t.Error("resolver without a store should error")
	}
}

func TestResolveNilContextUsesBackground(t *testing.T) {
	store := newFakeStore()
	store.set("k", "block", 1)
	var gotCtx context.Context
	r := NewResolver(Options{
		Store: store,
		Decrypt: func(ctx context.Context, _, _ string) (string, error) {
			gotCtx = ctx
			return "value", nil
		},
	})
	//lint:ignore SA1012 nil context is exactly what this test exercises
	sec, err := r.Resolve(nil, "k") //nolint:staticcheck
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if gotCtx == nil {
		t.Fatal("decrypt received a nil context")
	}
	if gotCtx != context.Background() {
		t.Errorf("decrypt context = %v, want context.Background()", gotCtx)
	}
	if sec.Value != "value" {
		t.Errorf("value = %q, want value", sec.Value)
	}
}

func TestResolveDecryptErrorIsWrapped(t *testing.T) {
	store := newFakeStore()
	store.set("k", "block", 1)
	r := NewResolver(Options{
		Store: store,
		Decrypt: func(context.Context, string, string) (string, error) {
			return "", errors.New("ciphertext corrupted")
		},
	})
	_, err := r.Resolve(context.Background(), "k")
	if err == nil {
		t.Fatal("expected a decrypt error")
	}
	if !strings.Contains(err.Error(), "decrypt vault secret") || !strings.Contains(err.Error(), "ciphertext corrupted") {
		t.Errorf("error should name the secret and wrap the cause, got %v", err)
	}
}

func TestResolveAuditFailureDoesNotBlockResolution(t *testing.T) {
	store := newFakeStore()
	store.set("k", "block", 1)
	store.auditErr = errors.New("audit log is full")
	r := NewResolver(Options{
		Store: store,
		Decrypt: func(context.Context, string, string) (string, error) {
			return "value", nil
		},
	})
	sec, err := r.Resolve(context.Background(), "k")
	if err != nil {
		t.Fatalf("audit failure must not fail resolution: %v", err)
	}
	if sec.Value != "value" {
		t.Errorf("value = %q, want value", sec.Value)
	}
	if len(store.audits) != 1 {
		t.Errorf("audit attempts = %d, want 1", len(store.audits))
	}
}

func TestResolveAuditRecordsMetadata(t *testing.T) {
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "dummy-vault-password")
	store := newFakeStore()
	store.set("k", "block", 1)
	r := NewResolver(Options{
		Store: store,
		Actor: "alice",
		Host:  "node-7",
		Decrypt: func(context.Context, string, string) (string, error) {
			return "value", nil
		},
	})
	if _, err := r.Resolve(context.Background(), "k"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(store.audits) != 1 {
		t.Fatalf("audits = %d, want 1", len(store.audits))
	}
	ev := store.audits[0]
	if ev.VariableName != "k" || ev.Actor != "alice" || ev.Host != "node-7" {
		t.Errorf("audit metadata = %+v, want variable k actor alice host node-7", ev)
	}
	if ev.Action != "resolve-ssh-credential" {
		t.Errorf("action = %q, want resolve-ssh-credential", ev.Action)
	}
	if ev.PasswordSource != "env" {
		t.Errorf("password source = %q, want env", ev.PasswordSource)
	}
	if !strings.HasPrefix(ev.ID, "evt-") || len(ev.ID) != len("evt-")+16 {
		t.Errorf("event ID = %q, want evt- plus 16 hex chars", ev.ID)
	}
	if ev.Timestamp == 0 {
		t.Error("timestamp should be set")
	}
}

func TestAuditSkipsUnconfiguredResolver(t *testing.T) {
	var nilResolver *Resolver
	nilResolver.audit("x", "y") // must not panic

	r := NewResolver(Options{})
	r.audit("x", "y") // nil store: must not panic
}

func TestResolveDefaultDecryptRejectsMalformedBlock(t *testing.T) {
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "")
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", "")
	store := newFakeStore()
	store.set("k", "not-a-vault-block", 1)
	r := NewResolver(Options{Store: store, RepoRoot: t.TempDir()})
	_, err := r.Resolve(context.Background(), "k")
	if err == nil || !strings.Contains(err.Error(), "INVALID_VAULT_PAYLOAD") {
		t.Errorf("expected INVALID_VAULT_PAYLOAD from the default decrypt path, got %v", err)
	}
}

func TestResolveDefaultDecryptWithoutPasswordSource(t *testing.T) {
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "")
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", "")
	store := newFakeStore()
	store.set("k", "$ANSIBLE_VAULT;1.1;AES256\n61626364\n", 1)
	r := NewResolver(Options{Store: store, RepoRoot: t.TempDir()})
	_, err := r.Resolve(context.Background(), "k")
	if err == nil || !strings.Contains(err.Error(), "no vault password source configured") {
		t.Errorf("expected a loud missing-password error, got %v", err)
	}
}
