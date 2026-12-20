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
	files     map[string]string
	failRead  map[string]bool
	links     map[string]string // readlink -f result; an empty value fails the lookup
	hidden    map[string]bool   // existing paths that find(1) does not list
	dirs      map[string]bool
	bins      map[string]bool
	quietBins map[string]bool // command -v succeeds with empty output
	findFail  map[string]bool // find(1) exits non-zero but still prints files
	commands  []string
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
		if f.quietBins[bin] {
			return "  \n", nil
		}
		if f.bins[bin] {
			return "/usr/bin/" + bin, nil
		}
		return "", fmt.Errorf("exit status 1")
	case strings.HasPrefix(cmd, "find "):
		root := strings.Fields(cmd)[1]
		lines := []string{}
		seen := map[string]bool{}
		for file := range f.files {
			if strings.HasPrefix(file, root+"/") && !seen[file] && !f.hidden[file] {
				seen[file] = true
				lines = append(lines, file)
			}
		}
		for file := range f.links {
			if strings.HasPrefix(file, root+"/") && !seen[file] && !f.hidden[file] {
				seen[file] = true
				lines = append(lines, file)
			}
		}
		if len(lines) == 0 {
			return "", fmt.Errorf("find: no such file or directory")
		}
		out := strings.Join(lines, "\n")
		if f.findFail[root] {
			return out, fmt.Errorf("find: permission denied")
		}
		return out, nil
	case strings.HasPrefix(cmd, "readlink -f -- "):
		marker := " -- '"
		start := strings.Index(cmd, marker)
		if start < 0 {
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
		file := strings.TrimSuffix(cmd[start+len(marker):], "'")
		if resolved, ok := f.links[file]; ok {
			if resolved == "" {
				return "", fmt.Errorf("readlink: %s: No such file or directory", file)
			}
			return resolved, nil
		}
		if _, ok := f.files[file]; ok {
			return file, nil
		}
		return "", fmt.Errorf("readlink: %s: No such file or directory", file)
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

func TestResolveAllowedPath(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name        string
		path        string
		files       map[string]string
		links       map[string]string
		wantPath    string
		wantWarning string
		wantLookup  bool
	}{
		{
			name:       "regular file resolves to itself",
			path:       "/etc/nginx/nginx.conf",
			files:      map[string]string{"/etc/nginx/nginx.conf": "server {}"},
			wantPath:   "/etc/nginx/nginx.conf",
			wantLookup: true,
		},
		{
			name:       "link inside the root reads the target",
			path:       "/etc/nginx/ssl/link.pem",
			links:      map[string]string{"/etc/nginx/ssl/link.pem": "/etc/nginx/ssl/real.pem"},
			wantPath:   "/etc/nginx/ssl/real.pem",
			wantLookup: true,
		},
		{
			name:        "link escaping the root is refused",
			path:        "/etc/nginx/ssl/evil.pem",
			links:       map[string]string{"/etc/nginx/ssl/evil.pem": "/etc/shadow"},
			wantWarning: "/etc/nginx/ssl/evil.pem: resolves outside the allowlist",
			wantLookup:  true,
		},
		{
			name:       "unresolvable link falls back to the lexical path",
			path:       "/etc/nginx/ssl/missing.pem",
			links:      map[string]string{"/etc/nginx/ssl/missing.pem": ""},
			wantPath:   "/etc/nginx/ssl/missing.pem",
			wantLookup: true,
		},
		{
			name:       "empty readlink output falls back to the lexical path",
			path:       "/etc/nginx/ssl/empty.pem",
			links:      map[string]string{"/etc/nginx/ssl/empty.pem": "  "},
			wantPath:   "/etc/nginx/ssl/empty.pem",
			wantLookup: true,
		},
		{
			name: "relative path is refused before readlink",
			path: "../../etc/shadow",
		},
		{
			name: "cleaned escape is refused before readlink",
			path: "/etc/nginx/../shadow",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{files: tc.files, links: tc.links}
			got, warning := ResolveAllowedPath(ctx, runner, tc.path)
			if got != tc.wantPath {
				t.Errorf("path = %q, want %q", got, tc.wantPath)
			}
			if warning != tc.wantWarning {
				t.Errorf("warning = %q, want %q", warning, tc.wantWarning)
			}
			if lookups := countPrefix(runner.commands, "readlink -f -- "); (lookups > 0) != tc.wantLookup {
				t.Errorf("readlink commands = %d, want lookup=%v (commands %v)", lookups, tc.wantLookup, runner.commands)
			}
		})
	}
}

