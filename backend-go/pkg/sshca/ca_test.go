package sshca

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *testClock { return &testClock{t: testNow} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func fixedOptions() Options { return Options{Now: func() time.Time { return testNow }} }

func newCA(t *testing.T, opts Options) (*CA, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "sshca")
	ca, err := Open(dir, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return ca, dir
}

func hostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	return signer.PublicKey()
}

func issueHost(t *testing.T, ca *CA, req Request) Issued {
	t.Helper()
	got, err := ca.IssueHost(context.Background(), req)
	if err != nil {
		t.Fatalf("IssueHost(%+v): %v", req, err)
	}
	return got
}

func caPublicKey(t *testing.T, ca *CA) ssh.PublicKey {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(ca.Status().PublicKey))
	if err != nil {
		t.Fatalf("parse CA public key: %v", err)
	}
	return pub
}

func hostChecker(t *testing.T, ca *CA) *ssh.CertChecker {
	t.Helper()
	authority := caPublicKey(t, ca)
	return &ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, address string) bool {
			return bytes.Equal(auth.Marshal(), authority.Marshal())
		},
		Clock: func() time.Time { return testNow },
	}
}

func TestOpenCreatesMaterialAndReusesCA(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	for path, want := range map[string]os.FileMode{
		dir:                         0o700,
		filepath.Join(dir, keyFile): 0o600,
		filepath.Join(dir, pubFile): 0o644,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %04o, want %04o", path, got, want)
		}
	}
	first := ca.Status()
	if !strings.HasPrefix(first.Fingerprint, "SHA256:") {
		t.Fatalf("fingerprint = %q, want a SHA256: prefix", first.Fingerprint)
	}
	if got := caPublicKey(t, ca).Type(); got != ssh.KeyAlgoED25519 {
		t.Fatalf("CA key type = %q, want %q", got, ssh.KeyAlgoED25519)
	}
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	second := reopened.Status()
	if first.Fingerprint != second.Fingerprint || first.PublicKey != second.PublicKey {
		t.Fatalf("reopen changed the CA: %+v != %+v", first, second)
	}
}

