package tlsca

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// parseTrustBundle decodes every certificate of the trust bundle in order.
func parseTrustBundle(t *testing.T, ca *CA) []*x509.Certificate {
	t.Helper()
	rest := ca.TrustBundlePEM()
	var out []*x509.Certificate
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			t.Fatalf("trust bundle block type = %q", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("parse trust bundle certificate: %v", err)
		}
		out = append(out, cert)
	}
	return out
}

func trustPool(t *testing.T, ca *CA) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	for _, cert := range parseTrustBundle(t, ca) {
		pool.AddCert(cert)
	}
	return pool
}

func singleRootPool(cert *x509.Certificate) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return pool
}

func verifyWith(t *testing.T, leaf *x509.Certificate, roots *x509.CertPool, want bool) {
	t.Helper()
	_, err := leaf.Verify(x509.VerifyOptions{
		Roots:       roots,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		CurrentTime: testNow,
	})
	if want && err != nil {
		t.Fatalf("leaf %q does not verify: %v", leaf.Subject.CommonName, err)
	}
	if !want && err == nil {
		t.Fatalf("leaf %q verified against a pool it must not chain to", leaf.Subject.CommonName)
	}
}

// rotatedCA returns a CA that already rotated once, with one live certificate
// issued by the retired root.
func rotatedCA(t *testing.T) (*CA, string) {
	t.Helper()
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	return ca, dir
}

func readRootIndex(t *testing.T, dir string) rootIndex {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, rootsDirName, rootIndexFile))
	if err != nil {
		t.Fatalf("read root index: %v", err)
	}
	var idx rootIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parse root index: %v", err)
	}
	return idx
}

func mutateRootIndex(t *testing.T, dir string, mutate func(idx *rootIndex)) {
	t.Helper()
	path := filepath.Join(dir, rootsDirName, rootIndexFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read root index: %v", err)
	}
	var idx rootIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parse root index: %v", err)
	}
	mutate(&idx)
	data, err = json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshal root index: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write root index: %v", err)
	}
}

func TestRotateKeepsOldCertificateVerifiable(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	oldLeaf := issue(t, ca, Request{DNSNames: []string{"old.example.com"}}).Certificate
	oldRoot := rootCertificate(t, ca)

	info, err := ca.Rotate(context.Background())
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	newRoot := rootCertificate(t, ca)
	if fingerprint(newRoot) == fingerprint(oldRoot) {
		t.Fatal("rotation kept the same root")
	}
	if !info.Current || !info.RotatedAt.IsZero() || info.Fingerprint != fingerprint(newRoot) {
		t.Fatalf("rotated RootInfo = %+v", info)
	}
	if info.CommonName != oldRoot.Subject.CommonName {
		t.Fatalf("new root CN = %q, want %q", info.CommonName, oldRoot.Subject.CommonName)
	}
	if !info.NotAfter.Equal(testNow.Add(rootValidity)) {
		t.Fatalf("new root NotAfter = %s, want %s", info.NotAfter, testNow.Add(rootValidity))
	}
	if info.Certificates != 0 {
		t.Fatalf("new root Certificates = %d, want 0", info.Certificates)
	}

	status := ca.Status()
	if len(status.Roots) != 2 {
		t.Fatalf("Status.Roots = %+v, want current and one previous", status.Roots)
	}
	if !status.Roots[0].Current || status.Roots[1].Current {
		t.Fatalf("Status.Roots order = %+v", status.Roots)
	}
	if status.Roots[1].Fingerprint != fingerprint(oldRoot) {
		t.Fatalf("previous root fingerprint = %s, want %s", status.Roots[1].Fingerprint, fingerprint(oldRoot))
	}
	if !status.Roots[1].RotatedAt.Equal(testNow) {
		t.Fatalf("previous root RotatedAt = %s, want %s", status.Roots[1].RotatedAt, testNow)
	}
	if status.Roots[1].Certificates != 1 {
		t.Fatalf("previous root Certificates = %d, want 1", status.Roots[1].Certificates)
	}

	newLeaf := issue(t, ca, Request{DNSNames: []string{"new.example.com"}}).Certificate
	bundle := trustPool(t, ca)
	verifyWith(t, oldLeaf, bundle, true)
	verifyWith(t, newLeaf, bundle, true)
	verifyWith(t, oldLeaf, singleRootPool(newRoot), false)
	verifyWith(t, newLeaf, singleRootPool(oldRoot), false)
	verifyWith(t, oldLeaf, singleRootPool(oldRoot), true)
	verifyWith(t, newLeaf, singleRootPool(newRoot), true)

	listed := ca.List()
	for _, entry := range listed {
		switch entry.CommonName {
		case "old.example.com":
			if entry.RootFingerprint != fingerprint(oldRoot) {
				t.Fatalf("old certificate root = %s, want %s", entry.RootFingerprint, fingerprint(oldRoot))
			}
		case "new.example.com":
			if entry.RootFingerprint != fingerprint(newRoot) {
				t.Fatalf("new certificate root = %s, want %s", entry.RootFingerprint, fingerprint(newRoot))
			}
		}
	}
}

