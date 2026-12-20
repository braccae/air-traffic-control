package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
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

	"air-traffic-control/backend/pkg/agent"
)

// Documented ceilings in certs.go, deliberately left uncovered:
//
//   - certs.go:75-77 (len(cert.Certificate) == 0): tls.LoadX509KeyPair already
//     fails when the certificate PEM contains no CERTIFICATE block, so a
//     successful load always has at least one certificate.
//   - certs.go:79-81 (x509.ParseCertificate error): tls.LoadX509KeyPair parses
//     Certificate[0] into Leaf before returning (GOROOT src/crypto/tls/tls.go,
//     "cert.Leaf = x509Cert"), so a successful load guarantees it parses.
//   - certs.go:119-121, 127-129, 131-132 (chmod/sync/close of the temp file):
//     the file was just created by os.CreateTemp on a healthy filesystem, and
//     there is no fault-injection seam for those calls. The write arm at
//     certs.go:123-125 is covered via RLIMIT_FSIZE in
//     TestWriteFileAtomicWriteError (residual_cover_test.go).

// issueClientCertificate mints a client identity for hostID from a fresh
// file-backed CA.
func issueClientCertificate(t *testing.T, hostID string) agent.IssuedCertificate {
	t.Helper()
	ca, err := agent.OpenFileCA(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}
	issued, err := ca.Issue(context.Background(), agent.IssueRequest{
		Kind:   agent.CertificateClient,
		HostID: hostID,
	})
	if err != nil {
		t.Fatalf("Issue(%s): %v", hostID, err)
	}
	return issued
}

