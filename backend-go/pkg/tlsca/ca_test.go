package tlsca

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func fixedOptions() Options {
	return Options{Now: func() time.Time { return testNow }}
}

func newCA(t *testing.T, opts Options) (*CA, string) {
	t.Helper()
	dir := t.TempDir()
	ca, err := Open(dir, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return ca, dir
}

func issue(t *testing.T, ca *CA, req Request) Issued {
	t.Helper()
	got, err := ca.Issue(context.Background(), req)
	if err != nil {
		t.Fatalf("Issue(%+v): %v", req, err)
	}
	return got
}

func rootCertificate(t *testing.T, ca *CA) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(ca.TrustBundlePEM())
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatal("trust bundle is not a PEM certificate")
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse root: %v", err)
	}
	return root
}

func verifyLeaf(t *testing.T, ca *CA, leaf *x509.Certificate) {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(rootCertificate(t, ca))
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, CurrentTime: testNow}); err != nil {
		t.Fatalf("leaf does not verify against the root: %v", err)
	}
}

func TestOpenCreatesRootAndReusesIt(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	fingerprint := ca.Status().Fingerprint
	if fingerprint == "" {
		t.Fatal("empty root fingerprint")
	}
	for name, want := range map[string]os.FileMode{"ca.key": 0o600, "ca.crt": 0o644} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %04o, want %04o", name, got, want)
		}
	}
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.Status().Fingerprint; got != fingerprint {
		t.Fatalf("reopened fingerprint = %s, want %s", got, fingerprint)
	}
}

func TestOpenRefusesGroupReadableKey(t *testing.T) {
	_, dir := newCA(t, fixedOptions())
	keyPath := filepath.Join(dir, "ca.key")
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	_, err := Open(dir, fixedOptions())
	if err == nil {
		t.Fatal("expected Open to refuse a group/other-readable key")
	}
	if !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("error %q does not carry a chmod hint", err)
	}
}

func TestTrustBundleIsACertificateAuthority(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	root := rootCertificate(t, ca)
	if !root.IsCA {
		t.Fatal("root is not a CA")
	}
	if root.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Fatal("root lacks certificate-signing usage")
	}
	if !root.MaxPathLenZero || root.MaxPathLen != 0 {
		t.Fatalf("root MaxPathLen = %d (zero=%v), want 0", root.MaxPathLen, root.MaxPathLenZero)
	}
	if root.Subject.CommonName != "Air Traffic Control Internal CA" {
		t.Fatalf("root CN = %q", root.Subject.CommonName)
	}
	if len(root.Subject.Organization) != 1 || root.Subject.Organization[0] != "Air Traffic Control" {
		t.Fatalf("root organization = %v", root.Subject.Organization)
	}
	if validity := root.NotAfter.Sub(root.NotBefore); validity < 9*365*24*time.Hour {
		t.Fatalf("root validity = %v, want about 10 years", validity)
	}
}

func TestIssueVerifiesAndCarriesSANs(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	ips := []net.IP{net.ParseIP("10.0.0.5"), net.ParseIP("fd00::5")}
	got := issue(t, ca, Request{DNSNames: []string{"svc.example.com", "*.example.com"}, IPAddresses: ips})
	if got.Serial == "" {
		t.Fatal("empty serial")
	}
	if got.Serial != SerialString(got.Certificate) {
		t.Fatalf("serial = %q, certificate serial = %q", got.Serial, SerialString(got.Certificate))
	}
	if len(got.CertificatePEM) == 0 || len(got.PrivateKeyPEM) == 0 {
		t.Fatal("missing certificate or key PEM")
	}
	leaf := got.Certificate
	verifyLeaf(t, ca, leaf)
	if leaf.Subject.CommonName != "svc.example.com" {
		t.Fatalf("CN = %q, want the first DNS name", leaf.Subject.CommonName)
	}
	if strings.Join(leaf.DNSNames, ",") != "svc.example.com,*.example.com" {
		t.Fatalf("DNS SANs = %v", leaf.DNSNames)
	}
	if len(leaf.IPAddresses) != 2 || !leaf.IPAddresses[0].Equal(ips[0]) || !leaf.IPAddresses[1].Equal(ips[1]) {
		t.Fatalf("IP SANs = %v", leaf.IPAddresses)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("EKU = %v, want only ServerAuth", leaf.ExtKeyUsage)
	}
	if leaf.IsCA {
		t.Fatal("leaf is a CA")
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Fatalf("key usage = %v", leaf.KeyUsage)
	}
	if !leaf.NotBefore.Equal(testNow.Add(-time.Minute)) {
		t.Fatalf("NotBefore = %s, want now-1m", leaf.NotBefore)
	}
	if !got.NotAfter.Equal(leaf.NotAfter) {
		t.Fatalf("Issued.NotAfter = %s, certificate = %s", got.NotAfter, leaf.NotAfter)
	}
}

