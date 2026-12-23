package sshca

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newAPITestMux(t *testing.T) (*CA, *http.ServeMux) {
	t.Helper()
	ca, _ := newCA(t, fixedOptions())
	mux := http.NewServeMux()
	NewAPI(APIOptions{CA: ca, Now: func() time.Time { return testNow }}).Register(mux)
	return ca, mux
}

func apiRequest(t *testing.T, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s %s Cache-Control = %q, want no-store", method, path, got)
	}
	return rec
}

func decodeAPI[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func validPublicKey(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey(t))))
}

type certificateListResponse struct {
	Certificates []certificateInfo `json:"certificates"`
}

func TestAPIStatus(t *testing.T) {
	ca, mux := newAPITestMux(t)
	rec := apiRequest(t, mux, http.MethodGet, "/api/sshca", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, body %s", rec.Code, rec.Body)
	}
	got, want := decodeAPI[Status](t, rec), ca.Status()
	if got.Fingerprint != want.Fingerprint || got.PublicKey != want.PublicKey {
		t.Fatalf("status = %+v, want key %+v", got, want)
	}
	if got.IssuedCount != 0 || got.RevokedCount != 0 {
		t.Fatalf("fresh status = %+v", got)
	}
	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/certificates", "")
	if list := decodeAPI[certificateListResponse](t, rec); list.Certificates == nil || len(list.Certificates) != 0 {
		t.Fatalf("empty list = %#v, want an empty array", list.Certificates)
	}
}

func TestAPINilCAAnswers503(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(APIOptions{}).Register(mux)
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/sshca", ""},
		{http.MethodPost, "/api/sshca", ""},
		{http.MethodGet, "/api/sshca/certificates", ""},
		{http.MethodPost, "/api/sshca/certificates", `{"publicKey":"x","principals":["h"]}`},
		{http.MethodPost, "/api/sshca/user-certificates", `{"publicKey":"x","principals":["alice"]}`},
		{http.MethodGet, "/api/sshca/user-certificates", ""},
		{http.MethodDelete, "/api/sshca/certificates/1", ""},
		{http.MethodGet, "/api/sshca/known-hosts", ""},
		{http.MethodPost, "/api/sshca/known-hosts", `{"host":"*"}`},
		{http.MethodGet, "/api/sshca/krl", ""},
	}
	for _, tc := range cases {
		rec := apiRequest(t, mux, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s code = %d, want 503", tc.method, tc.path, rec.Code)
		}
		if body := decodeAPI[map[string]string](t, rec); !strings.Contains(body["error"], "SSH CA") {
			t.Fatalf("%s %s error = %q, want it to name the SSH CA", tc.method, tc.path, body["error"])
		}
	}
}

func TestAPIIssueThenListAndRevoke(t *testing.T) {
	_, mux := newAPITestMux(t)
	body := fmt.Sprintf(`{"publicKey":%q,"principals":["host.example","10.0.0.5"],"keyId":"web","ttlSeconds":86400}`, validPublicKey(t))
	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/certificates", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue code = %d, body %s", rec.Code, rec.Body)
	}
	issued := decodeAPI[issueResponse](t, rec)
	if issued.Serial == "" || issued.AuthorizedKey == "" || issued.KeyID != "web" || issued.NotAfter == "" {
		t.Fatalf("issue response = %+v", issued)
	}
	if strings.Contains(rec.Body.String(), "PRIVATE KEY") || strings.Contains(rec.Body.String(), "privateKey") {
		t.Fatalf("issue response leaked a private key: %s", rec.Body)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(issued.AuthorizedKey))
	if err != nil {
		t.Fatalf("parse authorizedKey: %v", err)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.HostCert {
		t.Fatalf("authorizedKey = %T, want a host certificate", key)
	}
	if got := strings.Join(cert.ValidPrincipals, ","); got != "host.example,10.0.0.5" {
		t.Fatalf("certificate principals = %q", got)
	}

	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/certificates", "")
	list := decodeAPI[certificateListResponse](t, rec)
	if len(list.Certificates) != 1 || list.Certificates[0].Serial != issued.Serial || list.Certificates[0].Revoked {
		t.Fatalf("list = %+v", list.Certificates)
	}

	path := "/api/sshca/certificates/" + issued.Serial + "?reason=rotated"
	rec = apiRequest(t, mux, http.MethodDelete, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke code = %d, body %s", rec.Code, rec.Body)
	}
	if got := decodeAPI[map[string]any](t, rec); got["revoked"] != true || got["serial"] != issued.Serial {
		t.Fatalf("revoke response = %v", got)
	}
	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/certificates", "")
	list = decodeAPI[certificateListResponse](t, rec)
	if len(list.Certificates) != 1 || !list.Certificates[0].Revoked || list.Certificates[0].RevokedReason != "rotated" {
		t.Fatalf("list after revoke = %+v", list.Certificates)
	}

	rec = apiRequest(t, mux, http.MethodDelete, "/api/sshca/certificates/"+issued.Serial, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second revoke code = %d, want idempotent 200", rec.Code)
	}
	rec = apiRequest(t, mux, http.MethodDelete, "/api/sshca/certificates/0", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown serial code = %d, want 404", rec.Code)
	}
}