func TestRotateTwiceAccumulates(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	firstLeaf := issue(t, ca, Request{DNSNames: []string{"first.example.com"}, TTL: 24 * time.Hour}).Certificate
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("first Rotate: %v", err)
	}
	secondLeaf := issue(t, ca, Request{DNSNames: []string{"second.example.com"}, TTL: 24 * time.Hour}).Certificate
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("second Rotate: %v", err)
	}

	roots := parseTrustBundle(t, ca)
	if len(roots) != 3 {
		t.Fatalf("trust bundle has %d roots, want 3", len(roots))
	}
	// Both previous roots were rotated at testNow, so the tie breaks on
	// ascending fingerprint.
	if roots[1].Raw != nil && fingerprint(roots[1]) > fingerprint(roots[2]) {
		t.Fatalf("previous roots are not fingerprint-ascending: %s then %s", fingerprint(roots[1]), fingerprint(roots[2]))
	}
	if !bytes.Equal(ca.TrustBundlePEM(), ca.TrustBundlePEM()) {
		t.Fatal("trust bundle is not deterministic")
	}
	status := ca.Status()
	if len(status.Roots) != 3 || !status.Roots[0].Current {
		t.Fatalf("Status.Roots = %+v", status.Roots)
	}
	pool := trustPool(t, ca)
	verifyWith(t, firstLeaf, pool, true)
	verifyWith(t, secondLeaf, pool, true)
}

func TestPreviousRootIndexRecordsFields(t *testing.T) {
	ca, dir := rotatedCA(t)
	old := ca.Status().Roots[1]
	idx := readRootIndex(t, dir)
	if len(idx.Roots) != 1 {
		t.Fatalf("index entries = %+v, want 1", idx.Roots)
	}
	entry := idx.Roots[0]
	if entry.Fingerprint != old.Fingerprint {
		t.Fatalf("index fingerprint = %s, want %s", entry.Fingerprint, old.Fingerprint)
	}
	if entry.SerialNumber != old.SerialNumber {
		t.Fatalf("index serial = %s, want %s", entry.SerialNumber, old.SerialNumber)
	}
	if !entry.NotAfter.Equal(old.NotAfter) {
		t.Fatalf("index notAfter = %s, want %s", entry.NotAfter, old.NotAfter)
	}
	if !entry.RotatedAt.Equal(testNow) {
		t.Fatalf("index rotatedAt = %s, want %s", entry.RotatedAt, testNow)
	}

	for path, want := range map[string]os.FileMode{
		filepath.Join(dir, rootsDirName):                0o700,
		filepath.Join(dir, rootsDirName, rootIndexFile): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %04o, want %04o", path, got, want)
		}
	}
	certPath, keyPath := ca.previousRootPaths(old.Fingerprint)
	for _, path := range []string{certPath, keyPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("%s mode = %04o, want 0600", path, got)
		}
	}
}