func TestIssueCommonNameDefaults(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	if got := issue(t, ca, Request{IPAddresses: []net.IP{net.ParseIP("10.0.0.9")}}); got.Certificate.Subject.CommonName != "10.0.0.9" {
		t.Fatalf("IP-only CN = %q", got.Certificate.Subject.CommonName)
	}
	if got := issue(t, ca, Request{DNSNames: []string{"a.example.com"}, CommonName: "explicit"}); got.Certificate.Subject.CommonName != "explicit" {
		t.Fatalf("explicit CN = %q", got.Certificate.Subject.CommonName)
	}
}

func TestIssueTTLDefaultAndClamps(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	cases := []struct {
		name string
		ttl  time.Duration
		want time.Duration
	}{
		{"default", 0, 90 * 24 * time.Hour},
		{"max clamp", 2 * 365 * 24 * time.Hour, 365 * 24 * time.Hour},
		{"min clamp", time.Second, time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := issue(t, ca, Request{DNSNames: []string{"ttl.example.com"}, TTL: tc.ttl})
			if delta := got.NotAfter.Sub(testNow); delta != tc.want {
				t.Fatalf("TTL = %v, want %v", delta, tc.want)
			}
		})
	}
}

func TestIssueClampsToRootExpiry(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	root := rootCertificate(t, ca)
	ca.opts.Now = func() time.Time { return root.NotAfter.Add(-5 * time.Minute) }
	got := issue(t, ca, Request{DNSNames: []string{"late.example.com"}})
	if !got.NotAfter.Equal(root.NotAfter) {
		t.Fatalf("NotAfter = %s, want root expiry %s", got.NotAfter, root.NotAfter)
	}

	ca.opts.Now = func() time.Time { return root.NotAfter.Add(time.Minute) }
	if _, err := ca.Issue(context.Background(), Request{DNSNames: []string{"expired.example.com"}}); err == nil {
		t.Fatal("expected an error from an expired CA")
	}
}

