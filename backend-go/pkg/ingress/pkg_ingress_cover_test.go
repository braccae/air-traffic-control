package ingress

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// --- Caddy -----------------------------------------------------------------

func TestParseCaddyfileTLSCertificateArms(t *testing.T) {
	conf := `
a.example.com {
	tls /etc/ssl/fullchain.pem /etc/ssl/key.pem
}
b.example.com {
	tls /etc/ssl/only.pem
}
c.example.com {
	tls /etc/ssl/leaf.crt /etc/ssl/leaf.key
}
d.example.com {
	tls /etc/ssl/leaf.cer /etc/ssl/leaf.key
}
e.example.com {
	tls /etc/ssl/leaf.key /etc/ssl/leaf.pem
}
`
	routes, warnings := ParseCaddyfile("Caddyfile", conf)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	got := map[string]Route{}
	for _, r := range routes {
		for _, h := range r.Hosts {
			got[h] = r
		}
	}
	want := map[string]string{
		"a.example.com": "/etc/ssl/fullchain.pem",
		"b.example.com": "",
		"c.example.com": "/etc/ssl/leaf.crt",
		"d.example.com": "/etc/ssl/leaf.cer",
		"e.example.com": "",
	}
	for host, certPath := range want {
		r, ok := got[host]
		if !ok {
			t.Fatalf("missing route for %s: %+v", host, routes)
		}
		if !r.TLS || r.CertPath != certPath {
			t.Errorf("%s: TLS=%v certPath=%q, want TLS and %q", host, r.TLS, r.CertPath, certPath)
		}
	}
}

func TestParseCaddyfileQuotedFieldsAndComments(t *testing.T) {
	conf := "example.com {\n" +
		"  root \"/var/www/html\"\n" +
		"  root '/srv/www#1'\n" +
		"  reverse_proxy \"/a#b\"\n" +
		"  header \"/a{b}\"\n" +
		"  file_server # trailing comment\n" +
		"}\n"
	routes, warnings := ParseCaddyfile("Caddyfile", conf)
	if len(warnings) != 0 || len(routes) != 1 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
	// The last root wins; a # inside a quoted string is not a comment.
	if routes[0].Root != "/srv/www#1" {
		t.Errorf("root = %q, want /srv/www#1", routes[0].Root)
	}
	if routes[0].Upstream != "/a#b" {
		t.Errorf("upstream = %q, want the quoted # kept", routes[0].Upstream)
	}
	if !routes[0].FileServer {
		t.Errorf("file_server after a trailing comment was not recorded: %+v", routes[0])
	}
}

func TestParseCaddyfileSingleLineSite(t *testing.T) {
	routes, warnings := ParseCaddyfile("Caddyfile", "example.com { }\n")
	if len(warnings) != 0 || len(routes) != 1 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
	if len(routes[0].Hosts) != 1 || routes[0].Hosts[0] != "example.com" || !routes[0].TLS {
		t.Errorf("route = %+v, want example.com with automatic TLS", routes[0])
	}
}

func TestParseCaddyfileMultiLineAddresses(t *testing.T) {
	conf := "first.example.com\nsecond.example.com {\n\tfile_server\n}\n"
	routes, warnings := ParseCaddyfile("Caddyfile", conf)
	if len(warnings) != 0 || len(routes) != 1 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
	if got := strings.Join(routes[0].Hosts, ","); got != "first.example.com,second.example.com" {
		t.Errorf("hosts = %q, want both address lines", got)
	}
	if !routes[0].FileServer {
		t.Errorf("route = %+v, want file_server", routes[0])
	}
}

func TestParseCaddyfileAddressNormalization(t *testing.T) {
	// A trailing slash is trimmed; an address that is only a scheme becomes
	// empty and is dropped (with no host there is no automatic TLS either).
	routes, warnings := ParseCaddyfile("Caddyfile", "https://slash.example.com/ { }\nhttps:// { }\n")
	if len(warnings) != 0 || len(routes) != 2 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
	var slash, schemeOnly Route
	for _, r := range routes {
		if len(r.Hosts) == 0 {
			schemeOnly = r
		} else {
			slash = r
		}
	}
	if len(slash.Hosts) != 1 || slash.Hosts[0] != "slash.example.com" || !slash.TLS {
		t.Errorf("slash route = %+v", slash)
	}
	if schemeOnly.TLS {
		t.Errorf("scheme-only route = %+v, want no hosts and no TLS", schemeOnly)
	}

	// Empty comma parts on a site line are skipped, not kept as addresses.
	routes, _ = ParseCaddyfile("Caddyfile", "example.com,,www.example.com { }\n")
	if len(routes) != 1 || strings.Join(routes[0].Hosts, ",") != "example.com,www.example.com" {
		t.Fatalf("comma list routes = %+v", routes)
	}
}

