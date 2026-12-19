package ingress

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math"
	"time"
)

// Fingerprint returns the lowercase hex SHA-256 of a certificate's DER bytes.
// It is the identity used to merge the same certificate reported by several
// hosts.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// ParseCertificates extracts every CERTIFICATE PEM block from data (leaf and
// intermediates) and normalizes it against now.
//
// PRIVATE KEY and every other non-certificate block are ignored entirely: their
// bytes never reach the result or a warning. Garbage or empty input yields a
// warning instead of an error or panic, and duplicate certificates inside one
// file are collapsed by fingerprint.
func ParseCertificates(path string, data []byte, now time.Time) ([]Certificate, []string) {
	certs := []Certificate{}
	warnings := []string{}
	seen := map[string]bool{}
	blocks := 0

	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		blocks++
		parsed, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: malformed certificate block skipped", path))
			continue
		}
		fp := Fingerprint(parsed.Raw)
		if seen[fp] {
			continue
		}
		seen[fp] = true
		certs = append(certs, certificateFromX509(path, parsed, now))
	}

	if blocks == 0 {
		if len(bytes.TrimSpace(data)) == 0 {
			warnings = append(warnings, fmt.Sprintf("%s: empty certificate file", path))
		} else {
			warnings = append(warnings, fmt.Sprintf("%s: no certificate block found", path))
		}
	}
	return DedupeCertificates(certs), warnings
}

func certificateFromX509(path string, cert *x509.Certificate, now time.Time) Certificate {
	sans := make([]string, 0, len(cert.DNSNames)+len(cert.IPAddresses))
	for _, name := range cert.DNSNames {
		sans = append(sans, name)
	}
	for _, ip := range cert.IPAddresses {
		sans = append(sans, ip.String())
	}
	sans = NormalizeStrings(sans)

	cn := cert.Subject.CommonName
	if cn == "" && len(sans) > 0 {
		cn = sans[0]
	}
	issuer := cert.Issuer.CommonName
	if issuer == "" {
		issuer = cert.Issuer.String()
	}

	// Floor the day count so a certificate that expires in 23 hours reads as
	// 0 days left (and an expired one as -1 on the first day past expiry).
	days := int(math.Floor(cert.NotAfter.Sub(now).Hours() / 24))
	expired := !cert.NotAfter.After(now)

	return Certificate{
		Path:          path,
		SubjectCN:     cn,
		SANs:          sans,
		Issuer:        issuer,
		NotBefore:     cert.NotBefore,
		NotAfter:      cert.NotAfter,
		DaysRemaining: days,
		Expired:       expired,
		ExpiringSoon:  !expired && days > 0 && days < ExpiringSoonDays,
		Fingerprint:   Fingerprint(cert.Raw),
	}
}