func TestAPIIssueBadRequests(t *testing.T) {
	ca, mux := newAPITestMux(t)
	pub := validPublicKey(t)
	certLine := string(issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"host.example"}}).AuthorizedKey)
	many := make([]string, maxPrincipals+1)
	for i := range many {
		many[i] = fmt.Sprintf("host%d.example", i)
	}
	manyJSON, err := json.Marshal(many)
	if err != nil {
		t.Fatalf("marshal principals: %v", err)
	}
	cases := []struct{ name, body string }{
		{"missing publicKey", `{"principals":["host.example"]}`},
		{"garbage publicKey", `{"publicKey":"not-a-key","principals":["host.example"]}`},
		{"certificate publicKey", fmt.Sprintf(`{"publicKey":%q,"principals":["host.example"]}`, certLine)},
		{"zero principals", fmt.Sprintf(`{"publicKey":%q}`, pub)},
		{"too many principals", fmt.Sprintf(`{"publicKey":%q,"principals":%s}`, pub, manyJSON)},
		{"comma principal", fmt.Sprintf(`{"publicKey":%q,"principals":["a,b"]}`, pub)},
		{"zero ttl", fmt.Sprintf(`{"publicKey":%q,"principals":["h"],"ttlSeconds":0}`, pub)},
		{"negative ttl", fmt.Sprintf(`{"publicKey":%q,"principals":["h"],"ttlSeconds":-1}`, pub)},
		{"malformed JSON", `{"publicKey":`},
		{"unknown field", fmt.Sprintf(`{"publicKey":%q,"principals":["h"],"nope":true}`, pub)},
		{"trailing garbage", fmt.Sprintf(`{"publicKey":%q,"principals":["h"]} {}`, pub)},
		{"too large", `{"publicKey":"` + strings.Repeat("a", maxBodyBytes) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/certificates", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, body %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestAPIIssueDefaults(t *testing.T) {
	_, mux := newAPITestMux(t)
	body := fmt.Sprintf(`{"publicKey":%q,"principals":["host.example"]}`, validPublicKey(t))
	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/certificates", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue code = %d, body %s", rec.Code, rec.Body)
	}
	issued := decodeAPI[issueResponse](t, rec)
	if issued.KeyID != "atc-host:host.example" {
		t.Fatalf("default keyId = %q", issued.KeyID)
	}
	got, err := time.Parse(time.RFC3339, issued.NotAfter)
	if err != nil {
		t.Fatalf("parse notAfter %q: %v", issued.NotAfter, err)
	}
	if want := testNow.Add(30 * 24 * time.Hour); !got.Equal(want) {
		t.Fatalf("default notAfter = %v, want %v", got, want)
	}
}

func TestAPIRegisterNilIsNoOp(t *testing.T) {
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	NewAPI(APIOptions{}).Register(nil)
}

