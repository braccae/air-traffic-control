package tlsca

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pemBytes(blockType string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

// selfSignedRoot builds valid ECDSA root material (or a leaf when isCA is
// false) so each table case below fails on exactly the arm it targets.
func selfSignedRoot(t *testing.T, isCA bool) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		NotBefore:             testNow,
		NotAfter:              testNow.Add(time.Hour),
		IsCA:                  isCA,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return pemBytes("CERTIFICATE", der), pemBytes("PRIVATE KEY", keyDER)
}

func TestOpenRejectsBadRootMaterial(t *testing.T) {
	caCert, caKey := selfSignedRoot(t, true)
	leafCert, leafKey := selfSignedRoot(t, false)
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	edDER, err := x509.MarshalPKCS8PrivateKey(edKey)
	if err != nil {
		t.Fatalf("marshal ed25519 key: %v", err)
	}
	cases := []struct {
		name string
		cert []byte
		key  []byte
	}{
		{"cert without key", caCert, nil},
		{"key without cert", nil, caKey},
		{"cert not PEM", []byte("not a certificate"), caKey},
		{"cert unparsable", pemBytes("CERTIFICATE", []byte("garbage")), caKey},
		{"cert is a leaf", leafCert, leafKey},
		{"key not PEM", caCert, []byte("not a key")},
		{"key unparsable PKCS8", caCert, pemBytes("PRIVATE KEY", []byte("garbage"))},
		{"key not ECDSA", caCert, pemBytes("PRIVATE KEY", edDER)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.cert != nil {
				if err := os.WriteFile(filepath.Join(dir, certFile), tc.cert, 0o644); err != nil {
					t.Fatalf("write cert: %v", err)
				}
			}
			if tc.key != nil {
				if err := os.WriteFile(filepath.Join(dir, keyFile), tc.key, 0o600); err != nil {
					t.Fatalf("write key: %v", err)
				}
			}
			if _, err := Open(dir, fixedOptions()); err == nil {
				t.Fatalf("Open accepted %s", tc.name)
			}
		})
	}
}

func TestOpenRejectsFilePathAndEmptyDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ca-file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := Open(path, fixedOptions()); err == nil {
		t.Fatal("Open accepted a file path")
	}
	if _, err := Open("  ", fixedOptions()); err == nil {
		t.Fatal("Open accepted an empty directory name")
	}
}

func TestLoadStateReadErrorAndNilRevoked(t *testing.T) {
	_, dir := newCA(t, fixedOptions())
	if err := os.Mkdir(filepath.Join(dir, stateFile), 0o700); err != nil {
		t.Fatalf("mkdir state path: %v", err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("Open accepted a state path that is a directory")
	}

	dir = t.TempDir()
	if _, err := Open(dir, fixedOptions()); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"issued":[],"revoked":null}`), 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open with a null revoked map: %v", err)
	}
	if got := ca.Status().RevokedCount; got != 0 {
		t.Fatalf("revoked count = %d, want 0", got)
	}
}

func TestPruneDropsOnlyExpiredRevocations(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	old := issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: time.Hour})
	live := issue(t, ca, Request{DNSNames: []string{"live.example.com"}, TTL: 48 * time.Hour})
	for _, serial := range []string{old.Serial, live.Serial} {
		if err := ca.Revoke(context.Background(), serial, "test"); err != nil {
			t.Fatalf("revoke %s: %v", serial, err)
		}
	}

	ca.opts.Now = func() time.Time { return testNow.Add(2 * time.Hour) }
	issue(t, ca, Request{DNSNames: []string{"trigger.example.com"}, TTL: time.Hour})

	if got := ca.Status().RevokedCount; got != 1 {
		t.Fatalf("revoked count after prune = %d, want 1", got)
	}
	ca.mu.Lock()
	_, oldKept := ca.state.Revoked[old.Serial]
	_, liveKept := ca.state.Revoked[live.Serial]
	ca.mu.Unlock()
	if oldKept || !liveKept {
		t.Fatalf("prune kept expired=%v, kept live=%v; want false, true", oldKept, liveKept)
	}
}

func TestIssueSaveFailureRollsBack(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	before := len(ca.List())
	if err := os.Mkdir(filepath.Join(dir, stateFile), 0o700); err != nil {
		t.Fatalf("mkdir state path: %v", err)
	}
	if _, err := ca.Issue(context.Background(), Request{DNSNames: []string{"rollback.example.com"}}); err == nil {
		t.Fatal("Issue succeeded despite an unwritable state path")
	}
	if got := len(ca.List()); got != before {
		t.Fatalf("List grew from %d to %d after a failed save", before, got)
	}
}

func TestIssueFailsInReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	ca, dir := newCA(t, fixedOptions())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := ca.Issue(context.Background(), Request{DNSNames: []string{"readonly.example.com"}}); err == nil {
		t.Fatal("Issue succeeded in a read-only directory")
	}
}

func TestSerialStringEdgeCases(t *testing.T) {
	if got := SerialString(nil); got != "" {
		t.Fatalf("SerialString(nil) = %q", got)
	}
	if got := SerialString(&x509.Certificate{}); got != "" {
		t.Fatalf("SerialString without a serial = %q", got)
	}
	if got := SerialString(&x509.Certificate{SerialNumber: big.NewInt(255)}); got != "FF" {
		t.Fatalf("SerialString = %q, want FF", got)
	}
}

func TestOpenUnreadableRootFiles(t *testing.T) {
	for _, name := range []string{certFile, keyFile} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", name, err)
			}
			if _, err := Open(dir, fixedOptions()); err == nil {
				t.Fatalf("Open accepted a %s directory", name)
			}
		})
	}
}

func TestRootWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("Open succeeded in a read-only directory")
	}
}

func TestMiscReachableArms(t *testing.T) {
	ca, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatalf("Open with default options: %v", err)
	}
	if ca.opts.Now == nil || ca.opts.DefaultTTL != 90*24*time.Hour {
		t.Fatalf("defaults = %+v", ca.opts)
	}
	got := issue(t, ca, Request{DNSNames: []string{" ", "ok.example.com"}})
	if len(got.Certificate.DNSNames) != 1 || got.Certificate.DNSNames[0] != "ok.example.com" {
		t.Fatalf("DNS SANs = %v", got.Certificate.DNSNames)
	}
	if validDNSName("") || validDNSName(strings.Repeat("a", 254)) {
		t.Fatal("validDNSName accepted an empty or overlong name")
	}
}
