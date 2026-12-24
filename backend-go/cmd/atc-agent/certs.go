package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"

	"air-traffic-control/backend/pkg/agent"
)

// Conventional file names inside the agent state directory.
const (
	certFileName = "agent.crt"
	keyFileName  = "agent.key"
	caFileName   = "ca.crt"
)

// credentialPaths resolves the certificate, key and CA locations from the
// configuration, defaulting to the state directory.
type credentialPaths struct {
	Cert string
	Key  string
	CA   string
}

func resolveCredentialPaths(stateDir, certPath, keyPath, caPath string) credentialPaths {
	stateDir = expandHome(stateDir)
	if certPath == "" {
		certPath = filepath.Join(stateDir, certFileName)
	}
	if keyPath == "" {
		keyPath = filepath.Join(stateDir, keyFileName)
	}
	if caPath == "" {
		caPath = filepath.Join(stateDir, caFileName)
	}
	return credentialPaths{Cert: certPath, Key: keyPath, CA: caPath}
}

func expandHome(path string) string {
	if path == "~" || len(path) > 1 && path[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// loadCA reads a PEM CA bundle into a pool.
func loadCA(path string) (*x509.CertPool, []byte, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read CA certificate %s: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, nil, fmt.Errorf("CA certificate %s contains no usable PEM certificates", path)
	}
	return pool, pemBytes, nil
}

// loadClientCertificate loads the agent's mTLS identity and verifies it
// belongs to hostID, so a mis-provisioned host fails locally instead of
// reconnecting forever against a PermissionDenied.
func loadClientCertificate(paths credentialPaths, hostID string) (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(paths.Cert, paths.Key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load agent certificate (%s, %s): %w", paths.Cert, paths.Key, err)
	}
	if len(cert.Certificate) == 0 {
		return tls.Certificate{}, fmt.Errorf("agent certificate %s contains no certificate", paths.Cert)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse agent certificate %s: %w", paths.Cert, err)
	}
	identity, err := agent.IdentityFromCertificate(leaf)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("agent certificate %s: %w", paths.Cert, err)
	}
	if hostID != "" && identity.HostID != hostID {
		return tls.Certificate{}, fmt.Errorf("agent certificate %s belongs to host %q, but --host-id is %q", paths.Cert, identity.HostID, hostID)
	}
	return cert, nil
}

// persistCertificate atomically stores a renewed certificate and key so a
// crash never leaves mismatched material. A renewed key replaces the old one.
func persistCertificate(paths credentialPaths, certPEM, keyPEM []byte) error {
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return fmt.Errorf("refusing to persist empty certificate material")
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return fmt.Errorf("refusing to persist unusable certificate material: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.Cert), 0o700); err != nil {
		return err
	}
	if err := writeFileAtomic(paths.Key, keyPEM, 0o600); err != nil {
		return err
	}
	return writeFileAtomic(paths.Cert, certPEM, 0o644)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := writeTempFile(tmp, data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
