package tlsca

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestMux(t *testing.T) (*CA, *http.ServeMux) {
	t.Helper()
	ca, _ := newCA(t, fixedOptions())
	mux := http.NewServeMux()
	NewAPI(APIOptions{CA: ca}).Register(mux)
	return ca, mux
}

func doRequest(t *testing.T, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	var req *http.Request
	if reader == nil {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, reader)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s %s Cache-Control = %q, want no-store", method, path, got)
	}
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestAPIStatusAndEmptyList(t *testing.T) {
	_, mux := newTestMux(t)

	rec := doRequest(t, mux, http.MethodGet, "/api/tlsca", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, body %s", rec.Code, rec.Body)
	}
	status := decodeBody[Status](t, rec)
	if status.CommonName != "Air Traffic Control Internal CA" || status.Fingerprint == "" {
		t.Fatalf("status = %+v", status)
	}
	if status.IssuedCount != 0 || status.RevokedCount != 0 || status.NeedsRotation {
		t.Fatalf("fresh status = %+v", status)
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/tlsca/certificates", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list code = %d, body %s", rec.Code, rec.Body)
	}
	list := decodeBody[struct {
		Certificates []CertificateInfo `json:"certificates"`
	}](t, rec)
	if list.Certificates == nil || len(list.Certificates) != 0 {
		t.Fatalf("empty list = %#v, want an empty array", list.Certificates)
	}
}

func TestAPIIssueThenListAndRevoke(t *testing.T) {
	_, mux := newTestMux(t)

	rec := doRequest(t, mux, http.MethodPost, "/api/tlsca/certificates",
		`{"dnsNames":["svc.example.com"],"ipAddresses":["10.0.0.5"],"ttlSeconds":3600}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue code = %d, body %s", rec.Code, rec.Body)
	}
	issued := decodeBody[issueResponse](t, rec)
	if issued.Serial == "" || issued.CertificatePEM == "" || issued.PrivateKeyPEM == "" {
		t.Fatalf("issue response = %+v", issued)
	}
	block, _ := pem.Decode([]byte(issued.CertificatePEM))
	if block == nil {
		t.Fatal("certificatePem is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	if cert.Subject.CommonName != "svc.example.com" || len(cert.IPAddresses) != 1 {
		t.Fatalf("issued certificate = CN %q, IPs %v", cert.Subject.CommonName, cert.IPAddresses)
	}
	if cert.NotAfter.Sub(testNow) != time.Hour {
		t.Fatalf("issued TTL = %v", cert.NotAfter.Sub(testNow))
	}
	keyBlock, _ := pem.Decode([]byte(issued.PrivateKeyPEM))
	if keyBlock == nil {
		t.Fatal("privateKeyPem is not PEM")
	}
	if _, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes); err != nil {
		t.Fatalf("parse private key: %v", err)
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/tlsca/certificates", "")
	body := rec.Body.String()
	if strings.Contains(body, "privateKeyPem") || strings.Contains(body, "PRIVATE KEY") {
		t.Fatalf("list leaked a private key: %s", body)
	}
	list := decodeBody[struct {
		Certificates []CertificateInfo `json:"certificates"`
	}](t, rec)
	if len(list.Certificates) != 1 || list.Certificates[0].Serial != issued.Serial {
		t.Fatalf("list = %+v", list.Certificates)
	}

	rec = doRequest(t, mux, http.MethodDelete, "/api/tlsca/certificates/"+issued.Serial+"?reason=rotated", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke code = %d, body %s", rec.Code, rec.Body)
	}
	if got := decodeBody[map[string]bool](t, rec); !got["revoked"] {
		t.Fatalf("revoke response = %v", got)
	}
	rec = doRequest(t, mux, http.MethodDelete, "/api/tlsca/certificates/"+issued.Serial, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second revoke code = %d, want idempotent 200", rec.Code)
	}
	rec = doRequest(t, mux, http.MethodDelete, "/api/tlsca/certificates/UNKNOWN", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown serial code = %d, want 404", rec.Code)
	}
	rec = doRequest(t, mux, http.MethodDelete, "/api/tlsca/certificates/", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty serial code = %d, want 400", rec.Code)
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/tlsca", "")
	status := decodeBody[Status](t, rec)
	if status.IssuedCount != 1 || status.RevokedCount != 1 {
		t.Fatalf("status after revoke = %+v", status)
	}
}

func TestAPIMethodNotAllowed(t *testing.T) {
	_, mux := newTestMux(t)
	cases := []struct {
		method, path, allow string
	}{
		{http.MethodPost, "/api/tlsca", http.MethodGet},
		{http.MethodPut, "/api/tlsca/certificates", http.MethodGet + ", " + http.MethodPost},
		{http.MethodGet, "/api/tlsca/certificates/ABC", http.MethodDelete},
	}
	for _, tc := range cases {
		rec := doRequest(t, mux, tc.method, tc.path, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s code = %d, want 405", tc.method, tc.path, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != tc.allow {
			t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.path, got, tc.allow)
		}
	}
}

func TestAPIBadRequests(t *testing.T) {
	_, mux := newTestMux(t)
	cases := []struct {
		name string
		body string
	}{
		{"malformed JSON", `{"dnsNames":[`},
		{"unknown field", `{"dnsNames":["a.example.com"],"nope":true}`},
		{"no SAN", `{"commonName":"empty.example.com"}`},
		{"invalid DNS", `{"dnsNames":["bad name"]}`},
		{"invalid IP", `{"ipAddresses":["not-an-ip"]}`},
		{"too large", `{"commonName":"` + strings.Repeat("a", maxBodyBytes) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(t, mux, http.MethodPost, "/api/tlsca/certificates", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, body %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestAPINilCAAnswers503(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(APIOptions{}).Register(mux)
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/tlsca", ""},
		{http.MethodPost, "/api/tlsca", ""},
		{http.MethodGet, "/api/tlsca/certificates", ""},
		{http.MethodPost, "/api/tlsca/certificates", `{"dnsNames":["a.example.com"]}`},
		{http.MethodDelete, "/api/tlsca/certificates/ABC", ""},
	}
	for _, tc := range cases {
		rec := doRequest(t, mux, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s code = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
}

func TestAPIUnknownPathIs404(t *testing.T) {
	_, mux := newTestMux(t)
	rec := doRequest(t, mux, http.MethodGet, "/api/tlsca/nope", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404", rec.Code)
	}
}

func TestAPIRegisterNilIsNoOp(t *testing.T) {
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	NewAPI(APIOptions{}).Register(nil)

	mux := http.NewServeMux()
	NewAPI(APIOptions{}).Register(mux)
	if rec := doRequest(t, mux, http.MethodGet, "/api/tlsca", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("registered nil-CA route code = %d, want 503", rec.Code)
	}
}

func TestAPIRevokeSerialWithSlash(t *testing.T) {
	_, mux := newTestMux(t)
	if rec := doRequest(t, mux, http.MethodDelete, "/api/tlsca/certificates/AB/CD", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", rec.Code)
	}
}

func TestAPIRevokeCanceledContext(t *testing.T) {
	_, mux := newTestMux(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/tlsca/certificates/ABC", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}