// stripRootFingerprints rewrites the state file the way the pre-rotation
// version wrote it, with no root attribution on issued certificates.
func stripRootFingerprints(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, stateFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse state: %v", err)
	}
	issued, _ := raw["issued"].([]any)
	for _, entry := range issued {
		delete(entry.(map[string]any), "rootFingerprint")
	}
	data, err = json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
}

func TestLegacyCertificateAttributedBeforeRotation(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"legacy.example.com"}, TTL: 24 * time.Hour})
	oldRoot := rootCertificate(t, ca)
	stripRootFingerprints(t, dir)

	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	list := reopened.List()
	if len(list) != 1 || list[0].RootFingerprint != fingerprint(oldRoot) {
		t.Fatalf("migrated list = %+v, want the current root %s", list, fingerprint(oldRoot))
	}
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if !strings.Contains(string(data), `"rootFingerprint"`) {
		t.Fatal("migrated attribution was not persisted")
	}

	if _, err := reopened.Rotate(context.Background()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	after := reopened.List()
	if len(after) != 1 || after[0].RootFingerprint != fingerprint(oldRoot) {
		t.Fatalf("after rotation list = %+v, want the legacy root %s", after, fingerprint(oldRoot))
	}
	if after[0].RootFingerprint == fingerprint(rootCertificate(t, reopened)) {
		t.Fatal("legacy certificate was attributed to the newer root")
	}
}

func TestCorruptPreviousRootsIndexFailsOpen(t *testing.T) {
	indexPath := func(dir string) string { return filepath.Join(dir, rootsDirName, rootIndexFile) }
	cases := map[string]func(t *testing.T, dir string){
		"malformed JSON": func(t *testing.T, dir string) {
			writeTestFile(t, indexPath(dir), []byte(`{"roots":[`), 0o600)
		},
		"index is a directory": func(t *testing.T, dir string) {
			path := indexPath(dir)
			if err := os.Remove(path); err != nil {
				t.Fatalf("remove index: %v", err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatalf("mkdir index: %v", err)
			}
		},
		"unknown field": func(t *testing.T, dir string) {
			writeTestFile(t, indexPath(dir), []byte(`{"roots":[],"extra":1}`), 0o600)
		},
		"trailing data": func(t *testing.T, dir string) {
			writeTestFile(t, indexPath(dir), []byte(`{"roots":[]} {}`), 0o600)
		},
		"empty fingerprint": func(t *testing.T, dir string) {
			mutateRootIndex(t, dir, func(idx *rootIndex) { idx.Roots[0].Fingerprint = "" })
		},
		"duplicate fingerprint": func(t *testing.T, dir string) {
			mutateRootIndex(t, dir, func(idx *rootIndex) { idx.Roots = append(idx.Roots, idx.Roots[0]) })
		},
		"missing certificate": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			certPath, _ := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			if err := os.Remove(certPath); err != nil {
				t.Fatalf("remove certificate: %v", err)
			}
		},
		"missing key": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			_, keyPath := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			if err := os.Remove(keyPath); err != nil {
				t.Fatalf("remove key: %v", err)
			}
		},
		"group readable key": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			_, keyPath := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			if err := os.Chmod(keyPath, 0o644); err != nil {
				t.Fatalf("chmod: %v", err)
			}
		},
		"corrupt certificate": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			certPath, _ := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			writeTestFile(t, certPath, []byte("not a certificate"), 0o600)
		},
		"unparsable certificate": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			certPath, _ := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			writeTestFile(t, certPath, pemBytes("CERTIFICATE", []byte("garbage")), 0o600)
		},
		"certificate is a leaf": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			certPath, _ := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			leafCert, _ := selfSignedRoot(t, false)
			writeTestFile(t, certPath, leafCert, 0o600)
		},
		"corrupt key": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			_, keyPath := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			writeTestFile(t, keyPath, []byte("not a key"), 0o600)
		},
		"unparsable key": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			_, keyPath := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			writeTestFile(t, keyPath, pemBytes("PRIVATE KEY", []byte("garbage")), 0o600)
		},
		"key is not ECDSA": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			_, keyPath := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			_, edKey, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatalf("generate ed25519 key: %v", err)
			}
			der, err := x509.MarshalPKCS8PrivateKey(edKey)
			if err != nil {
				t.Fatalf("marshal ed25519 key: %v", err)
			}
			writeTestFile(t, keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
		},
		"mismatched key": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			_, keyPath := (&CA{dir: dir}).previousRootPaths(idx.Roots[0].Fingerprint)
			otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatalf("generate key: %v", err)
			}
			der, err := x509.MarshalPKCS8PrivateKey(otherKey)
			if err != nil {
				t.Fatalf("marshal key: %v", err)
			}
			writeTestFile(t, keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
		},
		"fingerprint mismatch": func(t *testing.T, dir string) {
			idx := readRootIndex(t, dir)
			real := idx.Roots[0].Fingerprint
			fake := strings.Repeat("ab", 32)
			helper := &CA{dir: dir}
			realCert, realKey := helper.previousRootPaths(real)
			fakeCert, fakeKey := helper.previousRootPaths(fake)
			if err := os.Rename(realCert, fakeCert); err != nil {
				t.Fatalf("rename certificate: %v", err)
			}
			if err := os.Rename(realKey, fakeKey); err != nil {
				t.Fatalf("rename key: %v", err)
			}
			mutateRootIndex(t, dir, func(idx *rootIndex) { idx.Roots[0].Fingerprint = fake })
		},
		"serial mismatch": func(t *testing.T, dir string) {
			mutateRootIndex(t, dir, func(idx *rootIndex) { idx.Roots[0].SerialNumber = "ABCD" })
		},
		"notAfter mismatch": func(t *testing.T, dir string) {
			mutateRootIndex(t, dir, func(idx *rootIndex) { idx.Roots[0].NotAfter = idx.Roots[0].NotAfter.Add(time.Hour) })
		},
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			_, dir := rotatedCA(t)
			corrupt(t, dir)
			if _, err := Open(dir, fixedOptions()); err == nil {
				t.Fatalf("Open accepted a %s index", name)
			}
		})
	}
}

func writeTestFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestRotateRenameFailureRollsBack(t *testing.T) {
	for _, target := range []string{certFile, keyFile} {
		t.Run(target, func(t *testing.T) {
			ca, dir := newCA(t, fixedOptions())
			issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
			before := ca.Status().Fingerprint
			original := rotateRename
			t.Cleanup(func() { rotateRename = original })
			rotateRename = func(from, to string) error {
				if filepath.Base(to) == target {
					return errors.New("injected rename failure")
				}
				return os.Rename(from, to)
			}
			if _, err := ca.Rotate(context.Background()); err == nil {
				t.Fatal("Rotate succeeded despite an injected rename failure")
			}
			rotateRename = original

			if got := ca.Status().Fingerprint; got != before {
				t.Fatalf("current root changed to %s, want %s", got, before)
			}
			if roots := parseTrustBundle(t, ca); len(roots) != 1 {
				t.Fatalf("trust bundle has %d roots after rollback, want 1", len(roots))
			}
			if idx := readRootIndex(t, dir); len(idx.Roots) != 0 {
				t.Fatalf("index after rollback = %+v, want empty", idx.Roots)
			}
			reopened, err := Open(dir, fixedOptions())
			if err != nil {
				t.Fatalf("reopen after rollback: %v", err)
			}
			if got := reopened.Status().Fingerprint; got != before {
				t.Fatalf("reopened root = %s, want %s", got, before)
			}
		})
	}
}

func TestRotateIndexWriteFailureRollsBack(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
	before := ca.Status().Fingerprint
	indexPath := filepath.Join(dir, rootsDirName, rootIndexFile)
	if err := os.MkdirAll(indexPath, 0o700); err != nil {
		t.Fatalf("mkdir index path: %v", err)
	}
	if _, err := ca.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate succeeded despite an unwritable index")
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("current root changed to %s, want %s", got, before)
	}
	if err := os.Remove(indexPath); err != nil {
		t.Fatalf("remove index dir: %v", err)
	}
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.Status().Fingerprint; got != before {
		t.Fatalf("reopened root = %s, want %s", got, before)
	}
}

