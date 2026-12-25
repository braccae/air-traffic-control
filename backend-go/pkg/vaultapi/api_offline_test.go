package vaultapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

func newVaultMux(t *testing.T, api *API) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	return mux
}

func jsonRequest(t *testing.T, mux *http.ServeMux, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = strings.NewReader(string(data))
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func assertStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body.String())
	}
}

func TestNewAPIDefaults(t *testing.T) {
	t.Setenv("SUDO_USER", "sudo-user")
	t.Setenv("USER", "regular-user")
	if api, err := NewAPI(Options{}); err != nil || api.defaultActor != "sudo-user" || api.defaultHost != "n/a" {
		t.Fatalf("sudo default: api=%+v err=%v", api, err)
	}
	t.Setenv("SUDO_USER", "")
	if api, _ := NewAPI(Options{}); api.defaultActor != "regular-user" {
		t.Fatalf("user default = %q", api.defaultActor)
	}
	t.Setenv("USER", "")
	if api, _ := NewAPI(Options{}); api.defaultActor != "atc-coordinator" {
		t.Fatalf("fallback default = %q", api.defaultActor)
	}
}

func TestHandleStatus(t *testing.T) {
	clearVaultEnv(t)
	api, _, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)

	rec := jsonRequest(t, mux, http.MethodGet, "/api/vault/status", nil)
	assertStatus(t, rec, http.StatusOK)
	if res := decodeResponse(t, rec); res["hasPasswordSource"] != false || res["source"] != "ask_password" {
		t.Fatalf("unexpected status payload: %v", res)
	}

	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/status", nil), http.StatusMethodNotAllowed)
}

