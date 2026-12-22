package sshca

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// requestWithContext sends one request through mux with a caller-supplied
// context, for the canceled-request arms.
func requestWithContext(t *testing.T, mux *http.ServeMux, ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func canceledContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// TestStateRevokedMapNormalized covers state.go:44-45: an explicit JSON null
// overwrites the pre-initialised map with nil and must be normalized, while a
// missing field keeps the map as opened.
func TestStateRevokedMapNormalized(t *testing.T) {
	cases := map[string]string{
		"explicit null": `{"issued":[],"revoked":null}`,
		"missing field": `{"issued":[]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "sshca")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			ca, err := Open(dir, fixedOptions())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if ca.state.Revoked == nil {
				t.Fatal("revoked map is nil after Open")
			}
			if got := ca.Status().RevokedCount; got != 0 {
				t.Fatalf("revoked count = %d, want 0", got)
			}
		})
	}
}

// TestIssueHostRenameFailure covers state.go:96-97: a rename failure is
// reported, the record is rolled back, and the CA keeps working afterwards.
func TestIssueHostRenameFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	statePath := filepath.Join(dir, stateFile)
	if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove state: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("replace state file with a directory: %v", err)
	}
	_, err := ca.IssueHost(context.Background(), Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	if err == nil || !strings.Contains(err.Error(), "rename") {
		t.Fatalf("err = %v, want a rename failure", err)
	}
	if list := ca.List(); len(list) != 0 {
		t.Fatalf("failed issue left records behind: %+v", list)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state directory: %v", err)
	}
	issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	if list := ca.List(); len(list) != 1 {
		t.Fatalf("list after the state path recovered = %+v, want one record", list)
	}
}

// TestAPIIssueErrorArms covers api.go:173-174 (canceled) and api.go:178
// (internal error, with no path echoed in the body).
func TestAPIIssueErrorArms(t *testing.T) {
	ca, mux := newAPITestMux(t)
	body := fmt.Sprintf(`{"publicKey":%q,"principals":["host.example"]}`, validPublicKey(t))

	rec := requestWithContext(t, mux, canceledContext(t), http.MethodPost, "/api/sshca/certificates", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("canceled issue code = %d, want 400, body %s", rec.Code, rec.Body)
	}
	if got := decodeAPI[map[string]string](t, rec)["error"]; got != "request canceled" {
		t.Fatalf("canceled issue error = %q, want request canceled", got)
	}

	if err := os.Chmod(ca.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ca.dir, 0o700) })
	rec = apiRequest(t, mux, http.MethodPost, "/api/sshca/certificates", body)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("read-only issue code = %d, want 500, body %s", rec.Code, rec.Body)
	}
	if got := decodeAPI[map[string]string](t, rec)["error"]; got != "could not issue the certificate" {
		t.Fatalf("read-only issue error = %q", got)
	}
	if leaked := rec.Body.String(); strings.Contains(leaked, ca.dir) || strings.Contains(leaked, stateFile) {
		t.Fatalf("internal error leaked a path: %s", leaked)
	}
}

// TestAPIRevokeErrorArms covers api.go:209-210 (canceled) and api.go:212
// (internal error).
func TestAPIRevokeErrorArms(t *testing.T) {
	ca, mux := newAPITestMux(t)
	issued := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	path := "/api/sshca/certificates/" + issued.Serial

	rec := requestWithContext(t, mux, canceledContext(t), http.MethodDelete, path, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("canceled revoke code = %d, want 400, body %s", rec.Code, rec.Body)
	}
	if got := decodeAPI[map[string]string](t, rec)["error"]; got != "request canceled" {
		t.Fatalf("canceled revoke error = %q, want request canceled", got)
	}

	if err := os.Chmod(ca.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ca.dir, 0o700) })
	rec = apiRequest(t, mux, http.MethodDelete, path, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("read-only revoke code = %d, want 500, body %s", rec.Code, rec.Body)
	}
	if got := decodeAPI[map[string]string](t, rec)["error"]; got != "could not revoke the certificate" {
		t.Fatalf("read-only revoke error = %q", got)
	}
}

// TestOpenReadCAMaterialError covers ca.go:140-141: an unreadable CA material
// path is reported as such instead of being treated as absent.
func TestOpenReadCAMaterialError(t *testing.T) {
	_, dir := newCA(t, fixedOptions())
	keyPath := filepath.Join(dir, keyFile)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(keyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil || !strings.Contains(err.Error(), "read CA material") {
		t.Fatalf("err = %v, want a read CA material error", err)
	}
}

// Coverage ceilings: every remaining zero block is a defensive arm behind a
// condition that cannot be produced offline through a public handle.
//
// state.go:55 - caState is plain data (strings, times, slices, maps) - json.MarshalIndent cannot fail on it.
// state.go:82 - tmp.Chmod on the fd os.CreateTemp just returned - the fd is open and the mode is valid.
// state.go:86 - tmp.Write to a fresh local temp file - only a full disk or failing filesystem can error.
// state.go:90 - tmp.Sync on the same temp fd - same filesystem-fault ceiling.
// state.go:94 - tmp.Close on the same temp fd - close only fails on a filesystem error.
// ca.go:152 - os.Stat right after os.ReadFile succeeded - only a TOCTOU unlink between the two calls can fail it.
// ca.go:180 - ed25519.GenerateKey(rand.Reader) - crypto/rand does not fail in a normal process.
// ca.go:184 - ssh.NewSignerFromKey on an ed25519 key - the key type is always supported.
// ca.go:188 - ssh.MarshalPrivateKey on an ed25519 key - the key type is always supported.
// ca.go:194 - public-key write right after the private key write in the same directory - the directory is already proven writable.
// ca.go:237 - nextSerialLocked only fails when rand.Read fails - same crypto/rand ceiling.
// ca.go:250 - rand.Read of the certificate nonce - same crypto/rand ceiling.
// ca.go:257 - len(cert.Marshal()) < 4 - a marshaled certificate is always far longer than 4 bytes.
// ca.go:261 - signer.Sign over an in-memory payload with a local ed25519 key - signing is deterministic and only rand.Read can fail.
// ca.go:289 - rand.Read of the serial - same crypto/rand ceiling.
