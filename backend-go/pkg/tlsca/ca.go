// Package tlsca implements the Internal TLS CA. It issues, tracks and revokes
// short-lived server certificates for homelab services and exposes them over
// HTTP through API.
package tlsca

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	certFile  = "ca.crt"
	keyFile   = "ca.key"
	stateFile = "tlsca-state.json"

	rootValidity = 10 * 365 * 24 * time.Hour
	maxStored    = 1000
	maxSANs      = 20
	minTTL       = time.Hour
)

// ErrUnknownSerial reports a serial that this CA never issued.
var ErrUnknownSerial = errors.New("tlsca: unknown serial")

// Request describes a server certificate to mint.
type Request struct {
	CommonName  string
	DNSNames    []string
	IPAddresses []net.IP
	TTL         time.Duration
}

// Issued is a signed certificate plus its private key.
type Issued struct {
	Serial         string
	CertificatePEM []byte
	PrivateKeyPEM  []byte
	NotAfter       time.Time
	Certificate    *x509.Certificate
}

// Options tunes the CA. Zero values select the documented defaults.
type Options struct {
	DefaultTTL     time.Duration    // 90 days when zero
	MaxTTL         time.Duration    // 1 year when zero
	RotationWindow time.Duration    // 30 days when zero
	Now            func() time.Time // nil uses time.Now
}

// Status summarizes the root and the stored certificates.
type Status struct {
	CommonName   string    `json:"commonName"`
	SerialNumber string    `json:"serialNumber"`
	NotBefore    time.Time `json:"notBefore"`
	NotAfter     time.Time `json:"notAfter"`
	Fingerprint  string    `json:"fingerprint"`
	IssuedCount  int       `json:"issuedCount"`
	RevokedCount int       `json:"revokedCount"`
	// NeedsRotation is kept for the operator UI; RotationDue is the same
	// value under the name used by the rotation API.
	NeedsRotation bool       `json:"needsRotation"`
	RotationDue   bool       `json:"rotationDue"`
	Roots         []RootInfo `json:"roots"`
}

// CertificateInfo is the stored metadata of one issued certificate. The
// private key is never stored, so it cannot appear here.
type CertificateInfo struct {
	Serial          string    `json:"serial"`
	CommonName      string    `json:"commonName"`
	DNSNames        []string  `json:"dnsNames"`
	IPAddresses     []string  `json:"ipAddresses"`
	NotAfter        time.Time `json:"notAfter"`
	IssuedAt        time.Time `json:"issuedAt"`
	Revoked         bool      `json:"revoked"`
	RevokedReason   string    `json:"revokedReason,omitempty"`
	RootFingerprint string    `json:"rootFingerprint,omitempty"`
}

type storedCert struct {
	Serial          string    `json:"serial"`
	CommonName      string    `json:"commonName"`
	DNSNames        []string  `json:"dnsNames"`
	IPAddresses     []string  `json:"ipAddresses"`
	NotAfter        time.Time `json:"notAfter"`
	IssuedAt        time.Time `json:"issuedAt"`
	RootFingerprint string    `json:"rootFingerprint,omitempty"`
}

type storedRevoked struct {
	Reason    string    `json:"reason"`
	RevokedAt time.Time `json:"revokedAt"`
	NotAfter  time.Time `json:"notAfter"`
}

type caState struct {
	Issued  []storedCert             `json:"issued"`
	Revoked map[string]storedRevoked `json:"revoked"`
}

// CA is a file-backed Internal TLS CA. Its root key lives beside the root
// certificate with mode 0600 and every state access is serialized by mu.
type CA struct {
	dir       string
	cert      *x509.Certificate
	key       *ecdsa.PrivateKey
	certPEM   []byte
	statePath string
	opts      Options
	mu        sync.Mutex
	state     caState
	prevRoots []previousRoot
}

// Open loads the CA in dir, generating the root on first use, and restores the
// issued/revoked state and the trusted previous roots. A corrupt state file or
// previous-roots index fails instead of forgetting revocations or trust.
func Open(dir string, opts Options) (*CA, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("tlsca: CA directory is required")
	}
	opts = opts.withDefaults()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("tlsca: create CA directory %s: %w", dir, err)
	}
	c := &CA{dir: dir, statePath: filepath.Join(dir, stateFile), opts: opts, state: caState{Revoked: map[string]storedRevoked{}}}
	if err := c.loadOrCreate(); err != nil {
		return nil, err
	}
	if err := c.loadPreviousRoots(); err != nil {
		return nil, err
	}
	migrated, err := c.loadState()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Legacy certificates are attributed to the current root and persisted
	// before any rotation can run.
	if migrated {
		if err := c.saveLocked(); err != nil {
			return nil, err
		}
	}
	c.pruneLocked(opts.Now())
	return c, nil
}