func TestCollectResolvesSymlinksBeforeReading(t *testing.T) {
	certPEM, _ := makeTestCert()
	runner := &fakeRunner{
		files: map[string]string{
			"/etc/nginx/conf.d/site.conf": "server { listen 80; }",
			"/etc/nginx/ssl/real.pem":     string(certPEM),
		},
		links: map[string]string{
			"/etc/nginx/ssl/link.pem":    "/etc/nginx/ssl/real.pem",
			"/etc/nginx/ssl/evil.pem":    "/etc/shadow",
			"/etc/nginx/ssl/missing.pem": "",
		},
	}

	snapshot := Collect(context.Background(), runner, testNow)

	joined := strings.Join(snapshot.Warnings, "\n")
	if !strings.Contains(joined, "/etc/nginx/ssl/evil.pem: resolves outside the allowlist") {
		t.Errorf("warnings = %v, want the outside-allowlist warning", snapshot.Warnings)
	}
	if !strings.Contains(joined, "/etc/nginx/ssl/missing.pem: unreadable") {
		t.Errorf("warnings = %v, want the unreadable warning", snapshot.Warnings)
	}
	if len(snapshot.Certificates) != 1 {
		t.Errorf("certificates = %+v, want the one real certificate", snapshot.Certificates)
	}

	readReal := false
	for _, cmd := range runner.commands {
		if strings.Contains(cmd, "/etc/shadow") {
			t.Errorf("escaping target reached the runner: %q", cmd)
		}
		if !strings.HasPrefix(cmd, "head -c ") {
			continue
		}
		if strings.Contains(cmd, "/etc/nginx/ssl/link.pem") || strings.Contains(cmd, "/etc/nginx/ssl/evil.pem") {
			t.Errorf("read a link instead of its resolved path: %q", cmd)
		}
		if strings.Contains(cmd, "/etc/nginx/ssl/real.pem") {
			readReal = true
		}
	}
	if !readReal {
		t.Errorf("commands = %v, want a read of the resolved certificate", runner.commands)
	}
}

func TestCollectResolvesReferencedCertificatePaths(t *testing.T) {
	certPEM, _ := makeTestCert()
	runner := &fakeRunner{
		files: map[string]string{
			"/etc/nginx/nginx.conf": `server { listen 443 ssl; ssl_certificate /etc/letsencrypt/live/hidden/fullchain.pem; }
server { listen 443 ssl; ssl_certificate /etc/letsencrypt/live/evil/fullchain.pem; }
server { listen 443 ssl; ssl_certificate /etc/letsencrypt/live/gone/fullchain.pem; }`,
			"/etc/letsencrypt/live/hidden/fullchain.pem": string(certPEM),
		},
		links: map[string]string{
			"/etc/letsencrypt/live/evil/fullchain.pem": "/etc/shadow",
		},
		// find(1) does not list the referenced certificates: only the nginx
		// config is discovered, so the reference loop has to read them.
		hidden: map[string]bool{
			"/etc/letsencrypt/live/hidden/fullchain.pem": true,
			"/etc/letsencrypt/live/evil/fullchain.pem":   true,
		},
	}

	snapshot := Collect(context.Background(), runner, testNow)

	if len(snapshot.Certificates) != 1 {
		t.Fatalf("certificates = %+v, want the referenced certificate", snapshot.Certificates)
	}
	if snapshot.Certificates[0].Path != "/etc/letsencrypt/live/hidden/fullchain.pem" {
		t.Errorf("cert path = %q", snapshot.Certificates[0].Path)
	}
	joined := strings.Join(snapshot.Warnings, "\n")
	for _, want := range []string{
		"/etc/letsencrypt/live/evil/fullchain.pem: resolves outside the allowlist",
		"/etc/letsencrypt/live/gone/fullchain.pem: unreadable",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings = %v, want %q", snapshot.Warnings, want)
		}
	}
	for _, cmd := range runner.commands {
		escapingTarget := strings.Contains(cmd, "/etc/shadow")
		escapingLink := strings.Contains(cmd, "/etc/letsencrypt/live/evil/fullchain.pem") && !strings.HasPrefix(cmd, "readlink -f -- ")
		if escapingTarget || escapingLink {
			t.Errorf("escaping reference reached the runner: %q", cmd)
		}
	}
}