func TestAPIRevokeBadRequests(t *testing.T) {
	_, mux := newAPITestMux(t)
	for _, path := range []string{
		"/api/sshca/certificates/not-a-number",
		"/api/sshca/certificates/1/2",
		"/api/sshca/certificates/1?reason=" + strings.Repeat("r", maxReasonChars+1),
	} {
		if rec := apiRequest(t, mux, http.MethodDelete, path, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s code = %d, want 400", path, rec.Code)
		}
	}
}

func assertAuthorityLine(t *testing.T, line, pattern string) {
	t.Helper()
	fields := strings.Fields(line)
	if len(fields) != 4 || fields[0] != "@cert-authority" || fields[1] != pattern {
		t.Fatalf("authority line = %q, want pattern %q", line, pattern)
	}
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(fields[2:], " "))); err != nil {
		t.Fatalf("parse authority key from %q: %v", line, err)
	}
}

func TestAPIKnownHosts(t *testing.T) {
	_, mux := newAPITestMux(t)
	rec := apiRequest(t, mux, http.MethodGet, "/api/sshca/known-hosts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain" {
		t.Fatalf("Content-Type = %q, want text/plain", got)
	}
	assertAuthorityLine(t, strings.TrimSpace(rec.Body.String()), "*")

	pattern := "*.home"
	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/known-hosts?host="+url.QueryEscape(pattern), "")
	assertAuthorityLine(t, strings.TrimSpace(rec.Body.String()), pattern)

	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/known-hosts?host=", "")
	assertAuthorityLine(t, strings.TrimSpace(rec.Body.String()), "*")

	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/known-hosts?host="+url.QueryEscape(strings.Repeat("a", maxHostChars+1)), "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("over-length host code = %d, want 400", rec.Code)
	}
}

func TestAPIKRL(t *testing.T) {
	ca, mux := newAPITestMux(t)
	rec := apiRequest(t, mux, http.MethodGet, "/api/sshca/krl", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", got)
	}
	want, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	if !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("body = %x, want the CA KRL %x", rec.Body.Bytes(), want)
	}
}

func TestAPIKRLError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sshca")
	seedState(t, dir, caState{Revoked: map[string]revokedRecord{
		"not-a-serial": {NotAfter: testNow.Add(time.Hour)},
	}})
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	mux := http.NewServeMux()
	NewAPI(APIOptions{CA: ca}).Register(mux)
	rec := apiRequest(t, mux, http.MethodGet, "/api/sshca/krl", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500, body %s", rec.Code, rec.Body)
	}
	if body := rec.Body.String(); strings.Contains(body, "not-a-serial") || strings.Contains(body, "uint64") {
		t.Fatalf("body leaked the internal error: %s", body)
	}
}

func TestAPIMethodNotAllowed(t *testing.T) {
	_, mux := newAPITestMux(t)
	cases := []struct{ method, path, allow string }{
		{http.MethodPost, "/api/sshca", http.MethodGet},
		{http.MethodPut, "/api/sshca/certificates", http.MethodGet + ", " + http.MethodPost},
		{http.MethodGet, "/api/sshca/certificates/1", http.MethodDelete},
		{http.MethodGet, "/api/sshca/user-certificates", http.MethodPost},
		{http.MethodPut, "/api/sshca/known-hosts", http.MethodGet + ", " + http.MethodPost},
		{http.MethodPost, "/api/sshca/krl", http.MethodGet},
	}
	for _, tc := range cases {
		rec := apiRequest(t, mux, tc.method, tc.path, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s code = %d, want 405", tc.method, tc.path, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != tc.allow {
			t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.path, got, tc.allow)
		}
	}
}

func TestAPIUnknownPathIs404(t *testing.T) {
	_, mux := newAPITestMux(t)
	for _, path := range []string{"/api/sshca/nope", "/api/sshca/"} {
		if rec := apiRequest(t, mux, http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("%s code = %d, want 404", path, rec.Code)
		}
	}
}

