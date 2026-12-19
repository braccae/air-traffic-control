package vaultapi

import (
	"net/http"
	"testing"
)

func TestHandleEncryptKeyAlias(t *testing.T) {
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	installFakeAnsibleVault(t, `printf 'alias_var: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)

	rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", `{"key":"alias_var","value":"v","password":"p"}`)
	assertStatus(t, rec, http.StatusOK)
	if _, found, err := store.GetVaultVariable("alias_var"); err != nil || !found {
		t.Fatalf("alias variable not persisted: found=%v err=%v", found, err)
	}
}

func TestHandleDecryptAuditsUnnamedVariable(t *testing.T) {
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	installFakeAnsibleVault(t, `last=""; for arg in "$@"; do last="$arg"; done; printf 'secret' > "$last"`)

	rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", map[string]string{
		"vaultBlock": "$ANSIBLE_VAULT;1.1;AES256\n31323334",
		"password":   "p",
	})
	assertStatus(t, rec, http.StatusOK)
	events, err := store.GetVaultAuditEvents("unnamed", "", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("audit events = %d, err = %v; want 1", len(events), err)
	}
}
