// Package sshca implements the SSH certificate authority: it issues
// short-lived host and user certificates signed by one Ed25519 CA key and
// tracks their serials for listing and revocation. It is a library with no
// host access of its own; the HTTP surface lives in api.go.
package sshca

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	keyFile   = "ca"
	pubFile   = "ca.pub"
	stateFile = "sshca-state.json"

	maxStored     = 1000
	maxPrincipals = 50
	minTTL        = time.Hour
	certKeySuffix = "-cert-v01@openssh.com"
)

// ErrUnknownSerial reports a serial that this CA never issued.
var ErrUnknownSerial = errors.New("sshca: unknown serial")

// Request describes a certificate to mint, host or user.
type Request struct {
	PublicKey  ssh.PublicKey // the key to certify; required
	Principals []string      // hostnames/IPs for a host cert, SSH usernames for a user cert; 1..50
	KeyID      string        // optional; defaults to "atc-host:<first principal>" or "atc-user:<first principal>"
	TTL        time.Duration // optional; clamped to [1h, Options.MaxTTL]
}

// Issued is a signed certificate.
type Issued struct {
	Serial        string // decimal uint64, unique
	Certificate   *ssh.Certificate
	AuthorizedKey []byte // the *-cert.pub line
	NotAfter      time.Time
}

// CertificateInfo is the stored metadata of one issued certificate. The
// Revoked fields are filled from the revocation list, never persisted here.
type CertificateInfo struct {
	Serial               string    `json:"serial"`
	Principals           []string  `json:"principals"`
	KeyID                string    `json:"keyId"`
	PublicKeyFingerprint string    `json:"publicKeyFingerprint"`
	NotAfter             time.Time `json:"notAfter"`
	IssuedAt             time.Time `json:"issuedAt"`
	CertType             string    `json:"certType,omitempty"` // "user"; empty is a host certificate (legacy records)
	Revoked              bool      `json:"-"`
	RevokedReason        string    `json:"-"`
}

// Status summarizes the CA key and the stored state.
type Status struct {
	PublicKey    string // CA public key in authorized_keys format
	Fingerprint  string // SHA256 of the CA public key
	IssuedCount  int
	RevokedCount int
}

// Options tunes the CA. Zero values select the documented defaults.
type Options struct {
	DefaultTTL time.Duration    // 30 days when zero
	MaxTTL     time.Duration    // 90 days when zero
	Now        func() time.Time // nil uses time.Now
}

// CA is a file-backed SSH CA. Its Ed25519 key lives beside the public key in
// dir, and every state access is serialized by mu.
type CA struct {
	dir       string
	signer    ssh.Signer
	publicKey ssh.PublicKey
	statePath string
	opts      Options
	mu        sync.Mutex
	state     caState
}