func TestHandleAuditBranches(t *testing.T) {
	mux := newVaultMux(t, &API{})
	rec := jsonRequest(t, mux, http.MethodGet, "/api/vault/audit", nil)
	assertStatus(t, rec, http.StatusOK)
	if res := decodeResponse(t, rec); res["total"] != float64(0) {
		t.Fatalf("unexpected audit payload: %v", res)
	}
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/audit", nil), http.StatusMethodNotAllowed)

	api, store, _ := setupTestVaultAPI(t)
	mux = newVaultMux(t, api)
	for _, ev := range []hostcache.VaultAuditEvent{
		{ID: "a1", Timestamp: 1, VariableName: "v1", Host: "h1"},
		{ID: "a2", Timestamp: 2, VariableName: "v2", Host: "h2"},
	} {
		if err := store.RecordVaultAuditEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int{
		"/api/vault/audit":             2,
		"/api/vault/audit?limit=1":     1,
		"/api/vault/audit?variable=v2": 1,
	} {
		rec := jsonRequest(t, mux, http.MethodGet, path, nil)
		assertStatus(t, rec, http.StatusOK)
		if res := decodeResponse(t, rec); int(res["total"].(float64)) != want {
			t.Errorf("%s: total = %v, want %d", path, res["total"], want)
		}
	}
}

func TestHandleVariablesErrors(t *testing.T) {
	clearVaultEnv(t)
	mux := newVaultMux(t, &API{})
	assertStatus(t, jsonRequest(t, mux, http.MethodGet, "/api/vault/variables", nil), http.StatusServiceUnavailable)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", "{}"), http.StatusServiceUnavailable)

	api, store, _ := setupTestVaultAPI(t)
	mux = newVaultMux(t, api)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", "{not json"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", `{"name":"bad-name","value":"v"}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", `{"name":"ok_name","value":""}`), http.StatusBadRequest)

	if err := store.UpsertVaultVariable("dup", "dup: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", `{"name":"dup","value":"v"}`), http.StatusConflict)
	// No password source is configured, so encryption fails before any write.
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", `{"name":"no_pass","value":"v"}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables", "{}"), http.StatusMethodNotAllowed)
}

func TestHandleVariablesCreateOffline(t *testing.T) {
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	installFakeAnsibleVault(t, `printf 'x: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)

	for _, body := range []string{
		`{"varName":"from_var","plaintext":"v","password":"p"}`,
		`{"variableName":"from_variable","payload":"v","password":"p"}`,
		`{"key":"from_key","value":"v","password":"p"}`,
	} {
		rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/variables", body)
		assertStatus(t, rec, http.StatusCreated)
		if variable, ok := decodeResponse(t, rec)["variable"].(map[string]any); !ok || variable["maskedValue"] == "" {
			t.Fatalf("unexpected create payload for %s", body)
		}
	}
	for _, name := range []string{"from_var", "from_variable", "from_key"} {
		if _, found, err := store.GetVaultVariable(name); err != nil || !found {
			t.Errorf("variable %q not persisted: found=%v err=%v", name, found, err)
		}
	}
	if events, err := store.GetVaultAuditEvents("", "", 10); err != nil || len(events) != 3 {
		t.Errorf("audit events = %d, err = %v; want 3", len(events), err)
	}
}

func TestHandleVariableSubtreeErrors(t *testing.T) {
	clearVaultEnv(t)
	mux := newVaultMux(t, &API{})
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		assertStatus(t, jsonRequest(t, mux, method, "/api/vault/variables/x", "{}"), http.StatusServiceUnavailable)
	}

	api, store, _ := setupTestVaultAPI(t)
	mux = newVaultMux(t, api)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/", "{}"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/a/b", "{}"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/bad-name", "{}"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/missing", "{}"), http.StatusNotFound)

	for _, name := range []string{"existing", "taken"} {
		if err := store.UpsertVaultVariable(name, name+": !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"); err != nil {
			t.Fatal(err)
		}
	}
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/existing", "{not json"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/existing", `{"newName":"bad-name"}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/existing", `{"newName":"taken"}`), http.StatusConflict)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/existing", `{"value":""}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/existing", `{"value":"new"}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/variables/existing", "{}"), http.StatusMethodNotAllowed)
	assertStatus(t, jsonRequest(t, mux, http.MethodDelete, "/api/vault/variables/missing", nil), http.StatusNotFound)

	// Rename-only re-frames the stored ciphertext, which must be extractable.
	if err := store.UpsertVaultVariable("broken", "not a vault block"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/broken", `{"newName":"renamed"}`), http.StatusBadRequest)
}

func TestHandleVariableSubtreeSuccess(t *testing.T) {
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	installFakeAnsibleVault(t, `printf 'x: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)

	if err := store.UpsertVaultVariable("old_name", "old_name: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/old_name", `{"newName":"new_name"}`), http.StatusOK)
	if _, found, _ := store.GetVaultVariable("old_name"); found {
		t.Fatalf("old variable should be gone after rename")
	}
	if _, found, _ := store.GetVaultVariable("new_name"); !found {
		t.Fatalf("renamed variable should exist")
	}

	assertStatus(t, jsonRequest(t, mux, http.MethodPut, "/api/vault/variables/new_name", `{"value":"fresh","password":"p"}`), http.StatusOK)

	rec := jsonRequest(t, mux, http.MethodDelete, "/api/vault/variables/new_name", nil)
	assertStatus(t, rec, http.StatusOK)
	if res := decodeResponse(t, rec); res["deleted"] != true || res["name"] != "new_name" {
		t.Fatalf("unexpected delete payload: %v", res)
	}
}

func TestHandleEncryptBranches(t *testing.T) {
	clearVaultEnv(t)
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)

	assertStatus(t, jsonRequest(t, mux, http.MethodGet, "/api/vault/encrypt", nil), http.StatusMethodNotAllowed)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", "{not json"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", `{"varName":"x"}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", `{"plaintext":"v"}`), http.StatusBadRequest)

	installFakeAnsibleVault(t, `printf 'x: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)

	// Without a variable name nothing is persisted.
	rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", `{"value":"v","password":"p"}`)
	assertStatus(t, rec, http.StatusOK)
	if decodeResponse(t, rec)["vaultBlock"] == "" {
		t.Fatalf("missing vaultBlock")
	}
	if vars, err := store.ListVaultVariables(); err != nil || len(vars) != 0 {
		t.Fatalf("expected no persisted variables, got %d (err=%v)", len(vars), err)
	}

	// The "name" alias names and persists the variable, and audits the action.
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/encrypt", `{"payload":"v","name":"enc_var","password":"p"}`), http.StatusOK)
	if _, found, _ := store.GetVaultVariable("enc_var"); !found {
		t.Fatalf("enc_var was not persisted")
	}
	if events, err := store.GetVaultAuditEvents("enc_var", "", 10); err != nil || len(events) != 1 {
		t.Fatalf("audit events = %d, err = %v; want 1", len(events), err)
	}
}

func TestHandleDecryptBranches(t *testing.T) {
	clearVaultEnv(t)
	api, store, _ := setupTestVaultAPI(t)
	mux := newVaultMux(t, api)
	payload := "my_var: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"

	assertStatus(t, jsonRequest(t, mux, http.MethodGet, "/api/vault/decrypt", nil), http.StatusMethodNotAllowed)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", "{not json"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", "{}"), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", `{"vaultBlock":"no header","password":"p"}`), http.StatusBadRequest)
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", map[string]string{"vaultBlock": payload}), http.StatusBadRequest)
	for _, badName := range []string{"@x", "-name", "foo bar", "a\nb"} {
		body := map[string]string{"vaultBlock": payload, "password": "p", "varName": badName}
		assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", body), http.StatusBadRequest)
	}
	if events, err := store.GetVaultAuditEvents("", "", 10); err != nil || len(events) != 0 {
		t.Fatalf("rejected decrypt requests should not write audit events: events=%d err=%v", len(events), err)
	}

	installFakeAnsibleVault(t, `last=""; for arg in "$@"; do last="$arg"; done; printf 'top-secret' > "$last"`)

	rec := jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", map[string]string{"vaultBlock": payload, "password": "p"})
	assertStatus(t, rec, http.StatusOK)
	if res := decodeResponse(t, rec); res["plaintext"] != "top-secret" {
		t.Fatalf("unexpected decrypt payload: %v", res)
	}
	events, err := store.GetVaultAuditEvents("my_var", "", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("audit events = %d, err = %v; want 1", len(events), err)
	}
	if ev := events[0]; ev.Actor != "test-actor" || ev.Host != "test-host" || ev.Action != "POST /api/vault/decrypt" || ev.PasswordSource != "inline" {
		t.Fatalf("unexpected audit event: %+v", ev)
	}

	// Explicit metadata wins, and an env password is reported as the source.
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "env-pass")
	body := map[string]string{"vaultBlock": payload, "varName": "named", "host": "explicit-host", "actor": "explicit-actor", "action": "custom-action"}
	assertStatus(t, jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", body), http.StatusOK)
	events, err = store.GetVaultAuditEvents("named", "explicit-host", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("audit events = %d, err = %v; want 1", len(events), err)
	}
	if ev := events[0]; ev.Actor != "explicit-actor" || ev.Action != "custom-action" || ev.PasswordSource != "env" {
		t.Fatalf("unexpected audit event: %+v", ev)
	}

	// An extracted fallback name that fails validation is normalized to "unnamed".
	installFakeAnsibleVault(t, `last=""; for arg in "$@"; do last="$arg"; done; printf 'top-secret' > "$last"`)
	badPayload := "1bad: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"
	rec = jsonRequest(t, mux, http.MethodPost, "/api/vault/decrypt", map[string]string{"vaultBlock": badPayload, "password": "p"})
	assertStatus(t, rec, http.StatusOK)
	if events, err := store.GetVaultAuditEvents("unnamed", "", 10); err != nil || len(events) != 1 {
		t.Fatalf("unnamed fallback audit events = %d, err = %v; want 1", len(events), err)
	}
}
