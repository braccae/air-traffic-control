package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustOpenFileCA(t *testing.T, dir string, ttl time.Duration) *FileCA {
	t.Helper()
	ca, err := OpenFileCA(dir, ttl)
	if err != nil {
		t.Fatalf("OpenFileCA(%q): %v", dir, err)
	}
	return ca
}

func mustIssueFileCA(t *testing.T, ca *FileCA, req IssueRequest) IssuedCertificate {
	t.Helper()
	issued, err := ca.Issue(context.Background(), req)
	if err != nil {
		t.Fatalf("Issue(%+v): %v", req, err)
	}
	return issued
}

func writeAgentFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readAgentFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// makeDirReadOnly removes write permission from dir and restores it before
// t.TempDir cleanup runs (cleanup is LIFO, so the restore must be registered
// after the temp dir was created).
func makeDirReadOnly(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod %s read-only: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// validCAFiles returns a freshly generated CA certificate and key in PEM form.
func validCAFiles(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	dir := t.TempDir()
	mustOpenFileCA(t, dir, time.Hour)
	return readAgentFile(t, filepath.Join(dir, caCertFile)), readAgentFile(t, filepath.Join(dir, caKeyFile))
}

func newLeafCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(7),
		Subject:               pkix.Name{CommonName: "leaf"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create leaf certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func newRSAPKCS8PEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal RSA key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// TestFileCAOpenRejectsCorruptDirectory walks the refusal paths OpenFileCA
// takes when the CA directory holds unreadable, malformed or mismatched files.
func TestFileCAOpenRejectsCorruptDirectory(t *testing.T) {
	caCert, caKey := validCAFiles(t)
	leafCert := newLeafCertPEM(t)
	rsaKey := newRSAPKCS8PEM(t)

	writeBoth := func(t *testing.T, dir string, cert, key []byte) {
		t.Helper()
		if cert != nil {
			writeAgentFile(t, filepath.Join(dir, caCertFile), cert, 0o644)
		}
		if key != nil {
			writeAgentFile(t, filepath.Join(dir, caKeyFile), key, 0o600)
		}
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, dir string)
		want  string
	}{
		{
			name: "directory at ca.crt",
			setup: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, caCertFile), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			want: caCertFile,
		},
		{
			name: "directory at ca.key",
			setup: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, caKeyFile), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			want: caKeyFile,
		},
		{
			name:  "ca.crt is not PEM",
			setup: func(t *testing.T, dir string) { writeBoth(t, dir, []byte("not a certificate"), caKey) },
			want:  "is not a PEM certificate",
		},
		{
			name: "ca.crt PEM has invalid DER",
			setup: func(t *testing.T, dir string) {
				writeBoth(t, dir, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")}), caKey)
			},
			want: "parse",
		},
		{
			name:  "ca.crt is not a CA",
			setup: func(t *testing.T, dir string) { writeBoth(t, dir, leafCert, caKey) },
			want:  "is not a CA certificate",
		},
		{
			name:  "ca.key is not PEM",
			setup: func(t *testing.T, dir string) { writeBoth(t, dir, caCert, []byte("not a key")) },
			want:  "is not a PEM private key",
		},
		{
			name: "ca.key PEM has invalid DER",
			setup: func(t *testing.T, dir string) {
				writeBoth(t, dir, caCert, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not DER")}))
			},
			want: "parse",
		},
		{
			name:  "ca.key is not ECDSA",
			setup: func(t *testing.T, dir string) { writeBoth(t, dir, caCert, rsaKey) },
			want:  "is not an ECDSA private key",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(t, dir)
			if _, err := OpenFileCA(dir, time.Hour); err == nil {
				t.Fatalf("OpenFileCA accepted a corrupt CA directory")
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("OpenFileCA error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestFileCAOpenUnwritableDirectory covers the CA key write failing after a
// new key was generated: the directory exists (MkdirAll is a no-op) but cannot
// hold the temporary key file.
func TestFileCAOpenUnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	makeDirReadOnly(t, dir)
	if _, err := OpenFileCA(dir, time.Hour); err == nil {
		t.Fatal("OpenFileCA succeeded in a read-only directory")
	}
}

// TestFileCAStateReadError covers loadState failing when ca-state.json exists
// but cannot be read as a file.
func TestFileCAStateReadError(t *testing.T) {
	dir := t.TempDir()
	mustOpenFileCA(t, dir, time.Hour)
	if err := os.Mkdir(filepath.Join(dir, caStateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileCA(dir, time.Hour); err == nil || !strings.Contains(err.Error(), caStateFile) {
		t.Fatalf("OpenFileCA with an unreadable state file = %v, want an error mentioning %s", err, caStateFile)
	}
}

// TestFileCAStateDefaultsNilMaps covers a state file that omits both maps
// entirely: the reopened CA must still be usable.
func TestFileCAStateDefaultsNilMaps(t *testing.T) {
	dir := t.TempDir()
	mustOpenFileCA(t, dir, time.Hour)
	writeAgentFile(t, filepath.Join(dir, caStateFile), []byte("{}"), 0o600)

	ca := mustOpenFileCA(t, dir, time.Hour)
	if ca.state.Revoked == nil || ca.state.Issued == nil {
		t.Fatalf("empty state file left nil maps: revoked=%v issued=%v", ca.state.Revoked, ca.state.Issued)
	}
	ctx := context.Background()
	if err := ca.Revoke(ctx, "ABC123", "test"); err != nil {
		t.Fatalf("Revoke after reopening an empty state: %v", err)
	}
	if revoked, err := ca.IsRevoked(ctx, "ABC123"); err != nil || !revoked {
		t.Fatalf("IsRevoked after revoke = %v, %v; want true", revoked, err)
	}
}

// TestFileCAPool covers Pool: it must trust this CA and nothing else.
func TestFileCAPool(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	pool := ca.Pool()
	subjects := pool.Subjects()
	if len(subjects) != 1 || !bytes.Equal(subjects[0], ca.Certificate().RawSubject) {
		t.Fatalf("pool subjects = %v, want only the CA subject", subjects)
	}
	issued := mustIssueFileCA(t, ca, IssueRequest{HostID: "node-a", Kind: CertificateClient})
	if _, err := issued.Certificate.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("issued certificate does not verify against Pool: %v", err)
	}
}

// TestFileCAIssueDefaultTTL covers the fallback to DefaultCertificateTTL when
// neither the request nor the CA configures a lifetime.
func TestFileCAIssueDefaultTTL(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), 0)
	before := time.Now()
	issued := mustIssueFileCA(t, ca, IssueRequest{HostID: "node-a", Kind: CertificateClient})
	want := before.Add(DefaultCertificateTTL)
	if delta := issued.NotAfter.Sub(want); delta < -time.Minute || delta > time.Minute {
		t.Fatalf("default TTL NotAfter = %v, want about %v", issued.NotAfter, want)
	}
}

// TestFileCAIssueClampsToCAExpiry covers a requested TTL longer than the CA
// certificate's own lifetime: the leaf must never outlive its CA.
func TestFileCAIssueClampsToCAExpiry(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	issued := mustIssueFileCA(t, ca, IssueRequest{
		HostID: "node-a",
		Kind:   CertificateClient,
		TTL:    20 * 365 * 24 * time.Hour,
	})
	if !issued.NotAfter.Equal(ca.Certificate().NotAfter) {
		t.Fatalf("NotAfter = %v, want it clamped to the CA expiry %v", issued.NotAfter, ca.Certificate().NotAfter)
	}
}

// TestFileCAIssueRejectsExpiredCA covers the check that refuses to sign once
// the CA certificate itself has expired.
func TestFileCAIssueRejectsExpiredCA(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	ca.now = func() time.Time { return ca.Certificate().NotAfter.Add(time.Second) }
	if _, err := ca.Issue(context.Background(), IssueRequest{HostID: "node-a", Kind: CertificateClient}); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("Issue with an expired CA = %v, want an expiry error", err)
	}
}

// TestFileCARevocationInputValidation covers the empty-serial and cancelled
// context guards on the revocation entry points.
func TestFileCARevocationInputValidation(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	ctx := context.Background()

	if _, err := ca.IsRevoked(ctx, "   "); err == nil {
		t.Error("IsRevoked accepted an empty serial")
	}
	if err := ca.Revoke(ctx, "   ", "reason"); err == nil {
		t.Error("Revoke accepted an empty serial")
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := ca.Revoke(cancelled, "ABC123", "reason"); err == nil {
		t.Error("Revoke ignored a cancelled context")
	}
	if _, err := ca.RevokeHost(cancelled, "node-a", "reason"); err == nil {
		t.Error("RevokeHost ignored a cancelled context")
	}
}

// TestFileCARevokeHostSaveFailure covers RevokeHost finding certificates to
// revoke but failing to persist the updated state.
func TestFileCARevokeHostSaveFailure(t *testing.T) {
	dir := t.TempDir()
	ca := mustOpenFileCA(t, dir, time.Hour)
	mustIssueFileCA(t, ca, IssueRequest{HostID: "node-a", Kind: CertificateClient})
	makeDirReadOnly(t, dir)

	count, err := ca.RevokeHost(context.Background(), "node-a", "test")
	if err == nil || count != 0 {
		t.Fatalf("RevokeHost in a read-only directory = %d, %v; want 0 and an error", count, err)
	}
}

// TestFileCASaveStateMarshalFailure covers the JSON marshal error in
// saveStateLocked: a timestamp the JSON encoder cannot represent makes Revoke
// fail instead of writing a corrupt state file.
func TestFileCASaveStateMarshalFailure(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	ca.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
	if err := ca.Revoke(context.Background(), "ABC123", "reason"); err == nil || !strings.Contains(err.Error(), "marshal CA state") {
		t.Fatalf("Revoke with an unrepresentable timestamp = %v, want a marshal error", err)
	}
}

// TestFileCALoadOrCreateCertificateFailure covers x509.CreateCertificate
// rejecting the CA template: a clock far enough in the future pushes NotAfter
// outside the range ASN.1 times can represent.
func TestFileCALoadOrCreateCertificateFailure(t *testing.T) {
	dir := t.TempDir()
	ca := &FileCA{
		dir:       dir,
		statePath: filepath.Join(dir, caStateFile),
		now:       func() time.Time { return time.Date(9999, 12, 1, 0, 0, 0, 0, time.UTC) },
	}
	if err := ca.loadOrCreate(); err == nil || !strings.Contains(err.Error(), "create CA certificate") {
		t.Fatalf("loadOrCreate with an unrepresentable clock = %v, want a create certificate error", err)
	}
}

// TestFileCAIssueCreateCertificateFailure covers x509.CreateCertificate
// rejecting the leaf template: a clock before the common era makes NotBefore
// impossible to marshal.
func TestFileCAIssueCreateCertificateFailure(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	ca.now = func() time.Time { return time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC) }
	if _, err := ca.Issue(context.Background(), IssueRequest{HostID: "node-a", Kind: CertificateClient}); err == nil || !strings.Contains(err.Error(), "sign certificate") {
		t.Fatalf("Issue with an unrepresentable clock = %v, want a signing error", err)
	}
}

// TestSerialStringEmptyInputs covers SerialString's nil guards.
func TestSerialStringEmptyInputs(t *testing.T) {
	if got := SerialString(nil); got != "" {
		t.Errorf("SerialString(nil) = %q, want empty", got)
	}
	if got := SerialString(&x509.Certificate{}); got != "" {
		t.Errorf("SerialString(cert without serial) = %q, want empty", got)
	}
}

// TestIdentityFromCertificateSkipsForeignURIs covers the SAN walk skipping
// URIs with another scheme or host and atc URIs with an empty host ID.
func TestIdentityFromCertificateSkipsForeignURIs(t *testing.T) {
	cert := &x509.Certificate{
		Subject:      pkix.Name{CommonName: "node-a"},
		SerialNumber: big.NewInt(0x2a),
		URIs: []*url.URL{
			{Scheme: "https", Host: identityURIHost, Path: "/node-evil"},
			{Scheme: identityURIScheme, Host: "elsewhere", Path: "/node-evil"},
			{Scheme: identityURIScheme, Host: identityURIHost, Path: "/"},
			{Scheme: identityURIScheme, Host: identityURIHost, Path: "/node-a"},
		},
	}
	identity, err := IdentityFromCertificate(cert)
	if err != nil {
		t.Fatalf("IdentityFromCertificate: %v", err)
	}
	if identity.HostID != "node-a" {
		t.Fatalf("host ID = %q, want node-a", identity.HostID)
	}

	emptyPath := &x509.Certificate{URIs: []*url.URL{{Scheme: identityURIScheme, Host: identityURIHost, Path: "/"}}}
	if _, err := IdentityFromCertificate(emptyPath); err == nil {
		t.Error("an atc URI with an empty host ID must not yield an identity")
	}
}