func TestOpenRefusesUnsafeMaterial(t *testing.T) {
	_, dir := newCA(t, fixedOptions())
	keyPath, pubPath := filepath.Join(dir, keyFile), filepath.Join(dir, pubFile)
	if err := os.Chmod(keyPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("group-readable key: err = %v, want a chmod 600 hint", err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(pubPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("missing public key: err = %v, want an incomplete-material error", err)
	}
	if err := os.WriteFile(pubPath, []byte("not a key\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("invalid public key was accepted")
	}
	other, otherDir := newCA(t, fixedOptions())
	_ = other
	otherPub, err := os.ReadFile(filepath.Join(otherDir, pubFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pubPath, otherPub, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched public key: err = %v, want a mismatch error", err)
	}
}

func TestOpenRejectsEmptyDir(t *testing.T) {
	if _, err := Open("   ", fixedOptions()); err == nil {
		t.Fatal("blank directory was accepted")
	}
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filePath, fixedOptions()); err == nil {
		t.Fatal("a regular file was accepted as the CA directory")
	}
}

func TestOpenRejectsInvalidPrivateKey(t *testing.T) {
	_, dir := newCA(t, fixedOptions())
	if err := os.WriteFile(filepath.Join(dir, keyFile), []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("invalid private key was accepted")
	}
}

func TestOpenRejectsMultiKeyPublicFile(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	pubPath := filepath.Join(dir, pubFile)
	data, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, ssh.MarshalAuthorizedKey(caPublicKey(t, ca))...)
	if err := os.WriteFile(pubPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil || !strings.Contains(err.Error(), "more than one key") {
		t.Fatalf("multi-key public file: err = %v, want a refusal", err)
	}
}

func TestOpenRefusesToGenerateInReadOnlyDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sshca")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("Open succeeded in a read-only directory")
	}
}

func TestOpenUsesRealClockByDefault(t *testing.T) {
	ca, _ := newCA(t, Options{})
	got := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	if remaining := time.Until(got.NotAfter); remaining < 29*24*time.Hour || remaining > 30*24*time.Hour {
		t.Fatalf("default TTL leaves %s, want about 30 days", remaining)
	}
}

func TestIssueHostCertificate(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	key := hostKey(t)
	got := issueHost(t, ca, Request{PublicKey: key, Principals: []string{"web.home", "10.0.0.5"}})
	cert := got.Certificate
	if cert == nil {
		t.Fatal("nil certificate")
	}
	if cert.CertType != ssh.HostCert {
		t.Fatalf("cert type = %d, want HostCert", cert.CertType)
	}
	if cert.KeyId != "atc-host:web.home" {
		t.Fatalf("key id = %q, want the first-principal default", cert.KeyId)
	}
	if cert.Serial == 0 || got.Serial != strconv.FormatUint(cert.Serial, 10) {
		t.Fatalf("serial = %d / %q, want one non-zero decimal pair", cert.Serial, got.Serial)
	}
	if len(cert.Nonce) != 16 {
		t.Fatalf("nonce length = %d, want 16", len(cert.Nonce))
	}
	if want := uint64(testNow.Add(-time.Minute).Unix()); cert.ValidAfter != want {
		t.Fatalf("ValidAfter = %d, want %d (now - 1m)", cert.ValidAfter, want)
	}
	if want := uint64(testNow.Add(30 * 24 * time.Hour).Unix()); cert.ValidBefore != want {
		t.Fatalf("ValidBefore = %d, want %d (now + default TTL)", cert.ValidBefore, want)
	}
	if !got.NotAfter.Equal(time.Unix(int64(cert.ValidBefore), 0)) {
		t.Fatalf("NotAfter = %s, does not match the certificate", got.NotAfter)
	}
	if len(cert.Extensions) != 0 || len(cert.CriticalOptions) != 0 {
		t.Fatalf("unexpected extensions %v or critical options %v", cert.Extensions, cert.CriticalOptions)
	}
	if !bytes.Equal(cert.Key.Marshal(), key.Marshal()) {
		t.Fatal("certificate does not certify the requested key")
	}

	parsed, _, _, rest, err := ssh.ParseAuthorizedKey(got.AuthorizedKey)
	if err != nil || len(bytes.TrimSpace(rest)) != 0 {
		t.Fatalf("parse authorized key: %v (rest %q)", err, rest)
	}
	if _, ok := parsed.(*ssh.Certificate); !ok {
		t.Fatalf("authorized key type = %T, want *ssh.Certificate", parsed)
	}

	checker := hostChecker(t, ca)
	for _, principal := range []string{"web.home", "10.0.0.5"} {
		if err := checker.CheckCert(principal, cert); err != nil {
			t.Fatalf("CheckCert(%q): %v", principal, err)
		}
	}
	if err := checker.CheckCert("other.home", cert); err == nil {
		t.Fatal("CheckCert accepted a principal that was never certified")
	}

	list := ca.List()
	if len(list) != 1 || list[0].PublicKeyFingerprint != ssh.FingerprintSHA256(key) {
		t.Fatalf("list = %+v, want one record with the certified key fingerprint", list)
	}

	custom := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"db.home"}, KeyID: " custom "})
	if custom.Certificate.KeyId != "custom" {
		t.Fatalf("key id = %q, want the trimmed explicit value", custom.Certificate.KeyId)
	}
}

func TestIssueHostTTLClamping(t *testing.T) {
	ca, _ := newCA(t, Options{DefaultTTL: 24 * time.Hour, MaxTTL: 48 * time.Hour, Now: func() time.Time { return testNow }})
	for name, tc := range map[string]struct {
		ttl  time.Duration
		want time.Duration
	}{
		"default":   {0, 24 * time.Hour},
		"over max":  {100 * time.Hour, 48 * time.Hour},
		"under min": {30 * time.Minute, time.Hour},
		"inside":    {6 * time.Hour, 6 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			got := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}, TTL: tc.ttl})
			if want := time.Unix(testNow.Add(tc.want).Unix(), 0); !got.NotAfter.Equal(want) {
				t.Fatalf("NotAfter = %s, want %s", got.NotAfter, want)
			}
		})
	}
}

