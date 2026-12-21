package tlsca

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// parseCRLPEM decodes a PEM "X509 CRL" block into a parsed CRL.
func parseCRLPEM(t *testing.T, pemBytes []byte) *x509.RevocationList {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "X509 CRL" {
		t.Fatalf("not a PEM X509 CRL: %q", pemBytes)
	}
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		t.Fatalf("parse CRL: %v", err)
	}
	return crl
}

func TestRevocationListEmpty(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	crl, err := ca.RevocationList(testNow)
	if err != nil {
		t.Fatalf("RevocationList: %v", err)
	}
	if err := crl.CheckSignatureFrom(rootCertificate(t, ca)); err != nil {
		t.Fatalf("CRL does not verify against the root: %v", err)
	}
	if crl.Number.Cmp(big.NewInt(testNow.Unix())) != 0 {
		t.Fatalf("CRL number = %s, want %d", crl.Number, testNow.Unix())
	}
	wantThis := testNow.Add(-5 * time.Minute)
	if !crl.ThisUpdate.Equal(wantThis) {
		t.Fatalf("ThisUpdate = %s, want %s", crl.ThisUpdate, wantThis)
	}
	if wantNext := wantThis.Add(7 * 24 * time.Hour); !crl.NextUpdate.Equal(wantNext) {
		t.Fatalf("NextUpdate = %s, want %s", crl.NextUpdate, wantNext)
	}
	if len(crl.RevokedCertificateEntries) != 0 {
		t.Fatalf("empty CRL has %d entries", len(crl.RevokedCertificateEntries))
	}
}

func TestRevocationListEntriesSortedAndMapped(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	first := issue(t, ca, Request{DNSNames: []string{"first.example.com"}})
	second := issue(t, ca, Request{DNSNames: []string{"second.example.com"}})
	live := issue(t, ca, Request{DNSNames: []string{"live.example.com"}})
	for _, r := range []struct{ serial, reason string }{
		{first.Serial, "rotated"},
		{second.Serial, "KeyCompromise"}, // case-insensitive and trimmed
	} {
		if err := ca.Revoke(context.Background(), " "+r.serial+" ", r.reason); err != nil {
			t.Fatalf("Revoke(%s): %v", r.serial, err)
		}
	}

	crl, err := ca.RevocationList(testNow)
	if err != nil {
		t.Fatalf("RevocationList: %v", err)
	}
	entries := crl.RevokedCertificateEntries
	if len(entries) != 2 {
		t.Fatalf("CRL has %d entries, want 2", len(entries))
	}
	wantReason := map[string]int{first.Serial: 4, second.Serial: 1}
	for i, e := range entries {
		serial := strings.ToUpper(e.SerialNumber.Text(16))
		reason, ok := wantReason[serial]
		if !ok {
			t.Fatalf("unexpected serial %s in CRL", serial)
		}
		if e.ReasonCode != reason {
			t.Fatalf("serial %s reason code = %d, want %d", serial, e.ReasonCode, reason)
		}
		if i > 0 && entries[i-1].SerialNumber.Cmp(e.SerialNumber) >= 0 {
			t.Fatalf("entries are not sorted ascending: %s then %s", entries[i-1].SerialNumber, e.SerialNumber)
		}
	}
	for _, e := range entries {
		if e.SerialNumber.Cmp(live.Certificate.SerialNumber) == 0 {
			t.Fatalf("non-revoked serial %s appears in the CRL", live.Serial)
		}
	}
}

