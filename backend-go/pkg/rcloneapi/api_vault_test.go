package rcloneapi

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// fakeVaultScript emulates `ansible-vault encrypt_string` and `decrypt` well
// enough for the rclone API: the "ciphertext" payload is the hex plaintext, so
// decrypt can round-trip it without any key material.
const fakeVaultScript = `
case "$1" in
  encrypt_string)
    plain=$(cat)
    printf 'fake: !vault |\n%s\n%s\n' '$ANSIBLE_VAULT;1.1;AES256' "$plain"
    ;;
  decrypt)
    for a in "$@"; do payload="$a"; done
    { read -r header; read -r line; } < "$payload"
    printf '%s' "$line" > "$payload.next" && mv "$payload.next" "$payload"
    ;;
  *)
    exit 1
    ;;
esac
`

func clearVaultEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "")
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", "")
}

func installFakeAnsibleVault(t *testing.T, script string) {
	t.Helper()
	installFakeBinary(t, "ansible-vault", script)
}

func seedVaultVariable(t *testing.T, store *hostcache.Store, name, hexPlaintext string) {
	t.Helper()
	if err := store.UpsertVaultVariable(name, "$ANSIBLE_VAULT;1.1;AES256\n"+hexPlaintext); err != nil {
		t.Fatalf("seed vault variable %s: %v", name, err)
	}
}

func TestDeserializeRemoteConfigVault(t *testing.T) {
	clearVaultEnv(t)
	installFakeAnsibleVault(t, fakeVaultScript)
	api, store, _, _ := setupTestRcloneAPI(t)
	seedVaultVariable(t, store, "rclone_demo_key", "deadbeef")

	got, err := api.deserializeRemoteConfig(context.Background(),
		`{"access_key_id":"vault:rclone_demo_key","endpoint":"https://s3.example"}`,
		"pw", "", "rclone.verifyRemote:demo")
	if err != nil {
		t.Fatalf("deserializeRemoteConfig: %v", err)
	}
	if got["access_key_id"] != "deadbeef" || got["endpoint"] != "https://s3.example" {
		t.Fatalf("deserialized fields = %v", got)
	}

	events, err := store.GetVaultAuditEvents("rclone_demo_key", "coordinator", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("audit events = %v, %v; want exactly one", events, err)
	}
	ev := events[0]
	if ev.Actor != "test-actor" || ev.Action != "rclone.verifyRemote:demo" || ev.PasswordSource != "inline" {
		t.Fatalf("audit event = %+v", ev)
	}
}

func TestDeserializeRemoteConfigPasswordFromEnv(t *testing.T) {
	clearVaultEnv(t)
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "env-pass")
	installFakeAnsibleVault(t, fakeVaultScript)
	api, store, _, _ := setupTestRcloneAPI(t)
	seedVaultVariable(t, store, "rclone_env_key", "cafebabe")

	got, err := api.deserializeRemoteConfig(context.Background(), `{"k":"vault:rclone_env_key"}`, "", "", "install")
	if err != nil || got["k"] != "cafebabe" {
		t.Fatalf("deserializeRemoteConfig = %v, %v", got, err)
	}
	events, _ := store.GetVaultAuditEvents("rclone_env_key", "coordinator", 10)
	if len(events) != 1 || events[0].PasswordSource != "env" {
		t.Fatalf("audit events = %+v, want env password source", events)
	}
}

func TestDeserializeRemoteConfigErrors(t *testing.T) {
	t.Run("vault lookup error", func(t *testing.T) {
		api, store, _, _ := setupTestRcloneAPI(t)
		_ = store.SQLDB().Close()
		if _, err := api.deserializeRemoteConfig(context.Background(), `{"k":"vault:some_var"}`, "", "", "x"); err == nil {
			t.Fatal("expected lookup error")
		}
	})

	t.Run("invalid vault payload", func(t *testing.T) {
		api, store, _, _ := setupTestRcloneAPI(t)
		if err := store.UpsertVaultVariable("broken_var", "not-a-vault-block"); err != nil {
			t.Fatalf("seed vault variable: %v", err)
		}
		if _, err := api.deserializeRemoteConfig(context.Background(), `{"k":"vault:broken_var"}`, "pw", "", "x"); err == nil {
			t.Fatal("expected decrypt error")
		}
	})

	t.Run("missing password", func(t *testing.T) {
		clearVaultEnv(t)
		api, store, _, _ := setupTestRcloneAPI(t)
		seedVaultVariable(t, store, "rclone_no_pass", "deadbeef")
		if _, err := api.deserializeRemoteConfig(context.Background(), `{"k":"vault:rclone_no_pass"}`, "", "", "x"); err == nil {
			t.Fatal("expected password required error")
		}
	})
}

func TestDeserializeRemoteConfigConcurrent(t *testing.T) {
	clearVaultEnv(t)
	installFakeAnsibleVault(t, fakeVaultScript)
	api, store, _, _ := setupTestRcloneAPI(t)
	seedVaultVariable(t, store, "rclone_shared_key", "deadbeef")

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := api.deserializeRemoteConfig(context.Background(), `{"k":"vault:rclone_shared_key"}`, "pw", "", "concurrent")
			if err != nil {
				errs <- err
				return
			}
			if got["k"] != "deadbeef" {
				errs <- fmt.Errorf("k = %q, want deadbeef", got["k"])
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent deserialize: %v", err)
	}
}