func TestRotateStateSaveFailureRollsBack(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
	before := ca.Status().Fingerprint
	statePath := filepath.Join(dir, stateFile)
	saved, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("mkdir state path: %v", err)
	}
	if _, err := ca.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate succeeded despite an unwritable state")
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("current root changed to %s, want %s", got, before)
	}
	if idx := readRootIndex(t, dir); len(idx.Roots) != 0 {
		t.Fatalf("index after rollback = %+v, want empty", idx.Roots)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state dir: %v", err)
	}
	writeTestFile(t, statePath, saved, 0o600)
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := len(reopened.List()); got != 1 {
		t.Fatalf("reopened list has %d entries, want 1", got)
	}
}

func TestRotatePreviousFilesWriteFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
	before := ca.Status().Fingerprint
	old := rootCertificate(t, ca)
	_, keyPath := ca.previousRootPaths(fingerprint(old))
	if err := os.MkdirAll(keyPath, 0o700); err != nil {
		t.Fatalf("mkdir key path: %v", err)
	}
	if _, err := ca.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate succeeded despite an unwritable previous key")
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("current root changed to %s, want %s", got, before)
	}
	if idx := readRootIndex(t, dir); len(idx.Roots) != 0 {
		t.Fatalf("index after rollback = %+v, want empty", idx.Roots)
	}
}

func TestRotateStageFileFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	ca, dir := newCA(t, fixedOptions())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := ca.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate succeeded in a read-only directory")
	}
}

func TestPreviousRootPrunedWhenCertificatesExpire(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"short.example.com"}, TTL: time.Hour})
	old := rootCertificate(t, ca)
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	certPath, keyPath := ca.previousRootPaths(fingerprint(old))
	for _, path := range []string{certPath, keyPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("previous root file %s missing before pruning: %v", path, err)
		}
	}

	late := func() time.Time { return testNow.Add(2 * time.Hour) }
	reopened, err := Open(dir, Options{Now: late})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if roots := parseTrustBundle(t, reopened); len(roots) != 1 {
		t.Fatalf("trust bundle has %d roots after pruning, want 1", len(roots))
	}
	if roots := reopened.Status().Roots; len(roots) != 1 {
		t.Fatalf("Status.Roots = %+v, want only the current root", roots)
	}
	for _, path := range []string{certPath, keyPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("previous root file %s still exists after pruning (err=%v)", path, err)
		}
	}
	if idx := readRootIndex(t, dir); len(idx.Roots) != 0 {
		t.Fatalf("index after pruning = %+v, want empty", idx.Roots)
	}
}

func TestPruneKeepsPreviousRootWhenIndexCannotBeWritten(t *testing.T) {
	ca, dir := rotatedCA(t)
	indexPath := filepath.Join(dir, rootsDirName, rootIndexFile)
	if err := os.Remove(indexPath); err != nil {
		t.Fatalf("remove index: %v", err)
	}
	if err := os.Mkdir(indexPath, 0o700); err != nil {
		t.Fatalf("mkdir index: %v", err)
	}
	ca.mu.Lock()
	ca.pruneLocked(testNow.Add(48 * time.Hour))
	kept := len(ca.prevRoots)
	ca.mu.Unlock()
	if kept != 1 {
		t.Fatalf("prevRoots = %d after a failed index write, want 1 (trust is kept)", kept)
	}
}

func TestRotateRefusesBeyondPreviousRootCap(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	for i := 0; i < maxPreviousRoots; i++ {
		issue(t, ca, Request{DNSNames: []string{fmt.Sprintf("cap%d.example.com", i)}, TTL: 24 * time.Hour})
		if _, err := ca.Rotate(context.Background()); err != nil {
			t.Fatalf("Rotate %d: %v", i, err)
		}
	}
	if got := len(ca.Status().Roots); got != maxPreviousRoots+1 {
		t.Fatalf("Status.Roots = %d, want %d", got, maxPreviousRoots+1)
	}
	before := ca.Status().Fingerprint
	_, err := ca.Rotate(context.Background())
	if !errors.Is(err, ErrTooManyRoots) {
		t.Fatalf("Rotate error = %v, want ErrTooManyRoots", err)
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("refused rotation changed the root to %s, want %s", got, before)
	}
}

