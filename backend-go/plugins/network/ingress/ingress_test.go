package ingress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

func hostFacts() plugin.HostFacts {
	return plugin.HostFacts{NodeID: "node-a", OSFamily: "linux", HostRoute: "127.0.0.1"}
}

func hostFactsWithOS(osFamily string) plugin.HostFacts {
	facts := hostFacts()
	facts.OSFamily = osFamily
	return facts
}

// makeTestCert returns one self-signed certificate PEM valid around testNow.
func makeTestCert() ([]byte, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "app.example.com"},
		NotBefore:    testNow.Add(-24 * time.Hour),
		NotAfter:     testNow.Add(90 * 24 * time.Hour),
		DNSNames:     []string{"app.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

var testNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type fakeRunner struct {
	files    map[string]string
	failRead map[string]bool
	dirs     map[string]bool
	bins     map[string]bool
	commands []string
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.commands = append(f.commands, cmd)
	switch {
	case strings.HasPrefix(cmd, "test -d "):
		if f.dirs[strings.TrimPrefix(cmd, "test -d ")] {
			return "", nil
		}
		return "", fmt.Errorf("exit status 1")
	case strings.HasPrefix(cmd, "command -v "):
		bin := strings.TrimPrefix(cmd, "command -v ")
		if f.bins[bin] {
			return "/usr/bin/" + bin, nil
		}
		return "", fmt.Errorf("exit status 1")
	case strings.HasPrefix(cmd, "find "):
		root := strings.Fields(cmd)[1]
		lines := []string{}
		for file := range f.files {
			if strings.HasPrefix(file, root+"/") {
				lines = append(lines, file)
			}
		}
		if len(lines) == 0 {
			return "", fmt.Errorf("find: no such file or directory")
		}
		return strings.Join(lines, "\n"), nil
	case strings.HasPrefix(cmd, "head -c "):
		marker := " -- '"
		start := strings.Index(cmd, marker)
		if start < 0 {
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
		file := strings.TrimSuffix(cmd[start+len(marker):], "'")
		if f.failRead[file] {
			return "", fmt.Errorf("head: cannot open %s", file)
		}
		content, ok := f.files[file]
		if !ok {
			return "", fmt.Errorf("head: cannot open %s", file)
		}
		return content, nil
	}
	return "", fmt.Errorf("unexpected command %q", cmd)
}

func countPrefix(commands []string, prefix string) int {
	n := 0
	for _, cmd := range commands {
		if strings.HasPrefix(cmd, prefix) {
			n++
		}
	}
	return n
}

func TestRegistrationAndCollectionMetadata(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != "network" || meta.Name != "ingress" {
		t.Fatalf("Meta() = %+v", meta)
	}
	if schema := p.CollectionSchema(); schema.RootKey != "ingress" {
		t.Errorf("RootKey = %q, want ingress", schema.RootKey)
	}
	if ttl := p.CollectionSchedule().TTL; ttl.Minutes() != 0.5 {
		t.Errorf("TTL = %v, want the 30s network tier", ttl)
	}
	if !p.Compatible(hostFacts()) || p.Compatible(hostFactsWithOS("windows")) {
		t.Errorf("compatibility = %v", p.Compatible(hostFacts()))
	}
}

func TestProbe(t *testing.T) {
	p := New()
	ctx := context.Background()

	if det, err := p.Probe(ctx, nil, hostFacts()); err != nil || det.Detected {
		t.Fatalf("nil runner: det = %+v err = %v, want undetected and no error", det, err)
	}

	all := &fakeRunner{dirs: map[string]bool{"/etc/nginx": true, "/etc/caddy": true, "/etc/traefik": true}}
	det, err := p.Probe(ctx, all, hostFacts())
	if err != nil || !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("all proxies: det = %+v err = %v", det, err)
	}

	one := &fakeRunner{bins: map[string]bool{"nginx": true}}
	det, _ = p.Probe(ctx, one, hostFacts())
	if !det.Detected || det.Status != "LIMITED" || !strings.Contains(det.Details, "nginx") {
		t.Fatalf("one proxy: det = %+v", det)
	}

	absent := &fakeRunner{}
	det, _ = p.Probe(ctx, absent, hostFacts())
	if det.Detected || det.Status != "UNAVAILABLE" || det.Error == "" {
		t.Fatalf("no proxy: det = %+v", det)
	}
	for _, cmd := range absent.commands {
		if strings.Contains(cmd, "sh -c") {
			t.Fatalf("probe wrapped a shell: %q", cmd)
		}
	}
}

func TestCollectReadsFixturesAndWarns(t *testing.T) {
	certPEM, _ := makeTestCert()
	runner := &fakeRunner{
		files: map[string]string{
			"/etc/nginx/nginx.conf": `server { listen 443 ssl; server_name app.example.com;
				ssl_certificate /etc/letsencrypt/live/app/fullchain.pem;
				location / { proxy_pass http://127.0.0.1:8080; } }`,
			"/etc/nginx/conf.d/unreadable.conf":       "server { listen 80; }",
			"/etc/letsencrypt/live/app/fullchain.pem": string(certPEM),
			"/etc/caddy/Caddyfile":                    "example.net {\n  reverse_proxy localhost:3000\n}",
			"/etc/traefik/traefik.yml":                "providers:\n  file:\n    directory: /opt/outside\n",
			"/etc/traefik/dynamic/app.yml":            "http:\n  routers:\n    app:\n      rule: \"Host(`svc.example.net`)\"\n      service: app\n  services:\n    app:\n      loadBalancer:\n        servers:\n          - url: \"http://10.0.0.9:9000\"\n",
		},
		failRead: map[string]bool{"/etc/nginx/conf.d/unreadable.conf": true},
	}

	snapshot := Collect(context.Background(), runner, testNow)
	if len(snapshot.Certificates) != 1 {
		t.Fatalf("certificates = %+v, want 1", snapshot.Certificates)
	}
	if snapshot.Certificates[0].Path != "/etc/letsencrypt/live/app/fullchain.pem" {
		t.Errorf("cert path = %q", snapshot.Certificates[0].Path)
	}
	if len(snapshot.Routes) != 3 {
		t.Fatalf("routes = %+v, want nginx + caddy + traefik", snapshot.Routes)
	}

	joined := strings.Join(snapshot.Warnings, "\n")
	for _, want := range []string{"unreadable", "providers.file.directory is outside the allowlist"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings = %v, want %q", snapshot.Warnings, want)
		}
	}
	if strings.Contains(joined, "PRIVATE") {
		t.Errorf("warnings leaked key material: %v", snapshot.Warnings)
	}
}

