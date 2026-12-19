package ingress

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// makeCert returns a self-signed certificate PEM and its private-key PEM. The
// key is only used to prove the parser never echoes it.
func makeCert(t *testing.T, cn string, notBefore, notAfter time.Time, sans ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(notAfter.UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     sans,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func TestParseCertificatesChainStatesAndDedupe(t *testing.T) {
	leaf, _ := makeCert(t, "app.example.com", testNow.Add(-24*time.Hour), testNow.Add(10*24*time.Hour), "app.example.com", "www.example.com")
	intermediate, _ := makeCert(t, "Example Intermediate CA", testNow.Add(-24*time.Hour), testNow.Add(900*24*time.Hour))

	data := append(append(append([]byte{}, leaf...), intermediate...), leaf...)
	certs, warnings := ParseCertificates("/etc/letsencrypt/live/app/fullchain.pem", data, testNow)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	if len(certs) != 2 {
		t.Fatalf("certs = %d, want 2 (duplicate leaf collapsed)", len(certs))
	}

	// Sorted by expiry: the leaf comes first.
	got := certs[0]
	if got.SubjectCN != "app.example.com" || got.Issuer != "app.example.com" {
		t.Errorf("leaf = %+v", got)
	}
	if len(got.SANs) != 2 || got.SANs[0] != "app.example.com" || got.SANs[1] != "www.example.com" {
		t.Errorf("SANs = %v, want sorted names", got.SANs)
	}
	if got.DaysRemaining != 10 || got.Expired || !got.ExpiringSoon {
		t.Errorf("leaf state = days %d expired %v expiringSoon %v", got.DaysRemaining, got.Expired, got.ExpiringSoon)
	}
	if got.Fingerprint == "" || got.Fingerprint == certs[1].Fingerprint {
		t.Errorf("fingerprints = %q, %q", got.Fingerprint, certs[1].Fingerprint)
	}
	if certs[1].ExpiringSoon || certs[1].DaysRemaining != 900 {
		t.Errorf("intermediate = %+v", certs[1])
	}
}

func TestParseCertificatesExpiredAndBoundary(t *testing.T) {
	expired, _ := makeCert(t, "old.example.com", testNow.Add(-48*time.Hour), testNow.Add(-time.Hour))
	certs, _ := ParseCertificates("old.pem", expired, testNow)
	if len(certs) != 1 || !certs[0].Expired || certs[0].ExpiringSoon {
		t.Fatalf("expired cert = %+v", certs)
	}
	if certs[0].DaysRemaining >= 0 {
		t.Errorf("DaysRemaining = %d, want negative for an expired cert", certs[0].DaysRemaining)
	}

	// Exactly 30 days left is not "expiring soon" (strictly less than 30).
	boundary, _ := makeCert(t, "edge.example.com", testNow, testNow.Add(30*24*time.Hour))
	certs, _ = ParseCertificates("edge.pem", boundary, testNow)
	if len(certs) != 1 || certs[0].ExpiringSoon || certs[0].Expired {
		t.Fatalf("boundary cert = %+v, want not expiring soon and not expired", certs)
	}
}

func TestParseCertificatesGarbageAndPrivateKeys(t *testing.T) {
	_, keyPEM := makeCert(t, "secret.example.com", testNow, testNow.Add(time.Hour))

	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", nil, "empty certificate file"},
		{"garbage", []byte("this is not a certificate"), "no certificate block found"},
		{"key only", keyPEM, "no certificate block found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			certs, warnings := ParseCertificates("x.pem", tc.data, testNow)
			if len(certs) != 0 {
				t.Fatalf("certs = %+v, want none", certs)
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], tc.want) {
				t.Fatalf("warnings = %v, want %q", warnings, tc.want)
			}
			for _, w := range warnings {
				if strings.Contains(w, "PRIVATE KEY") || strings.Contains(w, "secret.example.com") {
					t.Fatalf("warning leaked key material: %q", w)
				}
			}
		})
	}
}

func TestParseCertificatesMalformedBlock(t *testing.T) {
	bad := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")})
	certs, warnings := ParseCertificates("bad.pem", bad, testNow)
	if len(certs) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "malformed certificate") {
		t.Fatalf("certs = %+v warnings = %v", certs, warnings)
	}
}