func TestRotateCanceledContext(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	before := ca.Status().Fingerprint
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ca.Rotate(ctx); err == nil {
		t.Fatal("expected a canceled-context error")
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("current root changed to %s, want %s", got, before)
	}
	if roots := parseTrustBundle(t, ca); len(roots) != 1 {
		t.Fatalf("trust bundle has %d roots, want 1", len(roots))
	}
}

func serialIn(crl *x509.RevocationList, serial string) int {
	want, ok := new(big.Int).SetString(serial, 16)
	if !ok {
		return 0
	}
	count := 0
	for _, e := range crl.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(want) == 0 {
			count++
		}
	}
	return count
}

func TestRevocationListsPerRoot(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	oldLeaf := issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
	oldRoot := rootCertificate(t, ca)
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	newRoot := rootCertificate(t, ca)
	newLeaf := issue(t, ca, Request{DNSNames: []string{"new.example.com"}, TTL: 24 * time.Hour})
	for _, r := range []struct{ serial, reason string }{
		{oldLeaf.Serial, "keycompromise"},
		{newLeaf.Serial, "rotated"},
	} {
		if err := ca.Revoke(context.Background(), r.serial, r.reason); err != nil {
			t.Fatalf("Revoke(%s): %v", r.serial, err)
		}
	}

	lists, err := ca.RevocationLists(testNow)
	if err != nil {
		t.Fatalf("RevocationLists: %v", err)
	}
	if len(lists) != 2 {
		t.Fatalf("RevocationLists returned %d lists, want 2", len(lists))
	}
	if err := lists[0].CheckSignatureFrom(newRoot); err != nil {
		t.Fatalf("current CRL does not verify against the new root: %v", err)
	}
	if err := lists[1].CheckSignatureFrom(oldRoot); err != nil {
		t.Fatalf("previous CRL does not verify against the old root: %v", err)
	}
	if got := serialIn(lists[0], newLeaf.Serial); got != 1 {
		t.Fatalf("new-root CRL has %d entries for the new serial, want 1", got)
	}
	if got := serialIn(lists[0], oldLeaf.Serial); got != 0 {
		t.Fatalf("new-root CRL has %d entries for the old serial, want 0", got)
	}
	if got := serialIn(lists[1], oldLeaf.Serial); got != 1 {
		t.Fatalf("old-root CRL has %d entries for the old serial, want 1", got)
	}
	if got := serialIn(lists[1], newLeaf.Serial); got != 0 {
		t.Fatalf("old-root CRL has %d entries for the new serial, want 0", got)
	}
	if got := lists[1].RevokedCertificateEntries[0].ReasonCode; got != 1 {
		t.Fatalf("old-root CRL reason = %d, want keyCompromise (1)", got)
	}
	if got := lists[0].RevokedCertificateEntries[0].ReasonCode; got != 4 {
		t.Fatalf("new-root CRL reason = %d, want superseded (4)", got)
	}

	// The old serial appears in exactly one returned list.
	appearances := 0
	for _, crl := range lists {
		appearances += serialIn(crl, oldLeaf.Serial)
	}
	if appearances != 1 {
		t.Fatalf("old serial appears %d times across the CRLs, want 1", appearances)
	}

	// RevocationList keeps serving the current root's list only.
	current, err := ca.RevocationList(testNow)
	if err != nil {
		t.Fatalf("RevocationList: %v", err)
	}
	if err := current.CheckSignatureFrom(newRoot); err != nil {
		t.Fatalf("RevocationList does not verify against the new root: %v", err)
	}
	if got := serialIn(current, oldLeaf.Serial); got != 0 {
		t.Fatalf("current CRL has %d entries for the old serial, want 0", got)
	}

	// The PEM concatenation matches the trust bundle order.
	pemBytes, err := ca.RevocationListPEM(testNow)
	if err != nil {
		t.Fatalf("RevocationListPEM: %v", err)
	}
	bundle := parseTrustBundle(t, ca)
	blocks := 0
	for rest := pemBytes; len(rest) > 0; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "X509 CRL" {
			t.Fatalf("PEM block type = %q, want X509 CRL", block.Type)
		}
		crl, err := x509.ParseRevocationList(block.Bytes)
		if err != nil {
			t.Fatalf("parse CRL: %v", err)
		}
		if blocks >= len(bundle) {
			t.Fatalf("more CRLs than roots")
		}
		if err := crl.CheckSignatureFrom(bundle[blocks]); err != nil {
			t.Fatalf("CRL %d does not verify against bundle root %d: %v", blocks, blocks, err)
		}
		blocks++
	}
	if blocks != len(bundle) {
		t.Fatalf("PEM has %d CRLs, trust bundle has %d roots", blocks, len(bundle))
	}
}