func TestAPIUserCertificates(t *testing.T) {
	_, mux := newAPITestMux(t)
	body := fmt.Sprintf(`{"publicKey":%q,"principals":["alice"],"keyId":"alice@corp","ttlSeconds":3600}`, validPublicKey(t))
	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/user-certificates", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue code = %d, body %s", rec.Code, rec.Body)
	}
	issued := decodeAPI[issueResponse](t, rec)
	if issued.Serial == "" || issued.AuthorizedKey == "" || issued.KeyID != "alice@corp" || issued.NotAfter == "" {
		t.Fatalf("issue response = %+v", issued)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(issued.AuthorizedKey))
	if err != nil {
		t.Fatalf("parse authorizedKey: %v", err)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert {
		t.Fatalf("authorizedKey = %T, want a user certificate", key)
	}
	if got := strings.Join(cert.ValidPrincipals, ","); got != "alice" {
		t.Fatalf("certificate principals = %q", got)
	}

	hostBody := fmt.Sprintf(`{"publicKey":%q,"principals":["web.home"]}`, validPublicKey(t))
	rec = apiRequest(t, mux, http.MethodPost, "/api/sshca/certificates", hostBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("host issue code = %d, body %s", rec.Code, rec.Body)
	}
	hostIssued := decodeAPI[issueResponse](t, rec)
	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/certificates", "")
	types := map[string]string{}
	for _, info := range decodeAPI[certificateListResponse](t, rec).Certificates {
		types[info.Serial] = info.CertType
	}
	if types[issued.Serial] != "user" || types[hostIssued.Serial] != "host" {
		t.Fatalf("list types = %v, want user %q and host %q", types, issued.Serial, hostIssued.Serial)
	}
}

func TestAPIUserIssueBadRequests(t *testing.T) {
	ca, mux := newAPITestMux(t)
	pub := validPublicKey(t)
	certLine := string(issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}}).AuthorizedKey)
	cases := []struct{ name, body string }{
		{"missing publicKey", `{"principals":["alice"]}`},
		{"garbage publicKey", `{"publicKey":"not-a-key","principals":["alice"]}`},
		{"certificate publicKey", fmt.Sprintf(`{"publicKey":%q,"principals":["alice"]}`, certLine)},
		{"zero principals", fmt.Sprintf(`{"publicKey":%q}`, pub)},
		{"comma principal", fmt.Sprintf(`{"publicKey":%q,"principals":["a,b"]}`, pub)},
		{"zero ttl", fmt.Sprintf(`{"publicKey":%q,"principals":["alice"],"ttlSeconds":0}`, pub)},
		{"malformed JSON", `{"publicKey":`},
		{"unknown field", fmt.Sprintf(`{"publicKey":%q,"principals":["alice"],"nope":true}`, pub)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/user-certificates", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, body %s", rec.Code, rec.Body)
			}
		})
	}
}

// authorityLineOf parses the `line` field of a trust response.
func authorityLineOf(t *testing.T, body map[string]any) string {
	t.Helper()
	line, _ := body["line"].(string)
	if line == "" {
		t.Fatalf("trust response has no line: %v", body)
	}
	return line
}

func TestAPITrustKnownHosts(t *testing.T) {
	_, mux := newAPITestMux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	wantFile := filepath.Join(home, ".ssh", "known_hosts")

	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", `{"host":" *.home "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("trust code = %d, body %s", rec.Code, rec.Body)
	}
	body := decodeAPI[map[string]any](t, rec)
	if body["file"] != wantFile {
		t.Fatalf("file = %v, want %q", body["file"], wantFile)
	}
	line := authorityLineOf(t, body)
	assertAuthorityLine(t, line, "*.home")
	if body["added"] != true {
		t.Fatalf("first trust added = %v, want true", body["added"])
	}
	if got, err := os.ReadFile(wantFile); err != nil || string(got) != line+"\n" {
		t.Fatalf("known_hosts = %q, err %v; want %q", got, err, line+"\n")
	}

	rec = apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", `{"host":"*.home"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second trust code = %d, body %s", rec.Code, rec.Body)
	}
	if body := decodeAPI[map[string]any](t, rec); body["added"] != false {
		t.Fatalf("second trust added = %v, want false", body["added"])
	}
	if got, err := os.ReadFile(wantFile); err != nil || strings.Count(string(got), "\n") != 1 {
		t.Fatalf("known_hosts after two trusts = %q, err %v; want one line", got, err)
	}

	rec = apiRequest(t, mux, http.MethodGet, "/api/sshca/known-hosts?host="+url.QueryEscape("*.home"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after trust code = %d, body %s", rec.Code, rec.Body)
	}
	assertAuthorityLine(t, strings.TrimSpace(rec.Body.String()), "*.home")
}

