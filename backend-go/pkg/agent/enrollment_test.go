package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/agent"
)

func TestFileEnrollmentStoreOneTimeUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment.json")
	store, err := agent.OpenFileEnrollmentStore(path)
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	ctx := context.Background()

	token, rec, err := store.Create(ctx, "node-a", time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if token == "" || rec.HostID != "node-a" || rec.TokenHash == "" {
		t.Fatalf("unexpected record: %+v token=%q", rec, token)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	if strings.Contains(string(raw), token) {
		t.Error("plaintext enrollment token must never be persisted")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("enrollment store mode = %v, %v; want 0600", info, err)
	}

	hostID, err := store.Consume(ctx, token)
	if err != nil || hostID != "node-a" {
		t.Fatalf("Consume = %q, %v", hostID, err)
	}
	if _, err := store.Consume(ctx, token); !errors.Is(err, agent.ErrEnrollmentTokenInvalid) {
		t.Errorf("second Consume = %v, want ErrEnrollmentTokenInvalid", err)
	}
	if _, err := store.Consume(ctx, "unknown"); !errors.Is(err, agent.ErrEnrollmentTokenInvalid) {
		t.Errorf("unknown token = %v, want ErrEnrollmentTokenInvalid", err)
	}

	// The used state survives a reopen.
	reopened, err := agent.OpenFileEnrollmentStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, err := reopened.Consume(ctx, token); !errors.Is(err, agent.ErrEnrollmentTokenInvalid) {
		t.Errorf("Consume after reopen = %v, want ErrEnrollmentTokenInvalid", err)
	}
}

func TestFileEnrollmentStoreValidation(t *testing.T) {
	store, err := agent.OpenFileEnrollmentStore(filepath.Join(t.TempDir(), "enrollment.json"))
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	ctx := context.Background()

	if _, _, err := store.Create(ctx, "", time.Hour); err == nil {
		t.Error("expected an error for an empty host ID")
	}
	if _, _, err := store.Create(ctx, "bad host", time.Hour); err == nil {
		t.Error("expected an error for an invalid host ID")
	}

	// A zero TTL falls back to the default rather than minting an expired token.
	token, _, err := store.Create(ctx, "node-a", 0)
	if err != nil {
		t.Fatalf("Create with zero TTL: %v", err)
	}
	if _, err := store.Consume(ctx, token); err != nil {
		t.Errorf("Consume with default TTL: %v", err)
	}

	if _, err := agent.OpenFileEnrollmentStore(""); err == nil {
		t.Error("expected an error for an empty path")
	}
}

func TestFileEnrollmentStoreExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment.json")
	store, err := agent.OpenFileEnrollmentStore(path)
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	token, _, err := store.Create(context.Background(), "node-a", time.Nanosecond)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := store.Consume(context.Background(), token); !errors.Is(err, agent.ErrEnrollmentTokenInvalid) {
		t.Errorf("expired token = %v, want ErrEnrollmentTokenInvalid", err)
	}
}