func TestPreviousRootDuplicateOfCurrentIsDropped(t *testing.T) {
	ca, dir := rotatedCA(t)
	prev := ca.Status().Roots[1]
	certPath, keyPath := ca.previousRootPaths(prev.Fingerprint)
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("read previous certificate: %v", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read previous key: %v", err)
	}
	// Restore a backup where the previous root is current again.
	writeTestFile(t, filepath.Join(dir, certFile), certPEM, 0o644)
	writeTestFile(t, filepath.Join(dir, keyFile), keyPEM, 0o600)

	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.Status().Fingerprint; got != prev.Fingerprint {
		t.Fatalf("current root = %s, want restored %s", got, prev.Fingerprint)
	}
	if roots := reopened.Status().Roots; len(roots) != 1 {
		t.Fatalf("Status.Roots = %+v, want only the restored root", roots)
	}
	if idx := readRootIndex(t, dir); len(idx.Roots) != 0 {
		t.Fatalf("index = %+v, want the duplicate dropped", idx.Roots)
	}
	if _, err := os.Stat(certPath); !os.IsNotExist(err) {
		t.Fatalf("duplicate certificate file still exists (err=%v)", err)
	}
}

func TestRevocationListsFallBackForUnknownSerial(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	ca.mu.Lock()
	ca.state.Revoked["AB"] = storedRevoked{Reason: "rotated", RevokedAt: testNow, NotAfter: testNow.Add(time.Hour)}
	ca.mu.Unlock()
	lists, err := ca.RevocationLists(testNow)
	if err != nil {
		t.Fatalf("RevocationLists: %v", err)
	}
	if len(lists) != 1 {
		t.Fatalf("lists = %d, want 1", len(lists))
	}
	if got := serialIn(lists[0], "AB"); got != 1 {
		t.Fatalf("current CRL has %d entries for the unknown-root serial, want 1", got)
	}
}

func TestTrustBundleKeepsCurrentFirstAfterIssue(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"a.example.com"}, IPAddresses: []net.IP{net.ParseIP("10.0.0.1")}})
	roots := parseTrustBundle(t, ca)
	if len(roots) != 1 {
		t.Fatalf("roots = %d, want 1", len(roots))
	}
	if status := ca.Status(); status.Roots[0].Certificates != 1 {
		t.Fatalf("current root Certificates = %d, want 1", status.Roots[0].Certificates)
	}
}

func TestFingerprintNilCertificate(t *testing.T) {
	if got := fingerprint(nil); got != "" {
		t.Fatalf("fingerprint(nil) = %q, want empty", got)
	}
}