func TestAPITrustKnownHostsBlankPattern(t *testing.T) {
	_, mux := newAPITestMux(t)
	t.Setenv("HOME", t.TempDir())
	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", `{"host":"   "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("trust code = %d, body %s", rec.Code, rec.Body)
	}
	assertAuthorityLine(t, authorityLineOf(t, decodeAPI[map[string]any](t, rec)), "*")
}

func TestAPITrustKnownHostsConflict(t *testing.T) {
	_, mux := newAPITestMux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	file := filepath.Join(home, ".ssh", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	other := authorityLineFor(t, "*.home")
	if err := os.WriteFile(file, []byte(other+"\n"), 0o600); err != nil {
		t.Fatalf("seed known_hosts: %v", err)
	}

	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", `{"host":"*.home"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict code = %d, want 409, body %s", rec.Code, rec.Body)
	}
	body := decodeAPI[map[string]string](t, rec)
	if !strings.Contains(body["error"], "different CA") || !strings.Contains(body["error"], "by hand") {
		t.Fatalf("conflict error = %q", body["error"])
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != other+"\n" {
		t.Fatalf("conflicting file changed to %q, err %v", got, err)
	}
}

func TestAPITrustKnownHostsBadRequests(t *testing.T) {
	_, mux := newAPITestMux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	tooLong := strings.Repeat("a", maxHostChars+1)
	cases := []struct{ name, body, raw string }{
		{"malformed JSON", `{"host":`, ""},
		{"unknown field", `{"host":"*","nope":true}`, ""},
		{"trailing garbage", `{"host":"*"} {}`, ""},
		{"too large", `{"host":"` + strings.Repeat("a", maxBodyBytes) + `"}`, ""},
		{"too long", fmt.Sprintf(`{"host":%q}`, tooLong), tooLong},
		{"space", `{"host":"host with space"}`, "host with space"},
		{"hash", `{"host":"host#comment"}`, "host#comment"},
		{"newline", `{"host":"host\nother"}`, "host\nother"},
		{"quote", `{"host":"host\"x"}`, `host"x`},
		{"backslash", `{"host":"host\\x"}`, `host\x`},
		{"dollar", `{"host":"$(id)"}`, "$(id)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, body %s", rec.Code, rec.Body)
			}
			body := decodeAPI[map[string]string](t, rec)
			if body["error"] == "" {
				t.Fatalf("empty error body %s", rec.Body)
			}
			if tc.raw != "" && strings.Contains(body["error"], tc.raw) {
				t.Fatalf("error %q echoes the rejected value", body["error"])
			}
		})
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "known_hosts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a rejected request wrote known_hosts: %v", err)
	}
}

func TestAPITrustKnownHostsHomeError(t *testing.T) {
	_, mux := newAPITestMux(t)
	t.Setenv("HOME", "")
	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", `{"host":"*"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500, body %s", rec.Code, rec.Body)
	}
	if body := decodeAPI[map[string]string](t, rec); body["error"] != "could not resolve the known_hosts file" {
		t.Fatalf("error = %q", body["error"])
	}
}

func TestAPITrustKnownHostsWriteError(t *testing.T) {
	_, mux := newAPITestMux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	file := filepath.Join(sshDir, "known_hosts")
	if err := os.WriteFile(file, []byte("existing\n"), 0o400); err != nil {
		t.Fatalf("seed known_hosts: %v", err)
	}

	rec := apiRequest(t, mux, http.MethodPost, "/api/sshca/known-hosts", `{"host":"*"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500, body %s", rec.Code, rec.Body)
	}
	body := decodeAPI[map[string]string](t, rec)
	if body["error"] != "could not write the known_hosts file" {
		t.Fatalf("error = %q", body["error"])
	}
	if strings.Contains(body["error"], home) || strings.Contains(strings.ToLower(body["error"]), "permission") {
		t.Fatalf("error %q leaks the path or the OS error", body["error"])
	}
}
