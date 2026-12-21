package tlsca

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	rootsDirName     = "roots"
	rootIndexFile    = "index.json"
	maxPreviousRoots = 5
)

// ErrTooManyRoots reports that the cap on trusted previous roots is reached.
// Rotation is refused instead of silently dropping the trust of an older root.
var ErrTooManyRoots = errors.New("tlsca: too many trusted previous roots")

// RootInfo describes one root of the CA: the current signer or a previous
// root that is kept trusted until its last certificate expires.
type RootInfo struct {
	Fingerprint  string    `json:"fingerprint"`
	SerialNumber string    `json:"serialNumber"`
	CommonName   string    `json:"commonName"`
	NotBefore    time.Time `json:"notBefore"`
	NotAfter     time.Time `json:"notAfter"`
	RotatedAt    time.Time `json:"rotatedAt"`
	Current      bool      `json:"current"`
	Certificates int       `json:"certificates"`
}

// rootIndexEntry is one line of roots/index.json. It records enough to prune
// a previous root without parsing every certificate first.
type rootIndexEntry struct {
	Fingerprint  string    `json:"fingerprint"`
	SerialNumber string    `json:"serialNumber"`
	NotAfter     time.Time `json:"notAfter"`
	RotatedAt    time.Time `json:"rotatedAt"`
}

type rootIndex struct {
	Roots []rootIndexEntry `json:"roots"`
}

// previousRoot is a loaded retired root: its certificate and private key stay
// on disk because it must keep signing the CRL of the certificates it issued.
type previousRoot struct {
	entry   rootIndexEntry
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
}

// rotateRename is os.Rename in production. Tests replace it to inject a write
// failure between the two root file swaps.
var rotateRename = os.Rename

