package agent_test

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/agent"
)

func parseCertPEM(t *testing.T, pemBytes []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("not a certificate PEM block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return cert
}

func TestFileCAIssueClientIdentity(t *testing.T) {
	dir := t.TempDir()
	ca, err := agent.OpenFileCA(dir, time.Hour)
	if err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}

	issued, err := ca.Issue(context.Background(), agent.IssueRequest{HostID: "node-a", Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	cert := parseCertPEM(t, issued.CertificatePEM)

	identity, err := agent.IdentityFromCertificate(cert)
	if err != nil {
		t.Fatalf("IdentityFromCertificate: %v", err)
	}
	if identity.HostID != "node-a" {
		t.Errorf("host ID = %q, want node-a", identity.HostID)
	}
	if identity.Serial != agent.SerialString(cert) {
		t.Errorf("serial = %q, want %q", identity.Serial, agent.SerialString(cert))
	}
	if cert.Subject.CommonName != "node-a" {
		t.Errorf("common name = %q, want node-a", cert.Subject.CommonName)
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("ext key usage = %v, want client auth only", cert.ExtKeyUsage)
	}
	if !issued.NotAfter.Equal(cert.NotAfter) {
		t.Errorf("IssuedCertificate.NotAfter = %v, cert = %v", issued.NotAfter, cert.NotAfter)
	}
	if !cert.NotAfter.After(time.Now()) || cert.NotAfter.After(time.Now().Add(time.Hour+time.Minute)) {
		t.Errorf("unexpected certificate lifetime: %v", cert.NotAfter)
	}

	// The CA key is private and the certificate is public.
	if info, err := os.Stat(filepath.Join(dir, "ca.key")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("ca.key mode = %v, %v; want 0600", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ca.crt")); err != nil {
		t.Errorf("ca.crt missing: %v", err)
	}
	if len(ca.TrustBundlePEM()) == 0 || ca.Certificate() == nil {
		t.Error("expected a trust bundle and CA certificate")
	}
}

func TestFileCAServerCertificate(t *testing.T) {
	ca, err := agent.OpenFileCA(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}
	issued, err := ca.Issue(context.Background(), agent.IssueRequest{
		HostID:   "atc-agent",
		Kind:     agent.CertificateServer,
		DNSNames: []string{"localhost", "atc.example.ts.net", "atc.example.ts.net"},
		TTL:      time.Minute,
	})
	if err != nil {
		t.Fatalf("Issue server certificate: %v", err)
	}
	cert := parseCertPEM(t, issued.CertificatePEM)
	if len(cert.DNSNames) != 3 {
		t.Errorf("DNS names = %v, want three unique entries", cert.DNSNames)
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("ext key usage = %v, want server auth only", cert.ExtKeyUsage)
	}
	if _, err := agent.IdentityFromCertificate(cert); err == nil {
		t.Error("server certificate must not carry a host identity")
	}
}

func TestFileCAIssueValidation(t *testing.T) {
	ca, err := agent.OpenFileCA(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		req  agent.IssueRequest
	}{
		{"empty host", agent.IssueRequest{HostID: "  ", Kind: agent.CertificateClient}},
		{"invalid host", agent.IssueRequest{HostID: "bad host/id", Kind: agent.CertificateClient}},
		{"bad kind", agent.IssueRequest{HostID: "node-a", Kind: "bogus"}},
	} {
		if _, err := ca.Issue(ctx, tc.req); err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ca.Issue(cancelled, agent.IssueRequest{HostID: "node-a", Kind: agent.CertificateClient}); err == nil {
		t.Error("expected context cancellation to abort issue")
	}
}

func TestFileCARevocationPersists(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	ca, err := agent.OpenFileCA(dir, time.Hour)
	if err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}

	first, err := ca.Issue(ctx, agent.IssueRequest{HostID: "node-a", Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	second, err := ca.Issue(ctx, agent.IssueRequest{HostID: "node-a", Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	other, err := ca.Issue(ctx, agent.IssueRequest{HostID: "node-b", Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	serial := agent.SerialString(first.Certificate)
	if revoked, err := ca.IsRevoked(ctx, serial); err != nil || revoked {
		t.Fatalf("IsRevoked before revoke = %v, %v", revoked, err)
	}
	if err := ca.Revoke(ctx, serial, "test"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := ca.Revoke(ctx, serial, "test"); err != nil {
		t.Fatalf("second Revoke should be idempotent: %v", err)
	}

	reopened, err := agent.OpenFileCA(dir, time.Hour)
	if err != nil {
		t.Fatalf("reopen CA: %v", err)
	}
	if revoked, err := reopened.IsRevoked(ctx, serial); err != nil || !revoked {
		t.Fatalf("IsRevoked after reopen = %v, %v; want true", revoked, err)
	}
	if revoked, err := reopened.IsRevoked(ctx, agent.SerialString(other.Certificate)); err != nil || revoked {
		t.Fatalf("unrelated serial revoked = %v, %v", revoked, err)
	}

	count, err := reopened.RevokeHost(ctx, "node-a", "decommissioned")
	if err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}
	// first was already revoked; second is newly revoked.
	if count != 1 {
		t.Errorf("RevokeHost revoked %d, want 1", count)
	}
	if revoked, _ := reopened.IsRevoked(ctx, agent.SerialString(second.Certificate)); !revoked {
		t.Error("expected the second node-a certificate to be revoked")
	}
	if count, err := reopened.RevokeHost(ctx, "node-a", "again"); err != nil || count != 0 {
		t.Errorf("second RevokeHost = %d, %v; want 0, nil", count, err)
	}
}

func TestFileCAIncompleteOrCorruptState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), []byte("not a cert"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.OpenFileCA(dir, time.Hour); err == nil {
		t.Error("expected an error for a certificate without a key")
	}

	dir = t.TempDir()
	if _, err := agent.OpenFileCA(dir, time.Hour); err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca-state.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.OpenFileCA(dir, time.Hour); err == nil || !strings.Contains(err.Error(), "CA state") {
		t.Errorf("expected a CA state parse error, got %v", err)
	}

	if _, err := agent.OpenFileCA("", time.Hour); err == nil {
		t.Error("expected an error for an empty CA directory")
	}
}

func TestIdentityFromCertificateRejectsUnknownCertificate(t *testing.T) {
	if _, err := agent.IdentityFromCertificate(nil); err == nil {
		t.Error("nil certificate should fail")
	}
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: "plain"}}
	if _, err := agent.IdentityFromCertificate(cert); err == nil {
		t.Error("certificate without the atc URI SAN should fail")
	}
}