func (o Options) withDefaults() Options {
	if o.DefaultTTL <= 0 {
		o.DefaultTTL = 30 * 24 * time.Hour
	}
	if o.MaxTTL <= 0 {
		o.MaxTTL = 90 * 24 * time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Open loads the CA in dir, generating the Ed25519 key pair on first use, and
// restores the issued/revoked state. A corrupt state file fails instead of
// forgetting revocations.
func Open(dir string, opts Options) (*CA, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("sshca: CA directory is required")
	}
	opts = opts.withDefaults()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sshca: create CA directory %s: %w", dir, err)
	}
	c := &CA{dir: dir, statePath: filepath.Join(dir, stateFile), opts: opts, state: caState{Revoked: map[string]revokedRecord{}}}
	if err := c.loadOrCreate(); err != nil {
		return nil, err
	}
	if err := c.loadState(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.pruneLocked(opts.Now())
	c.mu.Unlock()
	return c, nil
}

// loadOrCreate reuses an existing key pair and refuses partial, unsafe or
// mismatched material instead of silently regenerating over it.
func (c *CA) loadOrCreate() error {
	keyPath, pubPath := filepath.Join(c.dir, keyFile), filepath.Join(c.dir, pubFile)
	keyPEM, keyErr := os.ReadFile(keyPath)
	pubData, pubErr := os.ReadFile(pubPath)
	if (keyErr != nil && !os.IsNotExist(keyErr)) || (pubErr != nil && !os.IsNotExist(pubErr)) {
		return fmt.Errorf("sshca: read CA material in %s: key=%v public=%v", c.dir, keyErr, pubErr)
	}
	keyOK, pubOK := keyErr == nil, pubErr == nil
	if keyOK != pubOK {
		return fmt.Errorf("sshca: CA material is incomplete in %s: %s present=%v, %s present=%v (refusing to silently regenerate)", c.dir, keyFile, keyOK, pubFile, pubOK)
	}
	if !keyOK {
		return c.generate()
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		return fmt.Errorf("sshca: stat %s: %w", keyPath, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("sshca: %s is readable by group/other (mode %04o); run chmod 600 %s", keyPath, perm, keyPath)
	}
	signer, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return fmt.Errorf("sshca: parse %s: %w", keyPath, err)
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey(pubData)
	if err != nil {
		return fmt.Errorf("sshca: parse %s: %w", pubPath, err)
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return fmt.Errorf("sshca: %s holds more than one key", pubPath)
	}
	if !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) {
		return fmt.Errorf("sshca: %s does not match the private key in %s", pubPath, keyPath)
	}
	c.signer, c.publicKey = signer, pub
	return nil
}

// generate creates and persists a fresh Ed25519 CA key pair.
func (c *CA) generate() error {
	keyPath, pubPath := filepath.Join(c.dir, keyFile), filepath.Join(c.dir, pubFile)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("sshca: generate CA key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return fmt.Errorf("sshca: build CA signer: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "atc-ssh-ca")
	if err != nil {
		return fmt.Errorf("sshca: marshal CA key: %w", err)
	}
	if err := writeFileAtomic(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(pubPath, ssh.MarshalAuthorizedKey(signer.PublicKey()), 0o644); err != nil {
		return err
	}
	c.signer, c.publicKey = signer, signer.PublicKey()
	return nil
}

// certProfile describes one certificate profile. The host profile is the
// historic default, so its stored type marker stays empty and old state files
// stay valid.
type certProfile struct {
	label       string            // used in errors: "host" or "user"
	certType    uint32            // ssh.HostCert or ssh.UserCert
	keyIDPrefix string            // "atc-host" or "atc-user"
	storedType  string            // CertificateInfo.CertType; empty for host
	extensions  map[string]string // certificate extensions; nil for host
}

var (
	hostProfile = certProfile{label: "host", certType: ssh.HostCert, keyIDPrefix: "atc-host"}
	userProfile = certProfile{
		label:       "user",
		certType:    ssh.UserCert,
		keyIDPrefix: "atc-user",
		storedType:  "user",
		extensions: map[string]string{
			"permit-X11-forwarding":   "",
			"permit-agent-forwarding": "",
			"permit-port-forwarding":  "",
			"permit-pty":              "",
		},
	}
)

// IssueHost mints a host certificate for req.PublicKey. Its metadata is
// recorded before the certificate is returned, so a state write failure yields
// no usable certificate.
func (c *CA) IssueHost(ctx context.Context, req Request) (Issued, error) {
	return c.issue(ctx, req, hostProfile)
}

// IssueUser mints a user certificate for req.PublicKey: the principals are SSH
// usernames and the certificate carries the standard interactive-session
// extensions. It shares the CA key, serial space, state and revocation path
// with host certificates.
func (c *CA) IssueUser(ctx context.Context, req Request) (Issued, error) {
	return c.issue(ctx, req, userProfile)
}

// issue is the shared issuance path of both profiles.
func (c *CA) issue(ctx context.Context, req Request, profile certProfile) (Issued, error) {
	if err := ctx.Err(); err != nil {
		return Issued{}, err
	}
	if req.PublicKey == nil {
		return Issued{}, fmt.Errorf("sshca: issue %s: public key is required", profile.label)
	}
	if isCertificateKey(req.PublicKey) {
		return Issued{}, fmt.Errorf("sshca: issue %s: public key %q is already a certificate", profile.label, req.PublicKey.Type())
	}
	principals, err := normalizePrincipals(req.Principals, profile.label)
	if err != nil {
		return Issued{}, err
	}
	ttl := req.TTL
	if ttl <= 0 {
		ttl = c.opts.DefaultTTL
	}
	ttl = min(max(ttl, minTTL), c.opts.MaxTTL)
	now := c.opts.Now()
	notAfter := time.Unix(now.Add(ttl).Unix(), 0)
	keyID := strings.TrimSpace(req.KeyID)
	if keyID == "" {
		keyID = profile.keyIDPrefix + ":" + principals[0]
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	if len(c.state.Issued) >= maxStored {
		return Issued{}, fmt.Errorf("sshca: %s certificate store is full: %d live certificates (max %d); revoke or wait for expiry", profile.label, len(c.state.Issued), maxStored)
	}
	serial, err := c.nextSerialLocked()
	if err != nil {
		return Issued{}, err
	}
	cert := &ssh.Certificate{
		Key:             req.PublicKey,
		Serial:          serial,
		CertType:        profile.certType,
		KeyId:           keyID,
		ValidPrincipals: principals,
		ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
		ValidBefore:     uint64(notAfter.Unix()),
		Extensions:      maps.Clone(profile.extensions),
	}
	cert.Nonce = make([]byte, 16)
	if _, err := rand.Read(cert.Nonce); err != nil {
		return Issued{}, fmt.Errorf("sshca: generate nonce: %w", err)
	}
	// Sign directly instead of Certificate.SignCert, which always generates a
	// 32-byte nonce: this keeps the OpenSSH-sized 16-byte nonce.
	cert.SignatureKey = c.publicKey
	data := cert.Marshal()
	if len(data) < 4 {
		return Issued{}, fmt.Errorf("sshca: issue %s: short certificate payload", profile.label)
	}
	sig, err := c.signer.Sign(rand.Reader, data[:len(data)-4])
	if err != nil {
		return Issued{}, fmt.Errorf("sshca: sign %s certificate: %w", profile.label, err)
	}
	cert.Signature = sig
	entry := CertificateInfo{
		Serial:               strconv.FormatUint(serial, 10),
		Principals:           append([]string{}, principals...),
		KeyID:                keyID,
		PublicKeyFingerprint: ssh.FingerprintSHA256(req.PublicKey),
		NotAfter:             notAfter,
		IssuedAt:             now,
		CertType:             profile.storedType,
	}
	if err := ctx.Err(); err != nil {
		return Issued{}, err
	}
	c.state.Issued = append(c.state.Issued, entry)
	if err := c.saveLocked(); err != nil {
		c.state.Issued = c.state.Issued[:len(c.state.Issued)-1]
		return Issued{}, err
	}
	return Issued{Serial: entry.Serial, Certificate: cert, AuthorizedKey: ssh.MarshalAuthorizedKey(cert), NotAfter: notAfter}, nil
}

// nextSerialLocked returns a random non-zero uint64 that no issued or revoked
// record uses yet. The caller must hold mu.
func (c *CA) nextSerialLocked() (uint64, error) {
	for {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return 0, fmt.Errorf("sshca: generate serial: %w", err)
		}
		serial := binary.BigEndian.Uint64(buf[:])
		s := strconv.FormatUint(serial, 10)
		_, known := c.state.Revoked[s]
		for _, e := range c.state.Issued {
			known = known || e.Serial == s
		}
		if serial != 0 && !known {
			return serial, nil
		}
	}
}

// isCertificateKey reports whether key is already an OpenSSH certificate.
func isCertificateKey(key ssh.PublicKey) bool {
	_, isCert := key.(*ssh.Certificate)
	return isCert || strings.HasSuffix(key.Type(), certKeySuffix)
}

// normalizePrincipals trims, drops empty entries, de-duplicates and validates
// the principal list; label names the certificate profile in errors.
func normalizePrincipals(in []string, label string) ([]string, error) {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.Contains(p, ",") {
			return nil, fmt.Errorf("sshca: issue %s: principal %q contains a comma", label, p)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("sshca: issue %s: at least one principal is required", label)
	}
	if len(out) > maxPrincipals {
		return nil, fmt.Errorf("sshca: issue %s: at most %d principals are allowed, got %d", label, maxPrincipals, len(out))
	}
	return out, nil
}

// Revoke marks an issued serial revoked. Revoking it again is a no-op.
func (c *CA) Revoke(ctx context.Context, serial, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return errors.New("sshca: revoke: serial is required")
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
		c.state.Revoked[serial] = revokedRecord{Reason: strings.TrimSpace(reason), RevokedAt: c.opts.Now(), NotAfter: e.NotAfter}
		return c.saveLocked()
	}
	return fmt.Errorf("%w: %s", ErrUnknownSerial, serial)
}

// List returns the stored certificates sorted by expiry and then serial,
// revoked records included with their reason.
func (c *CA) List() []CertificateInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CertificateInfo, 0, len(c.state.Issued))
	for _, e := range c.state.Issued {
		e.Principals = append([]string{}, e.Principals...)
		if r, ok := c.state.Revoked[e.Serial]; ok {
			e.Revoked, e.RevokedReason = true, r.Reason
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NotAfter.Equal(out[j].NotAfter) {
			return out[i].Serial < out[j].Serial
		}
		return out[i].NotAfter.Before(out[j].NotAfter)
	})
	return out
}

// Status summarizes the CA key and the live state.
func (c *CA) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{PublicKey: c.authorizedLine(), Fingerprint: ssh.FingerprintSHA256(c.publicKey), IssuedCount: len(c.state.Issued), RevokedCount: len(c.state.Revoked)}
}

// KnownHostsAuthorityLine returns the client-side trust line for host
// certificates: "@cert-authority <hostPattern> <CA public key>". A blank
// pattern means every host.
func (c *CA) KnownHostsAuthorityLine(hostPattern string) string {
	pattern := strings.TrimSpace(hostPattern)
	if pattern == "" {
		pattern = "*"
	}
	return fmt.Sprintf("@cert-authority %s %s", pattern, c.authorizedLine())
}

// authorizedLine is the CA public key as one authorized_keys line.
func (c *CA) authorizedLine() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(c.publicKey)))
}