func TestParseCaddyfileAutoTLSEdgeCases(t *testing.T) {
	// Bare port: the host is empty after the port is stripped, so no TLS.
	routes, _ := ParseCaddyfile("Caddyfile", ":8080 { }\n")
	if len(routes) != 1 || routes[0].TLS || len(routes[0].Hosts) != 1 || routes[0].Hosts[0] != ":8080" {
		t.Fatalf("bare port route = %+v, want host :8080 without TLS", routes)
	}

	// IPv6 literal: the colon is inside brackets, so it is not a port.
	routes, _ = ParseCaddyfile("Caddyfile", "[::1] { }\n")
	if len(routes) != 1 || !routes[0].TLS || routes[0].Hosts[0] != "[::1]" {
		t.Fatalf("ipv6 route = %+v, want [::1] with automatic TLS", routes)
	}
}

func TestParseCaddyfileEmptyDirectiveFields(t *testing.T) {
	// A comma-only line splits into empty parts, and import is a tolerated
	// no-op: neither may panic or create a directive.
	conf := "example.com {\n\t,\n\timport snippet\n}\n"
	routes, warnings := ParseCaddyfile("Caddyfile", conf)
	if len(warnings) != 0 || len(routes) != 1 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
}

func TestParseCaddyfileReverseProxyMatchers(t *testing.T) {
	routes, _ := ParseCaddyfile("Caddyfile", "example.com {\n\treverse_proxy * @api upstream:9000\n}\n")
	if len(routes) != 1 || routes[0].Upstream != "upstream:9000" {
		t.Fatalf("routes = %+v, want the * and @api matchers dropped", routes)
	}
}

// --- nginx -----------------------------------------------------------------

func TestParseNginxEscapedQuoteAndStrayTokens(t *testing.T) {
	routes, warnings := ParseNginx("escaped.conf", `server { root "/a\"b"; }`)
	if len(warnings) != 0 || len(routes) != 1 || routes[0].Root != `/a"b` {
		t.Fatalf("routes = %+v warnings = %v, want root /a\"b", routes, warnings)
	}

	// Stray `;` and `{` at top level are skipped, not parsed as directives.
	routes, _ = ParseNginx("stray.conf", "; { server { listen 443; } }")
	if len(routes) != 1 || !routes[0].TLS {
		t.Fatalf("routes = %+v, want one TLS server from the stray-token config", routes)
	}
}

func TestParseNginxMissingSemicolonBeforeBrace(t *testing.T) {
	routes, warnings := ParseNginx("missing.conf", "server { listen 443 }")
	if len(warnings) != 0 || len(routes) != 1 || !routes[0].TLS {
		t.Fatalf("routes = %+v warnings = %v, want one TLS server", routes, warnings)
	}
}

func TestParseNginxBareDirectives(t *testing.T) {
	// Directives without arguments are ignored instead of indexing an empty
	// argument list.
	routes, warnings := ParseNginx("bare.conf", "server { ssl_certificate; proxy_pass; root; return; }")
	if len(warnings) != 0 || len(routes) != 1 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
	if routes[0].CertPath != "" || routes[0].Upstream != "" || routes[0].Root != "" || routes[0].TLS {
		t.Fatalf("bare directives leaked into the route: %+v", routes[0])
	}
}

// --- Traefik ---------------------------------------------------------------

func TestParseTraefikDynamicServerListAndHosts(t *testing.T) {
	data := []byte(`
http:
  routers:
    app:
      rule: "Host(` + "`a.example.com, b.example.com`" + `) || Host(` + "`, .example.com`" + `)"
      service: app-svc
  services:
    app-svc:
      loadBalancer:
        servers:
          - url: "http://10.0.0.5:8080"
          - url: "   "
          - url: "http://10.0.0.6:8080"
`)
	routes, warnings := ParseTraefikDynamic("dynamic.yml", data)
	if len(warnings) != 0 || len(routes) != 1 {
		t.Fatalf("routes = %+v warnings = %v", routes, warnings)
	}
	if got := strings.Join(routes[0].Hosts, ","); got != ".example.com,a.example.com,b.example.com" {
		t.Errorf("hosts = %q, want every Host() part sorted", got)
	}
	if routes[0].Upstream != "http://10.0.0.5:8080, http://10.0.0.6:8080" {
		t.Errorf("upstream = %q, want the non-blank server URLs joined", routes[0].Upstream)
	}
}

// --- certificates ----------------------------------------------------------