// writeSelfSignedPair writes a self-signed certificate and key into a temp
// directory and returns their paths. tmpl customizes the certificate; serial
// number and validity are filled in when unset.
func writeSelfSignedPair(t *testing.T, tmpl *x509.Certificate) credentialPaths {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	if tmpl.SerialNumber == nil {
		tmpl.SerialNumber = big.NewInt(1)
	}
	if tmpl.NotBefore.IsZero() {
		tmpl.NotBefore = time.Now().Add(-time.Minute)
	}
	if tmpl.NotAfter.IsZero() {
		tmpl.NotAfter = time.Now().Add(time.Hour)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	paths := credentialPaths{
		Cert: filepath.Join(dir, "self.crt"),
		Key:  filepath.Join(dir, "self.key"),
	}
	if err := os.WriteFile(paths.Cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(paths.Key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return paths
}

// assertFile checks a persisted file's exact contents and permission bits.
func assertFile(t *testing.T, path string, want []byte, wantMode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != wantMode {
		t.Errorf("%s mode = %o, want %o", path, got, wantMode)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s contents = %q, want %q", path, got, want)
	}
}

// TestExpandHome pins every arm: "~" and "~/..." expand against HOME, other
// paths pass through, and an unset HOME leaves "~" unchanged.
func TestExpandHome(t *testing.T) {
	t.Run("HOME set", func(t *testing.T) {
		t.Setenv("HOME", "/home/tester")
		tests := []struct{ in, want string }{
			{"~/state", "/home/tester/state"},
			{"~", "/home/tester"},
			{"/abs/path", "/abs/path"},
			{"relative/path", "relative/path"},
			{"~other", "~other"},
		}
		for _, tc := range tests {
			if got := expandHome(tc.in); got != tc.want {
				t.Errorf("expandHome(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("HOME unset", func(t *testing.T) {
		home, hadHome := os.LookupEnv("HOME")
		if err := os.Unsetenv("HOME"); err != nil {
			t.Fatalf("unset HOME: %v", err)
		}
		t.Cleanup(func() {
			if hadHome {
				os.Setenv("HOME", home)
			}
		})
		if got := expandHome("~"); got != "~" {
			t.Errorf("expandHome(\"~\") without HOME = %q, want %q", got, "~")
		}
	})
}

// TestLoadCARejectsUnusablePEM pins the AppendCertsFromPEM failure arm; the
// missing-file and valid-CA arms are covered by the enroll tests.
func TestLoadCARejectsUnusablePEM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, []byte("not a pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, pemBytes, err := loadCA(path)
	if err == nil || !strings.Contains(err.Error(), "no usable PEM certificates") {
		t.Fatalf("loadCA(unusable PEM) = %v, want the no usable PEM error", err)
	}
	if pool != nil || pemBytes != nil {
		t.Errorf("loadCA(unusable PEM) returned pool=%v pem=%q, want nil, nil", pool, pemBytes)
	}
}

// TestLoadClientCertificateErrors pins the load and identity failure arms.
func TestLoadClientCertificateErrors(t *testing.T) {
	t.Run("missing files", func(t *testing.T) {
		dir := t.TempDir()
		paths := credentialPaths{Cert: filepath.Join(dir, "missing.crt"), Key: filepath.Join(dir, "missing.key")}
		_, err := loadClientCertificate(paths, "")
		if err == nil || !strings.Contains(err.Error(), "load agent certificate") {
			t.Fatalf("loadClientCertificate(missing files) = %v, want the load agent certificate error", err)
		}
	})

	t.Run("no host identity", func(t *testing.T) {
		paths := writeSelfSignedPair(t, &x509.Certificate{
			Subject:     pkix.Name{CommonName: "no-identity"},
			KeyUsage:    x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		})
		_, err := loadClientCertificate(paths, "")
		if err == nil || !strings.Contains(err.Error(), "carries no atc host identity") {
			t.Fatalf("loadClientCertificate(no URI SAN) = %v, want the identity error", err)
		}
	})
}

// TestLoadClientCertificateChecksHostID pins the --host-id guard: the issued
// identity loads for its own host and for an empty host ID, but a different
// host ID fails with an error naming both.
func TestLoadClientCertificateChecksHostID(t *testing.T) {
	issued := issueClientCertificate(t, "host-a")
	dir := t.TempDir()
	paths := credentialPaths{Cert: filepath.Join(dir, "agent.crt"), Key: filepath.Join(dir, "agent.key")}
	if err := os.WriteFile(paths.Cert, issued.CertificatePEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Key, issued.PrivateKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := loadClientCertificate(paths, "host-b")
	if err == nil || !strings.Contains(err.Error(), `belongs to host "host-a"`) || !strings.Contains(err.Error(), `--host-id is "host-b"`) {
		t.Fatalf("loadClientCertificate(host-b) = %v, want a mismatch naming both hosts", err)
	}
	for _, hostID := range []string{"host-a", ""} {
		if _, err := loadClientCertificate(paths, hostID); err != nil {
			t.Errorf("loadClientCertificate(%q) = %v, want success", hostID, err)
		}
	}
}

// TestPersistCertificateRejectsBadMaterial pins both validation arms: empty
// material and a pair that tls.X509KeyPair cannot use.
func TestPersistCertificateRejectsBadMaterial(t *testing.T) {
	issued := issueClientCertificate(t, "host-persist")
	mismatched := issueClientCertificate(t, "host-other")
	paths := credentialPaths{
		Cert: filepath.Join(t.TempDir(), "agent.crt"),
		Key:  filepath.Join(t.TempDir(), "agent.key"),
	}
	tests := []struct {
		name            string
		certPEM, keyPEM []byte
		want            string
	}{
		{"empty certificate", nil, issued.PrivateKeyPEM, "refusing to persist empty"},
		{"empty key", issued.CertificatePEM, nil, "refusing to persist empty"},
		{"garbage", []byte("not a certificate"), []byte("not a key"), "refusing to persist unusable"},
		{"mismatched key", issued.CertificatePEM, mismatched.PrivateKeyPEM, "refusing to persist unusable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := persistCertificate(paths, tc.certPEM, tc.keyPEM)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("persistCertificate(%s) = %v, want %q", tc.name, err, tc.want)
			}
		})
	}
}

// TestPersistCertificateWriteErrors pins the MkdirAll arm (the certificate
// directory is a regular file) and the key write arm (its directory is
// missing, so os.CreateTemp fails).
func TestPersistCertificateWriteErrors(t *testing.T) {
	issued := issueClientCertificate(t, "host-write")

	t.Run("certificate directory blocked", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths := credentialPaths{
			Cert: filepath.Join(blocker, "agent.crt"),
			Key:  filepath.Join(t.TempDir(), "agent.key"),
		}
		if err := persistCertificate(paths, issued.CertificatePEM, issued.PrivateKeyPEM); err == nil {
			t.Fatal("persistCertificate with a file as certificate directory = nil, want an error")
		}
	})

	t.Run("key directory missing", func(t *testing.T) {
		dir := t.TempDir()
		paths := credentialPaths{
			Cert: filepath.Join(dir, "agent.crt"),
			Key:  filepath.Join(dir, "missing", "agent.key"),
		}
		if err := persistCertificate(paths, issued.CertificatePEM, issued.PrivateKeyPEM); err == nil {
			t.Fatal("persistCertificate with a missing key directory = nil, want an error")
		}
	})
}

// TestPersistCertificateWritesFiles pins the happy path: both files hold the
// exact material with key 0600 and certificate 0644, and a renewal replaces
// the old key instead of leaving mismatched material behind.
func TestPersistCertificateWritesFiles(t *testing.T) {
	dir := t.TempDir()
	paths := credentialPaths{
		Cert: filepath.Join(dir, "nested", "agent.crt"),
		Key:  filepath.Join(dir, "nested", "agent.key"),
	}
	first := issueClientCertificate(t, "host-renew")
	if err := persistCertificate(paths, first.CertificatePEM, first.PrivateKeyPEM); err != nil {
		t.Fatalf("persistCertificate: %v", err)
	}
	assertFile(t, paths.Cert, first.CertificatePEM, 0o644)
	assertFile(t, paths.Key, first.PrivateKeyPEM, 0o600)

	second := issueClientCertificate(t, "host-renew")
	if bytes.Equal(first.PrivateKeyPEM, second.PrivateKeyPEM) {
		t.Fatal("two issues produced the same key; the renewal check needs distinct material")
	}
	if err := persistCertificate(paths, second.CertificatePEM, second.PrivateKeyPEM); err != nil {
		t.Fatalf("persistCertificate(renewed): %v", err)
	}
	assertFile(t, paths.Cert, second.CertificatePEM, 0o644)
	assertFile(t, paths.Key, second.PrivateKeyPEM, 0o600)

	entries, err := os.ReadDir(filepath.Dir(paths.Cert))
	if err != nil {
		t.Fatalf("read credential directory: %v", err)
	}
	if len(entries) != 2 {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Errorf("credential directory holds %v, want only agent.crt and agent.key", names)
	}
}

// TestWriteFileAtomicErrors pins the two reachable writeFileAtomic failure
// arms: os.CreateTemp when the directory is missing, and os.Rename when the
// destination is a directory. The remaining arms are the documented ceilings.
func TestWriteFileAtomicErrors(t *testing.T) {
	t.Run("missing directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing", "file")
		if err := writeFileAtomic(path, []byte("data"), 0o600); err == nil {
			t.Fatal("writeFileAtomic into a missing directory = nil, want an error")
		}
	})

	t.Run("destination is a directory", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "destination")
		if err := os.Mkdir(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(dest, []byte("data"), 0o600); err == nil {
			t.Fatal("writeFileAtomic onto a directory = nil, want an error")
		}
	})
}