func TestCollectRespectsFileCap(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 205; i++ {
		files[fmt.Sprintf("/etc/nginx/conf.d/site-%03d.conf", i)] = "server { listen 80; }"
	}
	runner := &fakeRunner{files: files}

	snapshot := Collect(context.Background(), runner, testNow)
	if reads := countPrefix(runner.commands, "head -c "); reads > 200 {
		t.Fatalf("read %d files, want at most the 200-file cap", reads)
	}
	if !strings.Contains(strings.Join(snapshot.Warnings, "\n"), "file cap reached") {
		t.Fatalf("warnings = %v, want the cap warning", snapshot.Warnings)
	}
}

func TestAllowedPath(t *testing.T) {
	cases := []struct {
		path string
		ok   bool
	}{
		{"/etc/nginx/nginx.conf", true},
		{"/etc/letsencrypt/live/app/fullchain.pem", true},
		{"/var/lib/caddy/certificates/a.pem", true},
		{"/etc/nginx/../shadow", false},
		{"/etc/shadow", false},
		{"relative.conf", false},
		{"", false},
	}
	for _, tc := range cases {
		if got, ok := AllowedPath(tc.path); ok != tc.ok {
			t.Errorf("AllowedPath(%q) = %q, %v; want ok=%v", tc.path, got, ok, tc.ok)
		}
	}
}