func TestRotateOrdersPreviousRootsByRotationTime(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	original := rootCertificate(t, ca)
	issue(t, ca, Request{DNSNames: []string{"first.example.com"}, TTL: 48 * time.Hour})
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("first Rotate: %v", err)
	}
	first := rootCertificate(t, ca)
	ca.opts.Now = func() time.Time { return testNow.Add(time.Hour) }
	issue(t, ca, Request{DNSNames: []string{"second.example.com"}, TTL: 48 * time.Hour})
	if _, err := ca.Rotate(context.Background()); err != nil {
		t.Fatalf("second Rotate: %v", err)
	}
	status := ca.Status()
	if len(status.Roots) != 3 {
		t.Fatalf("Status.Roots = %d, want 3", len(status.Roots))
	}
	if !status.Roots[1].RotatedAt.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("Roots[1].RotatedAt = %s, want the later rotation", status.Roots[1].RotatedAt)
	}
	if !status.Roots[2].RotatedAt.Equal(testNow) {
		t.Fatalf("Roots[2].RotatedAt = %s, want the earlier rotation", status.Roots[2].RotatedAt)
	}
	if status.Roots[1].Fingerprint != fingerprint(first) {
		t.Fatalf("Roots[1] = %s, want the first retired root %s", status.Roots[1].Fingerprint, fingerprint(first))
	}
	if status.Roots[2].Fingerprint != fingerprint(original) {
		t.Fatalf("Roots[2] = %s, want the original root %s", status.Roots[2].Fingerprint, fingerprint(original))
	}
}

func TestRotateMigrationSaveFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"legacy.example.com"}, TTL: 24 * time.Hour})
	before := ca.Status().Fingerprint
	ca.mu.Lock()
	ca.state.Issued[0].RootFingerprint = ""
	ca.mu.Unlock()

	statePath := filepath.Join(dir, stateFile)
	saved, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	if _, err := ca.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate succeeded despite a failed migration save")
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("current root changed to %s, want %s", got, before)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state dir: %v", err)
	}
	writeTestFile(t, statePath, saved, 0o600)
}

func TestWriteRootIndexDirectoryFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	rootsPath := filepath.Join(dir, rootsDirName)
	if err := os.WriteFile(rootsPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write roots path: %v", err)
	}
	ca.mu.Lock()
	err := ca.writeRootIndexLocked(nil)
	ca.mu.Unlock()
	if err == nil {
		t.Fatal("writeRootIndexLocked succeeded with a file at the roots path")
	}
}

func TestRotatePreviousRootsDirectoryFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"old.example.com"}, TTL: 24 * time.Hour})
	before := ca.Status().Fingerprint
	rootsPath := filepath.Join(dir, rootsDirName)
	if err := os.WriteFile(rootsPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write roots path: %v", err)
	}
	if _, err := ca.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate succeeded with a file at the roots path")
	}
	if got := ca.Status().Fingerprint; got != before {
		t.Fatalf("current root changed to %s, want %s", got, before)
	}
	if err := os.Remove(rootsPath); err != nil {
		t.Fatalf("remove roots path: %v", err)
	}
}

func TestLoadPreviousRootsStaleEntryWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	ca, dir := rotatedCA(t)
	prev := ca.Status().Roots[1]
	certPath, keyPath := ca.previousRootPaths(prev.Fingerprint)
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("read previous certificate: %v", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read previous key: %v", err)
	}
	// Make the previous root current again, then make the stale index entry
	// impossible to rewrite.
	writeTestFile(t, filepath.Join(dir, certFile), certPEM, 0o644)
	writeTestFile(t, filepath.Join(dir, keyFile), keyPEM, 0o600)
	rootsPath := filepath.Join(dir, rootsDirName)
	if err := os.Chmod(rootsPath, 0o500); err != nil {
		t.Fatalf("chmod roots: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(rootsPath, 0o700) })
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("Open succeeded although the stale index could not be rewritten")
	}
}

func TestOpenRejectsMismatchedRootKey(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	_ = ca
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(otherKey)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	writeTestFile(t, filepath.Join(dir, keyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("Open accepted a key that does not match the root certificate")
	} else if !strings.Contains(err.Error(), "do not match") {
		t.Fatalf("error %q does not explain the mismatch", err)
	}
}

func TestOpenMigrationSaveFailure(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issue(t, ca, Request{DNSNames: []string{"legacy.example.com"}, TTL: 24 * time.Hour})
	stripRootFingerprints(t, dir)
	statePath := filepath.Join(dir, stateFile)
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("Open succeeded although the migrated attribution could not be saved")
	}
}