func TestIssueHostValidation(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	issued := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	many := make([]string, maxPrincipals+1)
	for i := range many {
		many[i] = fmt.Sprintf("host%d", i)
	}
	cases := map[string]Request{
		"nil key":             {Principals: []string{"h"}},
		"certified key":       {PublicKey: issued.Certificate, Principals: []string{"h"}},
		"no principals":       {PublicKey: hostKey(t)},
		"empty principals":    {PublicKey: hostKey(t), Principals: []string{" ", ""}},
		"too many principals": {PublicKey: hostKey(t), Principals: many},
		"comma principal":     {PublicKey: hostKey(t), Principals: []string{"a,b"}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ca.IssueHost(context.Background(), req); err == nil {
				t.Fatalf("IssueHost(%+v) succeeded, want an error", req)
			}
		})
	}

	got := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{" a ", "a", "b"}})
	if joined := strings.Join(got.Certificate.ValidPrincipals, ","); joined != "a,b" {
		t.Fatalf("principals = %q, want the trimmed de-duplicated list", joined)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ca.IssueHost(ctx, Request{PublicKey: hostKey(t), Principals: []string{"h"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: err = %v, want context.Canceled", err)
	}
}

func TestIssueHostDistinctSerials(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		got := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
		if seen[got.Serial] {
			t.Fatalf("duplicate serial %s", got.Serial)
		}
		seen[got.Serial] = true
	}
	if got := len(ca.List()); got != 5 {
		t.Fatalf("stored certificates = %d, want 5", got)
	}
}

func TestIssueHostStateWriteFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := ca.IssueHost(context.Background(), Request{PublicKey: hostKey(t), Principals: []string{"h"}}); err == nil {
		t.Fatal("issue succeeded although the state could not be written")
	}
	if got := ca.List(); len(got) != 0 {
		t.Fatalf("failed issue left records behind: %+v", got)
	}
}

func TestIssueHostCanceledBeforeSave(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	ca.opts.Now = func() time.Time {
		calls++
		if calls == 1 {
			cancel()
		}
		return testNow
	}
	if _, err := ca.IssueHost(ctx, Request{PublicKey: hostKey(t), Principals: []string{"h"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := ca.List(); len(got) != 0 {
		t.Fatalf("canceled issue left records behind: %+v", got)
	}
}

func TestKnownHostsAuthorityLine(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	caKey := caPublicKey(t, ca)
	for pattern, wantPrefix := range map[string]string{"": "@cert-authority * ", "*.home": "@cert-authority *.home "} {
		line := ca.KnownHostsAuthorityLine(pattern)
		if !strings.HasPrefix(line, wantPrefix) {
			t.Fatalf("line = %q, want prefix %q", line, wantPrefix)
		}
		fields := strings.Fields(line)
		if len(fields) != 4 {
			t.Fatalf("line = %q, want four fields", line)
		}
		key, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(strings.Join(fields[2:], " ")))
		if err != nil || len(rest) != 0 {
			t.Fatalf("parse key part: %v", err)
		}
		if !bytes.Equal(key.Marshal(), caKey.Marshal()) {
			t.Fatal("known_hosts line does not carry the CA public key")
		}
	}
}

func issueUser(t *testing.T, ca *CA, req Request) Issued {
	t.Helper()
	got, err := ca.IssueUser(context.Background(), req)
	if err != nil {
		t.Fatalf("IssueUser(%+v): %v", req, err)
	}
	return got
}

func TestIssueUserCertificate(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	key := hostKey(t)
	got := issueUser(t, ca, Request{PublicKey: key, Principals: []string{"alice", "bob"}})
	cert := got.Certificate
	if cert == nil || cert.CertType != ssh.UserCert {
		t.Fatalf("cert = %+v, want a user certificate", cert)
	}
	if cert.KeyId != "atc-user:alice" {
		t.Fatalf("key id = %q, want the first-principal default", cert.KeyId)
	}
	if cert.Serial == 0 || got.Serial != strconv.FormatUint(cert.Serial, 10) {
		t.Fatalf("serial = %d / %q, want one non-zero decimal pair", cert.Serial, got.Serial)
	}
	if len(cert.Nonce) != 16 {
		t.Fatalf("nonce length = %d, want 16", len(cert.Nonce))
	}
	if want := uint64(testNow.Add(-time.Minute).Unix()); cert.ValidAfter != want {
		t.Fatalf("ValidAfter = %d, want %d (now - 1m)", cert.ValidAfter, want)
	}
	if want := uint64(testNow.Add(30 * 24 * time.Hour).Unix()); cert.ValidBefore != want {
		t.Fatalf("ValidBefore = %d, want %d (now + default TTL)", cert.ValidBefore, want)
	}
	if len(cert.CriticalOptions) != 0 {
		t.Fatalf("critical options = %v, want none", cert.CriticalOptions)
	}
	wantExt := []string{"permit-X11-forwarding", "permit-agent-forwarding", "permit-port-forwarding", "permit-pty"}
	if len(cert.Extensions) != len(wantExt) {
		t.Fatalf("extensions = %v, want exactly %v", cert.Extensions, wantExt)
	}
	for _, name := range wantExt {
		if value, ok := cert.Extensions[name]; !ok || value != "" {
			t.Fatalf("extension %q = %q (present %v), want an empty value", name, value, ok)
		}
	}
	if !bytes.Equal(cert.Key.Marshal(), key.Marshal()) {
		t.Fatal("certificate does not certify the requested key")
	}

	authority := caPublicKey(t, ca)
	checker := &ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool { return bytes.Equal(auth.Marshal(), authority.Marshal()) },
		Clock:           func() time.Time { return testNow },
	}
	if err := checker.CheckCert("alice", cert); err != nil {
		t.Fatalf("CheckCert(alice): %v", err)
	}
	if err := checker.CheckCert("mallory", cert); err == nil {
		t.Fatal("CheckCert accepted a user that was never certified")
	}

	list := ca.List()
	if len(list) != 1 || list[0].CertType != "user" {
		t.Fatalf("list = %+v, want one record marked user", list)
	}
	custom := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"carol"}, KeyID: " custom "})
	if custom.Certificate.KeyId != "custom" {
		t.Fatalf("key id = %q, want the trimmed explicit value", custom.Certificate.KeyId)
	}
}