func TestRevocationListOmitsExpiredSeededEntry(t *testing.T) {
	dir := t.TempDir()
	// Open early so the seeded "old" entry survives the prune on load; the CRL
	// is then built at testNow, where that entry is already expired.
	openNow := testNow.Add(-2 * time.Hour)
	if _, err := Open(dir, Options{Now: func() time.Time { return openNow }}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	state := caState{Revoked: map[string]storedRevoked{
		"AA": {Reason: "rotated", RevokedAt: openNow, NotAfter: testNow.Add(-time.Hour)},
		"BB": {Reason: "keycompromise", RevokedAt: openNow, NotAfter: testNow.Add(24 * time.Hour)},
	}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	statePath := filepath.Join(dir, stateFile)
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}

	ca, err := Open(dir, Options{Now: func() time.Time { return openNow }})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, ok := ca.state.Revoked["AA"]; !ok {
		t.Fatal("seeded expired entry was pruned before the CRL could be tested")
	}
	crl, err := ca.RevocationList(testNow)
	if err != nil {
		t.Fatalf("RevocationList: %v", err)
	}
	entries := crl.RevokedCertificateEntries
	if len(entries) != 1 || entries[0].SerialNumber.Cmp(big.NewInt(0xBB)) != 0 {
		t.Fatalf("CRL entries = %+v, want only the live serial BB", entries)
	}
}

func TestRevocationListRejectsMalformedSerial(t *testing.T) {
	_, dir := newCA(t, fixedOptions())
	state := caState{Revoked: map[string]storedRevoked{
		"NOTHEX": {Reason: "rotated", RevokedAt: testNow, NotAfter: testNow.Add(time.Hour)},
	}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), data, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, err := reopened.RevocationList(testNow); err == nil {
		t.Fatal("expected an error for a malformed stored serial")
	} else if !strings.Contains(err.Error(), "NOTHEX") {
		t.Fatalf("error %q does not name the malformed serial", err)
	}
}

func TestRevocationListDeterministicContent(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	issued := issue(t, ca, Request{DNSNames: []string{"det.example.com"}})
	if err := ca.Revoke(context.Background(), issued.Serial, "superseded"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	first, err := ca.RevocationList(testNow)
	if err != nil {
		t.Fatalf("RevocationList: %v", err)
	}
	second, err := ca.RevocationList(testNow)
	if err != nil {
		t.Fatalf("RevocationList: %v", err)
	}
	// The signed body is deterministic. The full PEM is not byte-identical:
	// x509.CreateRevocationList (ca.go RevocationList) signs with ECDSA, whose
	// nonce comes from rand.Reader, so the signature differs between calls.
	if !bytes.Equal(first.RawTBSRevocationList, second.RawTBSRevocationList) {
		t.Fatal("TBSCertList differs between two calls with the same now")
	}
	if len(first.RevokedCertificateEntries) != 1 || first.RevokedCertificateEntries[0].ReasonCode != 4 {
		t.Fatalf("entries = %+v, want one superseded entry", first.RevokedCertificateEntries)
	}
}

func TestAPITrustAndCRL(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	mux := http.NewServeMux()
	NewAPI(APIOptions{CA: ca, Now: func() time.Time { return testNow }}).Register(mux)
	issued := issue(t, ca, Request{DNSNames: []string{"api.example.com"}})
	if err := ca.Revoke(context.Background(), issued.Serial, "keycompromise"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	rec := doRequest(t, mux, http.MethodGet, "/api/tlsca/trust", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("trust code = %d, body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/x-pem-file" {
		t.Fatalf("trust Content-Type = %q", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), ca.TrustBundlePEM()) {
		t.Fatal("trust body is not the root PEM")
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/tlsca/crl", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("crl code = %d, body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/x-pem-file" {
		t.Fatalf("crl Content-Type = %q", got)
	}
	crl := parseCRLPEM(t, rec.Body.Bytes())
	if err := crl.CheckSignatureFrom(rootCertificate(t, ca)); err != nil {
		t.Fatalf("served CRL does not verify: %v", err)
	}
	if len(crl.RevokedCertificateEntries) != 1 || crl.RevokedCertificateEntries[0].ReasonCode != 1 {
		t.Fatalf("served CRL entries = %+v", crl.RevokedCertificateEntries)
	}

	for _, path := range []string{"/api/tlsca/trust", "/api/tlsca/crl"} {
		rec := doRequest(t, mux, http.MethodPost, path, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s code = %d, want 405", path, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != http.MethodGet {
			t.Fatalf("POST %s Allow = %q, want GET", path, got)
		}
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/tlsca/nope", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path code = %d, want 404", rec.Code)
	}
}

func TestAPITrustAndCRLNilCA(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(APIOptions{}).Register(mux)
	for _, path := range []string{"/api/tlsca/trust", "/api/tlsca/crl"} {
		rec := doRequest(t, mux, http.MethodGet, path, "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s with nil CA code = %d, want 503", path, rec.Code)
		}
	}
}

// TestAPICRLInternalError checks that a corrupt state is not leaked to clients.
func TestAPICRLInternalError(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	ca.mu.Lock()
	ca.state.Revoked["NOTHEX"] = storedRevoked{Reason: "rotated", RevokedAt: testNow, NotAfter: testNow.Add(time.Hour)}
	ca.mu.Unlock()
	mux := http.NewServeMux()
	NewAPI(APIOptions{CA: ca, Now: func() time.Time { return testNow }}).Register(mux)
	rec := doRequest(t, mux, http.MethodGet, "/api/tlsca/crl", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "NOTHEX") {
		t.Fatalf("response leaked the internal error: %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "could not build the revocation list") {
		t.Fatalf("response = %s", rec.Body)
	}
}