// fingerprint is the SHA-256 of a certificate's DER, lower-case hex.
func fingerprint(cert *x509.Certificate) string {
	if cert == nil {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func (c *CA) rootsDir() string { return filepath.Join(c.dir, rootsDirName) }

func (c *CA) previousRootPaths(fp string) (certPath, keyPath string) {
	dir := c.rootsDir()
	return filepath.Join(dir, fp+".crt"), filepath.Join(dir, fp+".key")
}

func indexEntries(roots []previousRoot) []rootIndexEntry {
	out := make([]rootIndexEntry, len(roots))
	for i, r := range roots {
		out[i] = r.entry
	}
	return out
}

// loadPreviousRoots restores every retired root listed in the index. The index
// is trusted material: a corrupt, incomplete or unreadable entry fails Open
// instead of silently forgetting a root that still has live certificates.
func (c *CA) loadPreviousRoots() error {
	indexPath := filepath.Join(c.rootsDir(), rootIndexFile)
	data, err := os.ReadFile(indexPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("tlsca: read previous roots index %s: %w", indexPath, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var idx rootIndex
	if err := dec.Decode(&idx); err != nil {
		return fmt.Errorf("tlsca: parse previous roots index %s: %w", indexPath, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("tlsca: parse previous roots index %s: trailing data", indexPath)
	}

	seen := make(map[string]bool, len(idx.Roots))
	roots := make([]previousRoot, 0, len(idx.Roots))
	for i, e := range idx.Roots {
		if e.Fingerprint == "" {
			return fmt.Errorf("tlsca: previous roots index %s: entry %d has an empty fingerprint", indexPath, i)
		}
		if seen[e.Fingerprint] {
			return fmt.Errorf("tlsca: previous roots index %s: duplicate fingerprint %s", indexPath, e.Fingerprint)
		}
		seen[e.Fingerprint] = true
		certPath, keyPath := c.previousRootPaths(e.Fingerprint)
		certPEM, err := os.ReadFile(certPath)
		if err != nil {
			return fmt.Errorf("tlsca: read previous root certificate %s: %w", certPath, err)
		}
		keyPEM, err := os.ReadFile(keyPath)
		if err != nil {
			return fmt.Errorf("tlsca: read previous root key %s: %w", keyPath, err)
		}
		info, err := os.Stat(keyPath)
		if err != nil {
			return fmt.Errorf("tlsca: stat previous root key %s: %w", keyPath, err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			return fmt.Errorf("tlsca: previous root key %s is readable by group/other (mode %04o); run chmod 600 %s", keyPath, perm, keyPath)
		}
		cert, key, err := parseRootMaterial(certPEM, keyPEM)
		if err != nil {
			return fmt.Errorf("tlsca: previous root %s: %w", e.Fingerprint, err)
		}
		if got := fingerprint(cert); got != e.Fingerprint {
			return fmt.Errorf("tlsca: previous root %s: certificate fingerprint is %s", e.Fingerprint, got)
		}
		if got := SerialString(cert); got != e.SerialNumber {
			return fmt.Errorf("tlsca: previous root %s: index serial %q, certificate serial %q", e.Fingerprint, e.SerialNumber, got)
		}
		if !cert.NotAfter.Equal(e.NotAfter) {
			return fmt.Errorf("tlsca: previous root %s: index notAfter %s, certificate notAfter %s", e.Fingerprint, e.NotAfter, cert.NotAfter)
		}
		roots = append(roots, previousRoot{entry: e, cert: cert, key: key, certPEM: certPEM})
	}

	// An entry that names the current root is a crash artifact of an
	// interrupted rotation (the index was written before the swap). The root
	// is still trusted as ca.crt, so the entry is dropped, not the trust.
	current := fingerprint(c.cert)
	kept := roots[:0]
	var stale []previousRoot
	for _, r := range roots {
		if r.entry.Fingerprint == current {
			stale = append(stale, r)
			continue
		}
		kept = append(kept, r)
	}
	c.prevRoots = kept
	if len(stale) > 0 {
		if err := c.writeRootIndexLocked(indexEntries(kept)); err != nil {
			return err
		}
		for _, r := range stale {
			certPath, keyPath := c.previousRootPaths(r.entry.Fingerprint)
			_ = os.Remove(certPath)
			_ = os.Remove(keyPath)
		}
	}
	return nil
}

// parseRootMaterial parses one retired root and refuses mismatched material.
func parseRootMaterial(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, nil, errors.New("certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, nil, errors.New("certificate is not a CA")
	}
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, nil, errors.New("key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("key is not ECDSA")
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, nil, errors.New("certificate and key do not match")
	}
	return cert, key, nil
}

// writeRootIndexLocked atomically rewrites roots/index.json.
func (c *CA) writeRootIndexLocked(entries []rootIndexEntry) error {
	dir := c.rootsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("tlsca: create previous roots directory %s: %w", dir, err)
	}
	if entries == nil {
		entries = []rootIndexEntry{}
	}
	data, err := json.MarshalIndent(rootIndex{Roots: entries}, "", "  ")
	if err != nil {
		return fmt.Errorf("tlsca: marshal previous roots index: %w", err)
	}
	return writeFileAtomic(filepath.Join(dir, rootIndexFile), data, 0o600)
}

// writePreviousRootFilesLocked stores the certificate and key of a retired
// root. Both files are 0600 inside the 0700 roots directory.
func (c *CA) writePreviousRootFilesLocked(fp string, certPEM, keyPEM []byte) error {
	dir := c.rootsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("tlsca: create previous roots directory %s: %w", dir, err)
	}
	certPath, keyPath := c.previousRootPaths(fp)
	if err := writeFileAtomic(certPath, certPEM, 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		_ = os.Remove(certPath)
		return err
	}
	return nil
}

// rootHasLiveCertificateLocked reports whether a stored certificate that has
// not expired was attributed to the root.
func (c *CA) rootHasLiveCertificateLocked(fp string, now time.Time) bool {
	for _, e := range c.state.Issued {
		if e.RootFingerprint == fp && e.NotAfter.After(now) {
			return true
		}
	}
	return false
}

// trustedPreviousLocked returns the previous roots that still have a live
// certificate, ordered rotatedAt descending then fingerprint ascending.
func (c *CA) trustedPreviousLocked(now time.Time) []previousRoot {
	out := make([]previousRoot, 0, len(c.prevRoots))
	for _, r := range c.prevRoots {
		if c.rootHasLiveCertificateLocked(r.entry.Fingerprint, now) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].entry.RotatedAt.Equal(out[j].entry.RotatedAt) {
			return out[i].entry.RotatedAt.After(out[j].entry.RotatedAt)
		}
		return out[i].entry.Fingerprint < out[j].entry.Fingerprint
	})
	return out
}

// prunePreviousRootsLocked drops previous roots whose last certificate has
// expired, with their key and index entry. A failure to persist the smaller
// index keeps the root trusted rather than losing it.
func (c *CA) prunePreviousRootsLocked(now time.Time) {
	if len(c.prevRoots) == 0 {
		return
	}
	kept := make([]previousRoot, 0, len(c.prevRoots))
	var dropped []previousRoot
	for _, r := range c.prevRoots {
		if c.rootHasLiveCertificateLocked(r.entry.Fingerprint, now) {
			kept = append(kept, r)
		} else {
			dropped = append(dropped, r)
		}
	}
	if len(dropped) == 0 {
		return
	}
	if err := c.writeRootIndexLocked(indexEntries(kept)); err != nil {
		return
	}
	for _, r := range dropped {
		certPath, keyPath := c.previousRootPaths(r.entry.Fingerprint)
		_ = os.Remove(certPath)
		_ = os.Remove(keyPath)
	}
	c.prevRoots = kept
}

// rootInfosLocked describes the current root and every still-trusted previous
// root, current first.
func (c *CA) rootInfosLocked(now time.Time) []RootInfo {
	counts := make(map[string]int, len(c.prevRoots)+1)
	for _, e := range c.state.Issued {
		counts[e.RootFingerprint]++
	}
	current := fingerprint(c.cert)
	out := []RootInfo{{
		Fingerprint:  current,
		SerialNumber: SerialString(c.cert),
		CommonName:   c.cert.Subject.CommonName,
		NotBefore:    c.cert.NotBefore,
		NotAfter:     c.cert.NotAfter,
		Current:      true,
		Certificates: counts[current],
	}}
	for _, r := range c.trustedPreviousLocked(now) {
		out = append(out, RootInfo{
			Fingerprint:  r.entry.Fingerprint,
			SerialNumber: r.entry.SerialNumber,
			CommonName:   r.cert.Subject.CommonName,
			NotBefore:    r.cert.NotBefore,
			NotAfter:     r.entry.NotAfter,
			RotatedAt:    r.entry.RotatedAt,
			Certificates: counts[r.entry.Fingerprint],
		})
	}
	return out
}

// Rotate replaces the root once, keeping the previous root trusted until its
// last certificate expires. The new root signs every later certificate; the
// previous root keeps its key only to sign the CRL of what it signed.
func (c *CA) Rotate(ctx context.Context) (RootInfo, error) {
	if err := ctx.Err(); err != nil {
		return RootInfo{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.opts.Now()
	if err := ctx.Err(); err != nil {
		return RootInfo{}, err
	}

	// 1. Attribute legacy certificates to the current root and persist that
	// before a new root exists, so a legacy serial is never attributed to a
	// newer root.
	if c.migrateLocked() {
		if err := c.saveLocked(); err != nil {
			return RootInfo{}, err
		}
	}
	c.pruneLocked(now)
	if len(c.prevRoots) >= maxPreviousRoots {
		return RootInfo{}, fmt.Errorf("%w: %d previous roots are still trusted (max %d); wait for their certificates to expire", ErrTooManyRoots, len(c.prevRoots), maxPreviousRoots)
	}

	oldCert, oldKey, oldCertPEM := c.cert, c.key, c.certPEM
	oldRoots := append([]previousRoot(nil), c.prevRoots...)
	oldIndex := indexEntries(oldRoots)
	oldKeyPEM, err := marshalRootKey(oldKey)
	if err != nil {
		return RootInfo{}, err
	}
	oldFingerprint := fingerprint(oldCert)
	oldEntry := rootIndexEntry{
		Fingerprint:  oldFingerprint,
		SerialNumber: SerialString(oldCert),
		NotAfter:     oldCert.NotAfter,
		RotatedAt:    now,
	}

	// 2. Generate the replacement root.
	newCert, newKey, newCertPEM, newKeyPEM, err := generateRoot(oldCert.Subject, now)
	if err != nil {
		return RootInfo{}, err
	}

	certPath, keyPath := filepath.Join(c.dir, certFile), filepath.Join(c.dir, keyFile)
	// 3. Stage the new material next to the live files and fsync it.
	tmpCert, err := stageFile(filepath.Join(c.dir, "."+certFile+".rotate"), newCertPEM, 0o644)
	if err != nil {
		return RootInfo{}, err
	}
	defer func() { _ = os.Remove(tmpCert) }()
	tmpKey, err := stageFile(filepath.Join(c.dir, "."+keyFile+".rotate"), newKeyPEM, 0o600)
	if err != nil {
		return RootInfo{}, err
	}
	defer func() { _ = os.Remove(tmpKey) }()

	prevCertPath, prevKeyPath := c.previousRootPaths(oldFingerprint)
	// rollback restores the previous root on disk and the index that matches
	// it. It is best effort: the in-memory CA always goes back to the old root.
	rollback := func() {
		c.cert, c.key, c.certPEM = oldCert, oldKey, oldCertPEM
		c.prevRoots = oldRoots
		_ = writeFileAtomic(keyPath, oldKeyPEM, 0o600)
		_ = writeFileAtomic(certPath, oldCertPEM, 0o644)
		if err := c.writeRootIndexLocked(oldIndex); err == nil {
			_ = os.Remove(prevCertPath)
			_ = os.Remove(prevKeyPath)
		}
	}

	if err := c.writePreviousRootFilesLocked(oldFingerprint, oldCertPEM, oldKeyPEM); err != nil {
		rollback()
		return RootInfo{}, err
	}
	entries := append(append([]rootIndexEntry(nil), oldIndex...), oldEntry)
	if err := c.writeRootIndexLocked(entries); err != nil {
		rollback()
		return RootInfo{}, err
	}
	if err := rotateRename(tmpKey, keyPath); err != nil {
		rollback()
		return RootInfo{}, err
	}
	if err := rotateRename(tmpCert, certPath); err != nil {
		rollback()
		return RootInfo{}, err
	}

	c.prevRoots = append(oldRoots, previousRoot{entry: oldEntry, cert: oldCert, key: oldKey, certPEM: oldCertPEM})
	c.cert, c.key, c.certPEM = newCert, newKey, newCertPEM
	// 4. Persist the state.
	if err := c.saveStateLocked(); err != nil {
		rollback()
		return RootInfo{}, err
	}
	// A previous root with no live certificate is not needed; this also keeps
	// the cap honest for the next rotation.
	c.pruneLocked(now)
	return c.rootInfosLocked(now)[0], nil
}

// generateRoot mints a self-signed ECDSA P-256 root with the given subject.
func generateRoot(subject pkix.Name, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, []byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("tlsca: generate root key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               subject,
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(rootValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("tlsca: create root certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("tlsca: parse generated root certificate: %w", err)
	}
	keyPEM, err := marshalRootKey(key)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), keyPEM, nil
}

// marshalRootKey encodes a root key as PKCS#8 PEM.
func marshalRootKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("tlsca: marshal root key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// stageFile writes data to a synced temporary file in path's directory and
// returns its name, ready to be renamed into place.
func stageFile(path string, data []byte, mode os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("tlsca: create temp file for %s: %w", path, err)
	}
	name := tmp.Name()
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail(fmt.Errorf("tlsca: chmod %s: %w", name, err))
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(fmt.Errorf("tlsca: write %s: %w", name, err))
	}
	if err := tmp.Sync(); err != nil {
		return fail(fmt.Errorf("tlsca: sync %s: %w", name, err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("tlsca: close %s: %w", name, err)
	}
	return name, nil
}