func (o Options) withDefaults() Options {
	if o.DefaultTTL <= 0 {
		o.DefaultTTL = 90 * 24 * time.Hour
	}
	if o.MaxTTL <= 0 {
		o.MaxTTL = 365 * 24 * time.Hour
	}
	if o.RotationWindow <= 0 {
		o.RotationWindow = 30 * 24 * time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// loadOrCreate reuses an existing root and refuses partial or unsafe material.
func (c *CA) loadOrCreate() error {
	certPath, keyPath := filepath.Join(c.dir, certFile), filepath.Join(c.dir, keyFile)
	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)
	if certErr != nil && !os.IsNotExist(certErr) {
		return fmt.Errorf("tlsca: read %s: %w", certPath, certErr)
	}
	if keyErr != nil && !os.IsNotExist(keyErr) {
		return fmt.Errorf("tlsca: read %s: %w", keyPath, keyErr)
	}
	certOK, keyOK := certErr == nil, keyErr == nil
	if certOK != keyOK {
		return fmt.Errorf("tlsca: CA material is incomplete in %s: %s present=%v, %s present=%v (refusing to silently regenerate)", c.dir, certFile, certOK, keyFile, keyOK)
	}
	if certOK {
		info, err := os.Stat(keyPath)
		if err != nil {
			return fmt.Errorf("tlsca: stat %s: %w", keyPath, err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			return fmt.Errorf("tlsca: %s is readable by group/other (mode %04o); run chmod 600 %s", keyPath, perm, keyPath)
		}
		block, _ := pem.Decode(certPEM)
		if block == nil || block.Type != "CERTIFICATE" {
			return fmt.Errorf("tlsca: %s is not a PEM certificate", certPath)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("tlsca: parse %s: %w", certPath, err)
		}
		if !cert.IsCA {
			return fmt.Errorf("tlsca: %s is not a CA certificate", certPath)
		}
		keyBlock, _ := pem.Decode(keyPEM)
		if keyBlock == nil {
			return fmt.Errorf("tlsca: %s is not a PEM private key", keyPath)
		}
		parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
		if err != nil {
			return fmt.Errorf("tlsca: parse %s: %w", keyPath, err)
		}
		key, ok := parsed.(*ecdsa.PrivateKey)
		if !ok {
			return fmt.Errorf("tlsca: %s is not an ECDSA private key", keyPath)
		}
		pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
		if !ok || !pub.Equal(&key.PublicKey) {
			return fmt.Errorf("tlsca: %s and %s do not match (refusing to sign with the wrong key)", certPath, keyPath)
		}
		c.cert, c.key, c.certPEM = cert, key, certPEM
		return nil
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("tlsca: generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return err
	}
	now := c.opts.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Air Traffic Control Internal CA", Organization: []string{"Air Traffic Control"}},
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
		return fmt.Errorf("tlsca: create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return fmt.Errorf("tlsca: parse generated CA certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("tlsca: marshal CA key: %w", err)
	}
	c.certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := writeFileAtomic(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(certPath, c.certPEM, 0o644); err != nil {
		return err
	}
	c.cert, c.key = cert, key
	return nil
}

// loadState decodes the state file strictly: unknown fields, malformed JSON
// and trailing data are all errors so revocations are never silently lost. It
// reports whether legacy certificates were attributed to the current root.
func (c *CA) loadState() (bool, error) {
	data, err := os.ReadFile(c.statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("tlsca: read state %s: %w", c.statePath, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var st caState
	if err := dec.Decode(&st); err != nil {
		return false, fmt.Errorf("tlsca: parse state %s: %w", c.statePath, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return false, fmt.Errorf("tlsca: parse state %s: trailing data", c.statePath)
	}
	if st.Revoked == nil {
		st.Revoked = map[string]storedRevoked{}
	}
	c.state = st
	return c.migrateLocked(), nil
}

// migrateLocked attributes stored certificates that predate per-certificate
// root attribution to the current root. Callers run it before generating a new
// root, so a legacy entry is never attributed to a newer root.
func (c *CA) migrateLocked() bool {
	current := fingerprint(c.cert)
	if current == "" {
		return false
	}
	changed := false
	for i := range c.state.Issued {
		if c.state.Issued[i].RootFingerprint == "" {
			c.state.Issued[i].RootFingerprint = current
			changed = true
		}
	}
	return changed
}

// saveLocked prunes expired entries and atomically rewrites the state file.
func (c *CA) saveLocked() error {
	c.pruneLocked(c.opts.Now())
	return c.saveStateLocked()
}

// saveStateLocked atomically rewrites the state file without pruning.
func (c *CA) saveStateLocked() error {
	data, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil {
		return fmt.Errorf("tlsca: marshal state: %w", err)
	}
	return writeFileAtomic(c.statePath, data, 0o600)
}

// pruneLocked drops entries that expired at now. It never drops a live record.
func (c *CA) pruneLocked(now time.Time) {
	kept := c.state.Issued[:0]
	for _, e := range c.state.Issued {
		if e.NotAfter.After(now) {
			kept = append(kept, e)
		}
	}
	c.state.Issued = kept
	for serial, r := range c.state.Revoked {
		if !r.NotAfter.After(now) {
			delete(c.state.Revoked, serial)
		}
	}
	c.prunePreviousRootsLocked(now)
}

// Issue mints a server certificate from the current root. The serial is
// persisted before the key is returned, so a state save failure yields no
// usable certificate.
func (c *CA) Issue(ctx context.Context, req Request) (Issued, error) {
	if err := ctx.Err(); err != nil {
		return Issued{}, err
	}
	dnsNames, ips, cn, err := normalizeRequest(req)
	if err != nil {
		return Issued{}, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Issued{}, fmt.Errorf("tlsca: generate certificate key: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return Issued{}, fmt.Errorf("tlsca: marshal certificate key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return Issued{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.opts.Now()
	if !c.cert.NotAfter.After(now) {
		return Issued{}, fmt.Errorf("tlsca: CA certificate expired at %s", c.cert.NotAfter.Format(time.RFC3339))
	}
	ttl := req.TTL
	if ttl <= 0 {
		ttl = c.opts.DefaultTTL
	}
	if ttl < minTTL {
		ttl = minTTL
	}
	if ttl > c.opts.MaxTTL {
		ttl = c.opts.MaxTTL
	}
	notAfter := now.Add(ttl)
	if notAfter.After(c.cert.NotAfter) {
		notAfter = c.cert.NotAfter
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, &leafKey.PublicKey, c.key)
	if err != nil {
		return Issued{}, fmt.Errorf("tlsca: sign certificate for %s: %w", cn, err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return Issued{}, fmt.Errorf("tlsca: parse issued certificate: %w", err)
	}

	entry := storedCert{Serial: SerialString(cert), CommonName: cn, DNSNames: dnsNames, IPAddresses: ipStrings(ips), NotAfter: cert.NotAfter, IssuedAt: now, RootFingerprint: fingerprint(c.cert)}
	c.pruneLocked(now)
	if len(c.state.Issued) >= maxStored {
		return Issued{}, fmt.Errorf("tlsca: certificate store is full: %d live certificates (max %d); revoke or wait for expiry", len(c.state.Issued), maxStored)
	}
	c.state.Issued = append(c.state.Issued, entry)
	if err := c.saveLocked(); err != nil {
		c.state.Issued = c.state.Issued[:len(c.state.Issued)-1]
		return Issued{}, err
	}
	return Issued{
		Serial:         entry.Serial,
		CertificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		PrivateKeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		NotAfter:       cert.NotAfter,
		Certificate:    cert,
	}, nil
}

// normalizeRequest validates the SANs and resolves the common name.
func normalizeRequest(req Request) ([]string, []net.IP, string, error) {
	var dnsNames []string
	seenDNS := map[string]bool{}
	for _, name := range req.DNSNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !validDNSName(name) {
			return nil, nil, "", fmt.Errorf("tlsca: issue: invalid DNS name %q", name)
		}
		if !seenDNS[name] {
			seenDNS[name] = true
			dnsNames = append(dnsNames, name)
		}
	}
	var ips []net.IP
	seenIP := map[string]bool{}
	for _, ip := range req.IPAddresses {
		if ip == nil || net.ParseIP(ip.String()) == nil {
			return nil, nil, "", errors.New("tlsca: issue: invalid IP address")
		}
		if ip.IsUnspecified() {
			return nil, nil, "", fmt.Errorf("tlsca: issue: IP address %s is unspecified", ip)
		}
		if ip.IsMulticast() {
			return nil, nil, "", fmt.Errorf("tlsca: issue: IP address %s is multicast", ip)
		}
		if !seenIP[ip.String()] {
			seenIP[ip.String()] = true
			ips = append(ips, ip)
		}
	}
	total := len(dnsNames) + len(ips)
	if total == 0 {
		return nil, nil, "", errors.New("tlsca: issue: at least one DNS name or IP address is required")
	}
	if total > maxSANs {
		return nil, nil, "", fmt.Errorf("tlsca: issue: at most %d SANs are allowed, got %d", maxSANs, total)
	}
	cn := strings.TrimSpace(req.CommonName)
	if cn == "" {
		if len(dnsNames) > 0 {
			cn = dnsNames[0]
		} else {
			cn = ips[0].String()
		}
	}
	return dnsNames, ips, cn, nil
}

// validDNSName accepts lowercase hostname labels and one leading wildcard
// label.
func validDNSName(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	if strings.HasPrefix(name, "*.") {
		name = name[2:]
	}
	if name == "" {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

// Revoke marks an issued serial revoked. Revoking it again is a no-op.
func (c *CA) Revoke(ctx context.Context, serial, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	serial = strings.ToUpper(strings.TrimSpace(serial))
	if serial == "" {
		return errors.New("tlsca: revoke: serial is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.state.Revoked[serial]; ok {
		return nil
	}
	for _, e := range c.state.Issued {
		if e.Serial != serial {
			continue
		}
		c.state.Revoked[serial] = storedRevoked{Reason: strings.TrimSpace(reason), RevokedAt: c.opts.Now(), NotAfter: e.NotAfter}
		return c.saveLocked()
	}
	return fmt.Errorf("%w: %s", ErrUnknownSerial, serial)
}

// Status summarizes the root and the live state.
func (c *CA) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.opts.Now()
	due := !c.cert.NotAfter.After(now.Add(c.opts.RotationWindow))
	return Status{
		CommonName:    c.cert.Subject.CommonName,
		SerialNumber:  SerialString(c.cert),
		NotBefore:     c.cert.NotBefore,
		NotAfter:      c.cert.NotAfter,
		Fingerprint:   fingerprint(c.cert),
		IssuedCount:   len(c.state.Issued),
		RevokedCount:  len(c.state.Revoked),
		NeedsRotation: due,
		RotationDue:   due,
		Roots:         c.rootInfosLocked(now),
	}
}

// List returns the stored certificates sorted by expiry and then serial.
func (c *CA) List() []CertificateInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CertificateInfo, 0, len(c.state.Issued))
	for _, e := range c.state.Issued {
		info := CertificateInfo{
			Serial:          e.Serial,
			CommonName:      e.CommonName,
			DNSNames:        append([]string{}, e.DNSNames...),
			IPAddresses:     append([]string{}, e.IPAddresses...),
			NotAfter:        e.NotAfter,
			IssuedAt:        e.IssuedAt,
			RootFingerprint: e.RootFingerprint,
		}
		if r, ok := c.state.Revoked[e.Serial]; ok {
			info.Revoked = true
			info.RevokedReason = r.Reason
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NotAfter.Equal(out[j].NotAfter) {
			return out[i].Serial < out[j].Serial
		}
		return out[i].NotAfter.Before(out[j].NotAfter)
	})
	return out
}

// TrustBundlePEM returns the current root followed by every still-trusted
// previous root, each as PEM. Consumers must trust all of them until the last
// certificate of a previous root expires.
func (c *CA) TrustBundlePEM() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var buf bytes.Buffer
	buf.Write(c.certPEM)
	for _, r := range c.trustedPreviousLocked(c.opts.Now()) {
		buf.Write(r.certPEM)
	}
	return buf.Bytes()
}

// RevocationList builds and signs the current root's CRL at now. It keeps the
// single-root behavior of the original implementation; use RevocationLists to
// serve every trusted root.
func (c *CA) RevocationList(now time.Time) (*x509.RevocationList, error) {
	lists, err := c.RevocationLists(now)
	if err != nil {
		return nil, err
	}
	if len(lists) == 0 {
		return nil, errors.New("tlsca: no root to sign a revocation list")
	}
	return lists[0], nil
}

// RevocationLists builds one signed CRL per trusted root, current first. Each
// list carries exactly the unexpired revoked serials that its root signed.
// Expired certificates are omitted because they can no longer be accepted; a
// serial that does not parse is a corrupt state file and fails the build rather
// than silently dropping a revocation.
func (c *CA) RevocationLists(now time.Time) ([]*x509.RevocationList, error) {
	now = now.UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	grouped, err := c.revocationEntriesLocked(now)
	if err != nil {
		return nil, err
	}
	type rootSigner struct {
		cert *x509.Certificate
		key  *ecdsa.PrivateKey
	}
	signers := []rootSigner{{cert: c.cert, key: c.key}}
	for _, r := range c.trustedPreviousLocked(now) {
		if r.key != nil {
			signers = append(signers, rootSigner{cert: r.cert, key: r.key})
		}
	}
	lists := make([]*x509.RevocationList, 0, len(signers))
	for _, s := range signers {
		crl, err := signRevocationList(s.cert, s.key, grouped[fingerprint(s.cert)], now)
		if err != nil {
			return nil, err
		}
		lists = append(lists, crl)
	}
	return lists, nil
}

// revocationEntriesLocked groups the live revoked serials by the fingerprint
// of the root that signed their certificate. A revocation without a matching
// issued record falls back to the current root.
func (c *CA) revocationEntriesLocked(now time.Time) (map[string][]x509.RevocationListEntry, error) {
	bySerial := make(map[string]string, len(c.state.Issued))
	for _, e := range c.state.Issued {
		bySerial[e.Serial] = e.RootFingerprint
	}
	current := fingerprint(c.cert)
	grouped := make(map[string][]x509.RevocationListEntry)
	for serial, r := range c.state.Revoked {
		if !r.NotAfter.After(now) {
			continue
		}
		number, ok := new(big.Int).SetString(serial, 16)
		if !ok {
			return nil, fmt.Errorf("tlsca: corrupt state: revoked serial %q is not hexadecimal", serial)
		}
		fp := bySerial[serial]
		if fp == "" {
			fp = current
		}
		grouped[fp] = append(grouped[fp], x509.RevocationListEntry{
			SerialNumber:   number,
			RevocationTime: r.RevokedAt,
			ReasonCode:     crlReasonCode(r.Reason),
		})
	}
	for fp := range grouped {
		entries := grouped[fp]
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].SerialNumber.Cmp(entries[j].SerialNumber) < 0
		})
	}
	return grouped, nil
}

// signRevocationList signs one CRL with the given root.
func signRevocationList(root *x509.Certificate, key *ecdsa.PrivateKey, entries []x509.RevocationListEntry, now time.Time) (*x509.RevocationList, error) {
	thisUpdate := now.Add(-5 * time.Minute)
	tmpl := &x509.RevocationList{
		Number:                    big.NewInt(now.Unix()),
		ThisUpdate:                thisUpdate,
		NextUpdate:                thisUpdate.Add(7 * 24 * time.Hour),
		RevokedCertificateEntries: entries,
	}
	der, err := x509.CreateRevocationList(rand.Reader, tmpl, root, key)
	if err != nil {
		return nil, fmt.Errorf("tlsca: sign revocation list: %w", err)
	}
	// Parse what was just signed so a broken CRL is never served.
	crl, err := x509.ParseRevocationList(der)
	if err != nil {
		return nil, fmt.Errorf("tlsca: parse revocation list: %w", err)
	}
	return crl, nil
}

// RevocationListPEM returns every per-root CRL as PEM, concatenated in the
// trust bundle order so a client can match each block to its root.
func (c *CA) RevocationListPEM(now time.Time) ([]byte, error) {
	lists, err := c.RevocationLists(now)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, crl := range lists {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: crl.Raw})...)
	}
	return out, nil
}

// crlReasonCode maps the stored free-text reason to an RFC 5280 CRLReason.
func crlReasonCode(reason string) int {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "keycompromise":
		return 1 // keyCompromise: the certificate's private key was compromised.
	case "rotated", "superseded":
		return 4 // superseded: the certificate was replaced by a newer one.
	case "cessationofoperation":
		return 5 // cessationOfOperation: the service stopped using the certificate.
	default:
		return 0 // unspecified: no RFC 5280 reason applies.
	}
}

// SerialString normalizes a certificate serial for storage and comparison.
func SerialString(cert *x509.Certificate) string {
	if cert == nil || cert.SerialNumber == nil {
		return ""
	}
	return strings.ToUpper(cert.SerialNumber.Text(16))
}

func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func randomSerial() (*big.Int, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("tlsca: generate serial: %w", err)
	}
	buf[0] &= 0x7f
	if buf[0] == 0 {
		buf[0] = 1
	}
	return new(big.Int).SetBytes(buf), nil
}

// writeFileAtomic writes through a temporary file in the same directory and
// renames it, so a crash never leaves a partial key or state file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmpName, err := stageFile(path, data, mode)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmpName) }()
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("tlsca: rename %s to %s: %w", tmpName, path, err)
	}
	return nil
}
