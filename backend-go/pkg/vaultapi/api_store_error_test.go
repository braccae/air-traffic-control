package vaultapi

import (
	"net/http"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// closeStorePool simulates the database going away mid-flight: every later
// query or execute on the store fails while the handlers keep running.
func closeStorePool(t *testing.T, store *hostcache.Store) {
	t.Helper()
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store pool: %v", err)
	}
}

// makeStoreReadOnly flips the single pooled SQLite connection to query_only so
// reads keep working while every write fails. A closed pool would error on the
// lookup first and never reach the write branches.
func makeStoreReadOnly(t *testing.T, store *hostcache.Store) {
	t.Helper()
	db := store.SQLDB()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA query_only = ON"); err != nil {
		t.Fatalf("set query_only: %v", err)
	}
}

func TestHandlersOnClosedStore(t *testing.T) {
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	installFakeAnsibleVault(t, `printf 'x: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)
	closeStorePool(t, store)

	if rec := jsonRequest(t, mux, http.MethodGet, "/api/vault/audit", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("audit status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if rec := jsonRequest(t, mux, http.MethodGet, "/api/vault/variables", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("list status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	// Encryption succeeds with an inline password, but persisting it fails.
	if rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", `{"name":"new_var","value":"v","password":"p"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("create status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerWriteFailuresOnReadOnlyStore(t *testing.T) {
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	installFakeAnsibleVault(t, `printf 'x: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)
	if err := store.UpsertVaultVariable("existing", "existing: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"); err != nil {
		t.Fatal(err)
	}
	makeStoreReadOnly(t, store)

	// The duplicate check reads fine, encryption runs, and only the insert fails.
	if rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", `{"name":"new_var","value":"v","password":"p"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("create status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	// The lookup succeeds and the update write fails.
	if rec := jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/existing", `{"value":"new","password":"p"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("update status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	// Encrypting with a name persists the result, and that write fails too.
	if rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", `{"plaintext":"v","varName":"enc_var","password":"p"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("encrypt status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
}

func TestRecordVaultAuditEventWithoutStore(t *testing.T) {
	api := &API{}
	// Must be a no-op rather than a nil-pointer panic.
	api.recordVaultAuditEvent(hostcache.VaultAuditEvent{ID: "no-store"})
}