func TestIssueValidation(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	manyNames := make([]string, 0, maxSANs+1)
	for i := 0; i <= maxSANs; i++ {
		manyNames = append(manyNames, "host"+strings.Repeat("a", i)+".example.com")
	}
	cases := []struct {
		name string
		req  Request
	}{
		{"no SAN", Request{}},
		{"too many SANs", Request{DNSNames: manyNames}},
		{"space in DNS", Request{DNSNames: []string{"bad name"}}},
		{"uppercase DNS", Request{DNSNames: []string{"UPPER.example.com"}}},
		{"leading dash", Request{DNSNames: []string{"-bad.example.com"}}},
		{"empty label", Request{DNSNames: []string{"a..example.com"}}},
		{"bare wildcard", Request{DNSNames: []string{"*."}}},
		{"unspecified IP", Request{IPAddresses: []net.IP{net.IPv4(0, 0, 0, 0)}}},
		{"multicast IP", Request{IPAddresses: []net.IP{net.ParseIP("224.0.0.1")}}},
		{"nil IP", Request{IPAddresses: []net.IP{nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ca.Issue(context.Background(), tc.req); err == nil {
				t.Fatalf("expected a validation error for %+v", tc.req)
			}
		})
	}

	exactly20 := make([]string, maxSANs)
	for i := range exactly20 {
		exactly20[i] = "host" + strings.Repeat("a", i) + ".example.com"
	}
	issue(t, ca, Request{DNSNames: exactly20})
}

func TestIssueCanceledContext(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ca.Issue(ctx, Request{DNSNames: []string{"svc.example.com"}}); err == nil {
		t.Fatal("expected a canceled-context error")
	}
	if err := ca.Revoke(ctx, "ABC", "test"); err == nil {
		t.Fatal("expected a canceled-context error from Revoke")
	}
}

func TestStateRecordsListsAndRevokes(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	long := issue(t, ca, Request{DNSNames: []string{"long.example.com"}, TTL: 2 * time.Hour})
	short := issue(t, ca, Request{DNSNames: []string{"short.example.com"}, IPAddresses: []net.IP{net.ParseIP("10.1.2.3")}, TTL: time.Hour})

	info, err := os.Stat(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("state mode = %04o, want 0600", got)
	}

	list := ca.List()
	if len(list) != 2 {
		t.Fatalf("List() returned %d entries", len(list))
	}
	if list[0].Serial != short.Serial || list[1].Serial != long.Serial {
		t.Fatalf("List() not sorted by expiry: %s, %s", list[0].Serial, list[1].Serial)
	}
	if list[0].CommonName != "short.example.com" || len(list[0].IPAddresses) != 1 || list[0].IPAddresses[0] != "10.1.2.3" {
		t.Fatalf("stored entry = %+v", list[0])
	}
	if !list[0].IssuedAt.Equal(testNow) || !list[0].NotAfter.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("stored times = issued %s, notAfter %s", list[0].IssuedAt, list[0].NotAfter)
	}

	if err := ca.Revoke(context.Background(), long.Serial, "rotated"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := ca.Revoke(context.Background(), long.Serial, "again"); err != nil {
		t.Fatalf("second Revoke should be a no-op: %v", err)
	}
	if err := ca.Revoke(context.Background(), "DEADBEEF", ""); !errors.Is(err, ErrUnknownSerial) {
		t.Fatalf("unknown serial error = %v, want ErrUnknownSerial", err)
	}
	if err := ca.Revoke(context.Background(), "  ", ""); err == nil {
		t.Fatal("expected an error for an empty serial")
	}

	status := ca.Status()
	if status.IssuedCount != 2 || status.RevokedCount != 1 {
		t.Fatalf("status counts = issued %d, revoked %d", status.IssuedCount, status.RevokedCount)
	}
	for _, entry := range ca.List() {
		if entry.Serial == long.Serial {
			if !entry.Revoked || entry.RevokedReason != "rotated" {
				t.Fatalf("revoked entry = %+v", entry)
			}
		}
	}
}

func TestCorruptStateFailsOpen(t *testing.T) {
	cases := map[string]string{
		"malformed JSON":   `{"issued": [`,
		"unknown field":    `{"issued":[],"revoked":{},"extra":1}`,
		"trailing data":    `{"issued":[],"revoked":{}} {}`,
		"wrong value type": `{"issued":"nope","revoked":{}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			_, dir := newCA(t, fixedOptions())
			if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(content), 0o600); err != nil {
				t.Fatalf("write state: %v", err)
			}
			if _, err := Open(dir, fixedOptions()); err == nil {
				t.Fatalf("expected Open to fail on %s", name)
			}
		})
	}
}

func TestExpiredEntriesArePruned(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	expired := issue(t, ca, Request{DNSNames: []string{"expired.example.com"}, TTL: time.Hour})
	live := issue(t, ca, Request{DNSNames: []string{"live.example.com"}, TTL: 48 * time.Hour})

	// Reopening later prunes on load.
	late := func() time.Time { return testNow.Add(2 * time.Hour) }
	reopened, err := Open(dir, Options{Now: late})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	list := reopened.List()
	if len(list) != 1 || list[0].Serial != live.Serial {
		t.Fatalf("after prune List() = %+v, want only %s", list, live.Serial)
	}

	// A save at a later time prunes the expired record from the file too.
	reopened.opts.Now = func() time.Time { return testNow.Add(49 * time.Hour) }
	issue(t, reopened, Request{DNSNames: []string{"new.example.com"}, TTL: time.Hour})
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if strings.Contains(string(data), expired.Serial) {
		t.Fatalf("expired serial %s survived a save", expired.Serial)
	}
}

func TestCapRefusalKeepsLiveRecords(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	ca.mu.Lock()
	for i := 0; i < maxStored; i++ {
		ca.state.Issued = append(ca.state.Issued, storedCert{
			Serial:     "SERIAL" + strings.Repeat("0", 4),
			CommonName: "full.example.com",
			NotAfter:   testNow.Add(24 * time.Hour),
			IssuedAt:   testNow,
		})
	}
	ca.mu.Unlock()

	_, err := ca.Issue(context.Background(), Request{DNSNames: []string{"overflow.example.com"}})
	if err == nil {
		t.Fatal("expected the cap to refuse issuance")
	}
	if !strings.Contains(err.Error(), "1000") {
		t.Fatalf("cap error %q does not name the count", err)
	}
	if got := len(ca.List()); got != maxStored {
		t.Fatalf("after refusal %d records remain, want %d", got, maxStored)
	}
}

func TestConcurrentIssueRecordsEverySerial(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	const workers = 12
	serials := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := ca.Issue(context.Background(), Request{DNSNames: []string{"parallel.example.com"}})
			if err != nil {
				t.Errorf("Issue: %v", err)
				return
			}
			serials <- got.Serial
		}()
	}
	wg.Wait()
	close(serials)

	seen := map[string]bool{}
	for serial := range serials {
		if seen[serial] {
			t.Fatalf("duplicate serial %s", serial)
		}
		seen[serial] = true
	}
	if len(seen) != workers {
		t.Fatalf("recorded %d serials, want %d", len(seen), workers)
	}
	if got := len(ca.List()); got != workers {
		t.Fatalf("List() has %d entries, want %d", got, workers)
	}
}