// makeCertFromTemplate creates a self-signed certificate from a full template,
// for the SAN/issuer shapes makeCert cannot express.
func makeCertFromTemplate(t *testing.T, tmpl *x509.Certificate) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	if tmpl.SerialNumber == nil {
		tmpl.SerialNumber = big.NewInt(1)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestParseCertificatesIPSANsAndFallbacks(t *testing.T) {
	ipCert := makeCertFromTemplate(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "ip.example.com"},
		NotBefore:   testNow.Add(-time.Hour),
		NotAfter:    testNow.Add(48 * time.Hour),
		DNSNames:    []string{"ip.example.com"},
		IPAddresses: []net.IP{net.ParseIP("10.0.0.7"), net.ParseIP("::1")},
	})
	certs, warnings := ParseCertificates("ip.pem", ipCert, testNow)
	if len(warnings) != 0 || len(certs) != 1 {
		t.Fatalf("certs = %+v warnings = %v", certs, warnings)
	}
	if got := strings.Join(certs[0].SANs, ","); got != "10.0.0.7,::1,ip.example.com" {
		t.Errorf("SANs = %q, want DNS and IP names sorted", got)
	}

	// No CommonName: the first SAN names the certificate, the issuer falls
	// back to the string form of the subject, and 23 hours floors to 0 days.
	fallback := makeCertFromTemplate(t, &x509.Certificate{
		Subject:   pkix.Name{Organization: []string{"Example Org"}},
		NotBefore: testNow.Add(-time.Hour),
		NotAfter:  testNow.Add(23 * time.Hour),
		DNSNames:  []string{"fallback.example.com"},
	})
	certs, warnings = ParseCertificates("fallback.pem", fallback, testNow)
	if len(warnings) != 0 || len(certs) != 1 {
		t.Fatalf("certs = %+v warnings = %v", certs, warnings)
	}
	got := certs[0]
	if got.SubjectCN != "fallback.example.com" {
		t.Errorf("SubjectCN = %q, want the first SAN", got.SubjectCN)
	}
	if got.Issuer != "O=Example Org" {
		t.Errorf("Issuer = %q, want the subject string", got.Issuer)
	}
	if got.DaysRemaining != 0 || got.Expired || got.ExpiringSoon {
		t.Errorf("23h state = days %d expired %v expiringSoon %v, want 0 false false",
			got.DaysRemaining, got.Expired, got.ExpiringSoon)
	}
}

// --- model -----------------------------------------------------------------

func TestDedupeCertificatesMergesHosts(t *testing.T) {
	expiry := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	got := DedupeCertificates([]Certificate{
		{Fingerprint: "same", NotAfter: expiry, Hosts: []string{"beta"}},
		{Fingerprint: "same", NotAfter: expiry, Hosts: []string{"alpha", "beta"}},
	})
	if len(got) != 1 {
		t.Fatalf("certs = %+v, want one merged certificate", got)
	}
	if strings.Join(got[0].Hosts, ",") != "alpha,beta" {
		t.Errorf("hosts = %v, want merged and sorted", got[0].Hosts)
	}
}

func TestSortRoutesComparatorArms(t *testing.T) {
	base := Route{Proxy: "nginx", SourceFile: "site.conf", Hosts: []string{"h"}, Upstream: "http://a", Root: "/a"}

	t.Run("node", func(t *testing.T) {
		got := SortRoutes([]Route{{Node: "b"}, {Node: "a"}})
		if got[0].Node != "a" {
			t.Fatalf("routes = %+v, want node order", got)
		}
	})

	t.Run("source file", func(t *testing.T) {
		a, b := base, base
		a.SourceFile = "a.conf"
		b.SourceFile = "b.conf"
		got := SortRoutes([]Route{b, a})
		if got[0].SourceFile != "a.conf" {
			t.Fatalf("routes = %+v, want source file order", got)
		}
	})

	t.Run("upstream", func(t *testing.T) {
		a, b := base, base
		b.Upstream = "http://b"
		got := SortRoutes([]Route{b, a})
		if got[0].Upstream != "http://a" {
			t.Fatalf("routes = %+v, want upstream order", got)
		}
	})

	t.Run("root", func(t *testing.T) {
		a, b := base, base
		b.Root = "/b"
		got := SortRoutes([]Route{b, a})
		if got[0].Root != "/a" {
			t.Fatalf("routes = %+v, want root order", got)
		}
	})
}

func TestSortCertificatesFingerprintTiebreak(t *testing.T) {
	expiry := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	certs := []Certificate{
		{Fingerprint: "zz", NotAfter: expiry},
		{Fingerprint: "aa", NotAfter: expiry},
	}
	sortCertificates(certs)
	if certs[0].Fingerprint != "aa" || certs[1].Fingerprint != "zz" {
		t.Fatalf("certs = %+v, want fingerprint order on equal expiry", certs)
	}
}