func TestIssueUserTTLClamping(t *testing.T) {
	ca, _ := newCA(t, Options{MaxTTL: 48 * time.Hour, Now: func() time.Time { return testNow }})
	for name, tc := range map[string]struct {
		ttl  time.Duration
		want time.Duration
	}{
		"under min": {30 * time.Minute, time.Hour},
		"over max":  {100 * time.Hour, 48 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			got := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}, TTL: tc.ttl})
			if want := time.Unix(testNow.Add(tc.want).Unix(), 0); !got.NotAfter.Equal(want) {
				t.Fatalf("NotAfter = %s, want %s", got.NotAfter, want)
			}
		})
	}
}

func TestIssueUserValidation(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	issued := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}})
	many := make([]string, maxPrincipals+1)
	for i := range many {
		many[i] = fmt.Sprintf("user%d", i)
	}
	cases := map[string]Request{
		"nil key":             {Principals: []string{"alice"}},
		"certified key":       {PublicKey: issued.Certificate, Principals: []string{"alice"}},
		"empty principals":    {PublicKey: hostKey(t), Principals: []string{" ", ""}},
		"too many principals": {PublicKey: hostKey(t), Principals: many},
		"comma principal":     {PublicKey: hostKey(t), Principals: []string{"a,b"}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ca.IssueUser(context.Background(), req); err == nil {
				t.Fatalf("IssueUser(%+v) succeeded, want an error", req)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ca.IssueUser(ctx, Request{PublicKey: hostKey(t), Principals: []string{"alice"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: err = %v, want context.Canceled", err)
	}
}

func TestIssueUserSerialsDistinctFromHost(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		host := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
		user := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}})
		for _, serial := range []string{host.Serial, user.Serial} {
			if seen[serial] {
				t.Fatalf("duplicate serial %s across the host and user profiles", serial)
			}
			seen[serial] = true
		}
	}
	if got := len(ca.List()); got != 10 {
		t.Fatalf("stored certificates = %d, want 10", got)
	}
}

func TestIssueUserSSHKeygen(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	ca, _ := newCA(t, fixedOptions())
	issued := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}})
	path := filepath.Join(t.TempDir(), "user-cert.pub")
	if err := os.WriteFile(path, issued.AuthorizedKey, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(keygen, "-L", "-f", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh-keygen -L: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "user certificate") {
		t.Fatalf("ssh-keygen -L output = %q, want it to say user certificate", out)
	}
}
