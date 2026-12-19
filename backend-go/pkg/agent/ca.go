package agent

import (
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
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Identity is the host identity proven by an agent client certificate.
type Identity struct {
	HostID  string
	Serial  string
	Subject string
	// NotAfter is the certificate expiry.
	NotAfter time.Time
}

// CertificateKind distinguishes the two certificate profiles the agent CA
// issues.
type CertificateKind string

const (
	// CertificateClient is a per-host agent identity (client auth).
	CertificateClient CertificateKind = "client"
	// CertificateServer is ATC's own agent gRPC listener identity.
	CertificateServer CertificateKind = "server"
)

const (
	caCertFile  = "ca.crt"
	caKeyFile   = "ca.key"
	caStateFile = "ca-state.json"

	// identityURIScheme and identityURIHost form atc://host/<hostId>, the
	// authoritative machine identity carried in the certificate SAN.
	identityURIScheme = "atc"
	identityURIHost   = "host"

	caValidity = 10 * 365 * 24 * time.Hour
)

// hostIDPattern keeps host identities usable in URLs, file names and logs.
var hostIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// IssueRequest describes a certificate to mint.
type IssueRequest struct {
	HostID      string
	Kind        CertificateKind
	DNSNames    []string
	IPAddresses []net.IP
	// TTL overrides the CA default lifetime when positive.
	TTL time.Duration
}

// IssuedCertificate is a signed certificate plus its private key.
type IssuedCertificate struct {
	CertificatePEM []byte
	PrivateKeyPEM  []byte
	Certificate    *x509.Certificate
	NotAfter       time.Time
}

// CertificateAuthority issues, tracks and revokes short-lived agent
// certificates. FileCA is the built-in implementation; the Internal TLS CA
// can implement the same interface later.
type CertificateAuthority interface {
	Issue(ctx context.Context, req IssueRequest) (IssuedCertificate, error)
	TrustBundlePEM() []byte
	IsRevoked(ctx context.Context, serial string) (bool, error)
	Revoke(ctx context.Context, serial, reason string) error
	RevokeHost(ctx context.Context, hostID, reason string) (int, error)
}

type issuedCert struct {
	Serial   string    `json:"serial"`
	NotAfter time.Time `json:"notAfter"`
}

type revokedCert struct {
	Serial    string    `json:"serial"`
	HostID    string    `json:"hostId,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	RevokedAt time.Time `json:"revokedAt"`
	NotAfter  time.Time `json:"notAfter"`
}

type caState struct {
	Revoked map[string]revokedCert  `json:"revoked"`
	Issued  map[string][]issuedCert `json:"issued"`
}

// FileCA is a minimal file-backed certificate authority. Its key lives beside
// the certificate in the configured directory with mode 0600. It is a clean
// seam: anything implementing CertificateAuthority can replace it.
type FileCA struct {
	dir       string
	cert      *x509.Certificate
	key       *ecdsa.PrivateKey
	certPEM   []byte
	ttl       time.Duration
	statePath string
	mu        sync.Mutex
	state     caState
	now       func() time.Time
}

var _ CertificateAuthority = (*FileCA)(nil)

// OpenFileCA loads the CA in dir, generating it on first use. defaultTTL is
// applied to issues that do not request their own TTL.
func OpenFileCA(dir string, defaultTTL time.Duration) (*FileCA, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("agent: CA directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("agent: create CA directory %s: %w", dir, err)
	}

	ca := &FileCA{
		dir:       dir,
		ttl:       defaultTTL,
		statePath: filepath.Join(dir, caStateFile),
		now:       time.Now,
		state: caState{
			Revoked: map[string]revokedCert{},
			Issued:  map[string][]issuedCert{},
		},
	}
	if err := ca.loadOrCreate(); err != nil {
		return nil, err
	}
	if err := ca.loadState(); err != nil {
		return nil, err
	}
	return ca, nil
}

func (c *FileCA) loadOrCreate() error {
	certPath := filepath.Join(c.dir, caCertFile)
	keyPath := filepath.Join(c.dir, caKeyFile)

	certPEM, certOK, err := readFileIfExists(certPath)
	if err != nil {
		return err
	}
	keyPEM, keyOK, err := readFileIfExists(keyPath)
	if err != nil {
		return err
	}
	if certOK != keyOK {
		return fmt.Errorf("agent: CA state is incomplete in %s: %s present=%v, %s present=%v (refusing to silently regenerate)", c.dir, caCertFile, certOK, caKeyFile, keyOK)
	}

	if certOK {
		block, _ := pem.Decode(certPEM)
		if block == nil || block.Type != "CERTIFICATE" {
			return fmt.Errorf("agent: %s is not a PEM certificate", certPath)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("agent: parse %s: %w", certPath, err)
		}
		if !cert.IsCA {
			return fmt.Errorf("agent: %s is not a CA certificate", certPath)
		}
		keyBlock, _ := pem.Decode(keyPEM)
		if keyBlock == nil {
			return fmt.Errorf("agent: %s is not a PEM private key", keyPath)
		}
		key, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
		if err != nil {
			return fmt.Errorf("agent: parse %s: %w", keyPath, err)
		}
		ecKey, ok := key.(*ecdsa.PrivateKey)
		if !ok {
			return fmt.Errorf("agent: %s is not an ECDSA private key", keyPath)
		}
		c.cert = cert
		c.key = ecKey
		c.certPEM = certPEM
		return nil
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("agent: generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return err
	}
	now := c.now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ATC Agent CA", Organization: []string{"Air Traffic Control"}},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(caValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("agent: create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return fmt.Errorf("agent: parse generated CA certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("agent: marshal CA key: %w", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		return err
	}

	c.cert = cert
	c.key = key
	c.certPEM = certPEM
	return nil
}

func (c *FileCA) loadState() error {
	data, ok, err := readFileIfExists(c.statePath)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	var st caState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("agent: parse CA state %s: %w", c.statePath, err)
	}
	if st.Revoked == nil {
		st.Revoked = map[string]revokedCert{}
	}
	if st.Issued == nil {
		st.Issued = map[string][]issuedCert{}
	}
	c.state = st
	return nil
}

func (c *FileCA) saveStateLocked() error {
	data, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil {
		return fmt.Errorf("agent: marshal CA state: %w", err)
	}
	return writeFileAtomic(c.statePath, data, 0o600)
}

// Certificate returns the CA certificate (public).
func (c *FileCA) Certificate() *x509.Certificate { return c.cert }

// TrustBundlePEM returns the CA certificate encoded as PEM.
func (c *FileCA) TrustBundlePEM() []byte { return c.certPEM }

// Pool returns a certificate pool containing only this CA.
func (c *FileCA) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(c.cert)
	return pool
}

// Issue mints a new leaf certificate signed by this CA and records its serial
// so it can be revoked by host later.
func (c *FileCA) Issue(ctx context.Context, req IssueRequest) (IssuedCertificate, error) {
	if err := ctx.Err(); err != nil {
		return IssuedCertificate{}, err
	}
	hostID := strings.TrimSpace(req.HostID)
	if hostID == "" {
		return IssuedCertificate{}, fmt.Errorf("agent: issue: host ID is required")
	}
	if !hostIDPattern.MatchString(hostID) {
		return IssuedCertificate{}, fmt.Errorf("agent: issue: invalid host ID %q", hostID)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("agent: generate certificate key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return IssuedCertificate{}, err
	}

	now := c.now()
	ttl := req.TTL
	if ttl <= 0 {
		ttl = c.ttl
	}
	if ttl <= 0 {
		ttl = DefaultCertificateTTL
	}
	notAfter := now.Add(ttl)
	if notAfter.After(c.cert.NotAfter) {
		notAfter = c.cert.NotAfter
	}
	if !notAfter.After(now) {
		return IssuedCertificate{}, fmt.Errorf("agent: CA certificate expired at %s", c.cert.NotAfter.Format(time.RFC3339))
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}

	switch req.Kind {
	case CertificateClient:
		identityURL := &url.URL{Scheme: identityURIScheme, Host: identityURIHost, Path: "/" + hostID}
		tmpl.Subject = pkix.Name{CommonName: hostID, Organization: []string{"Air Traffic Control agent"}}
		tmpl.URIs = []*url.URL{identityURL}
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	case CertificateServer:
		dnsNames := []string{}
		seen := map[string]bool{}
		for _, name := range append([]string{hostID, "localhost"}, req.DNSNames...) {
			name = strings.TrimSpace(name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			dnsNames = append(dnsNames, name)
		}
		tmpl.Subject = pkix.Name{CommonName: hostID, Organization: []string{"Air Traffic Control"}}
		tmpl.DNSNames = dnsNames
		tmpl.IPAddresses = req.IPAddresses
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	default:
		return IssuedCertificate{}, fmt.Errorf("agent: issue: unsupported certificate kind %q", req.Kind)
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, &leafKey.PublicKey, c.key)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("agent: sign certificate for %s: %w", hostID, err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("agent: parse issued certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return IssuedCertificate{}, fmt.Errorf("agent: marshal certificate key: %w", err)
	}

	c.mu.Lock()
	c.state.Issued[hostID] = append(c.state.Issued[hostID], issuedCert{Serial: SerialString(cert), NotAfter: cert.NotAfter})
	if err := c.saveStateLocked(); err != nil {
		c.mu.Unlock()
		return IssuedCertificate{}, err
	}
	c.mu.Unlock()

	return IssuedCertificate{
		CertificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		PrivateKeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		Certificate:    cert,
		NotAfter:       cert.NotAfter,
	}, nil
}

// IsRevoked reports whether the serial is on the revocation list.
func (c *FileCA) IsRevoked(ctx context.Context, serial string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return false, fmt.Errorf("agent: revocation check: serial is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, revoked := c.state.Revoked[serial]
	return revoked, nil
}

// Revoke adds a serial to the revocation list. Revoking an already revoked
// serial is idempotent.
func (c *FileCA) Revoke(ctx context.Context, serial, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return fmt.Errorf("agent: revoke: serial is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.state.Revoked[serial]; ok {
		return nil
	}
	notAfter := time.Time{}
	hostID := ""
	for id, certs := range c.state.Issued {
		for _, ic := range certs {
			if ic.Serial == serial {
				notAfter = ic.NotAfter
				hostID = id
			}
		}
	}
	c.state.Revoked[serial] = revokedCert{
		Serial:    serial,
		HostID:    hostID,
		Reason:    strings.TrimSpace(reason),
		RevokedAt: c.now(),
		NotAfter:  notAfter,
	}
	return c.saveStateLocked()
}

// RevokeHost revokes every certificate issued to hostID and returns how many
// serials were newly revoked.
func (c *FileCA) RevokeHost(ctx context.Context, hostID, reason string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return 0, fmt.Errorf("agent: revoke host: host ID is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	count := 0
	now := c.now()
	for _, ic := range c.state.Issued[hostID] {
		if _, ok := c.state.Revoked[ic.Serial]; ok {
			continue
		}
		c.state.Revoked[ic.Serial] = revokedCert{
			Serial:    ic.Serial,
			HostID:    hostID,
			Reason:    strings.TrimSpace(reason),
			RevokedAt: now,
			NotAfter:  ic.NotAfter,
		}
		count++
	}
	if count == 0 {
		return 0, nil
	}
	if err := c.saveStateLocked(); err != nil {
		return 0, err
	}
	return count, nil
}

// SerialString normalizes a certificate serial for storage and comparison.
func SerialString(cert *x509.Certificate) string {
	if cert == nil || cert.SerialNumber == nil {
		return ""
	}
	return strings.ToUpper(cert.SerialNumber.Text(16))
}

// IdentityFromCertificate extracts the atc://host/<id> identity from a client
// certificate. Certificates without that SAN are rejected.
func IdentityFromCertificate(cert *x509.Certificate) (Identity, error) {
	if cert == nil {
		return Identity{}, fmt.Errorf("agent: nil certificate")
	}
	for _, u := range cert.URIs {
		if u.Scheme != identityURIScheme || u.Host != identityURIHost {
			continue
		}
		hostID := strings.TrimPrefix(u.Path, "/")
		if hostID == "" {
			continue
		}
		return Identity{
			HostID:   hostID,
			Serial:   SerialString(cert),
			Subject:  cert.Subject.CommonName,
			NotAfter: cert.NotAfter,
		}, nil
	}
	return Identity{}, fmt.Errorf("agent: certificate %q carries no atc host identity", cert.Subject.CommonName)
}

func randomSerial() (*big.Int, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("agent: generate serial: %w", err)
	}
	// Force the high bit so the serial is a positive 128-bit integer.
	buf[0] &= 0x7f
	if buf[0] == 0 {
		buf[0] = 1
	}
	return new(big.Int).SetBytes(buf), nil
}

func randomToken(bytesLen int) (string, error) {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("agent: generate random token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}
