package ingress

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	atcingress "air-traffic-control/backend/pkg/ingress"
	"air-traffic-control/backend/pkg/plugin"
)

func TestRequirementsIsEmpty(t *testing.T) {
	var zero plugin.Requirements
	if got := New().Requirements(); !reflect.DeepEqual(got, zero) {
		t.Fatalf("Requirements() = %+v, want the zero value", got)
	}
}

func TestRead(t *testing.T) {
	p := New()
	ctx := context.Background()

	if _, err := p.Read(ctx, nil, hostFacts()); err == nil || !strings.Contains(err.Error(), "no runner available") {
		t.Fatalf("Read(nil runner) err = %v, want the no-runner error", err)
	}

	out, err := p.Read(ctx, &fakeRunner{}, hostFacts())
	if err != nil {
		t.Fatalf("Read(empty runner) err = %v", err)
	}
	snapshot, ok := out.(atcingress.Snapshot)
	if !ok {
		t.Fatalf("Read() = %T, want an ingress Snapshot", out)
	}
	// Read uses time.Now(), so only the stable warning is asserted.
	if !strings.Contains(strings.Join(snapshot.Warnings, "\n"), "no ingress configuration files found") {
		t.Errorf("warnings = %v, want the no-files warning", snapshot.Warnings)
	}
}

func TestBinaryExistsRequiresOutput(t *testing.T) {
	ctx := context.Background()

	quiet := &fakeRunner{quietBins: map[string]bool{"nginx": true}}
	if binaryExists(ctx, quiet, "nginx") {
		t.Errorf("binaryExists() = true for a successful command with empty output")
	}
	present := &fakeRunner{bins: map[string]bool{"nginx": true}}
	if !binaryExists(ctx, present, "nginx") {
		t.Errorf("binaryExists() = false for an installed binary")
	}
	// The quiet binary must not make Probe claim the proxy is present.
	if det, err := New().Probe(ctx, quiet, hostFacts()); err != nil || det.Detected {
		t.Errorf("Probe(quiet binary) = %+v err = %v, want undetected", det, err)
	}
}

func TestAllowedPathRootAndShellQuote(t *testing.T) {
	// The exact root is allowed, not only paths below it.
	if got, ok := AllowedPath("/etc/nginx"); !ok || got != "/etc/nginx" {
		t.Errorf("AllowedPath(/etc/nginx) = %q, %v; want the root itself allowed", got, ok)
	}

	cases := []struct{ in, want string }{
		{"/etc/nginx/nginx.conf", "'/etc/nginx/nginx.conf'"},
		{"a'b", `'a'\''b'`},
		{"a''b", `'a'\'''\''b'`},
	}
	for _, tc := range cases {
		if got := shellQuote(tc.in); got != tc.want {
			t.Errorf("shellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDiscoverKeepsFilesWhenFindFails(t *testing.T) {
	runner := &fakeRunner{
		files: map[string]string{
			"/etc/nginx/nginx.conf":    "server { listen 80; }",
			"/etc/traefik/traefik.yml": "entryPoints: {}",
		},
		findFail: map[string]bool{"/etc/nginx": true, "/etc/traefik": true},
	}

	got := discover(context.Background(), runner)
	want := []string{"/etc/nginx/nginx.conf", "/etc/traefik/traefik.yml"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discover() = %v, want %v", got, want)
	}
}

func TestReadFileByteCap(t *testing.T) {
	ctx := context.Background()
	file := "/etc/nginx/huge.conf"
	runner := &fakeRunner{files: map[string]string{
		file: strings.Repeat("x", atcingress.MaxFileBytes+1),
	}}

	data, warning := readFile(ctx, runner, file)
	if data != nil {
		t.Errorf("readFile() returned %d bytes over the cap, want none", len(data))
	}
	if !strings.Contains(warning, "exceeds the 1048576 byte cap") {
		t.Errorf("warning = %q, want the byte-cap warning", warning)
	}

	// Exactly at the cap is still accepted.
	runner.files[file] = strings.Repeat("x", atcingress.MaxFileBytes)
	data, warning = readFile(ctx, runner, file)
	if warning != "" || len(data) != atcingress.MaxFileBytes {
		t.Errorf("readFile() at the cap = %d bytes, warning %q; want the full file", len(data), warning)
	}
}

func TestCollectWarnsOnNginxIncludeOutsideAllowlist(t *testing.T) {
	runner := &fakeRunner{files: map[string]string{
		// A relative include resolves inside /etc/nginx and stays silent; an
		// absolute include outside every root is warned once.
		"/etc/nginx/nginx.conf": "include conf.d/site.conf;\ninclude /etc/shadow;\nserver { listen 80; }",
	}}

	snapshot := Collect(context.Background(), runner, testNow)
	joined := strings.Join(snapshot.Warnings, "\n")
	if !strings.Contains(joined, "/etc/nginx/nginx.conf: include outside allowlist ignored") {
		t.Errorf("warnings = %v, want the outside-allowlist include warning", snapshot.Warnings)
	}
	if got := strings.Count(joined, "include outside allowlist ignored"); got != 1 {
		t.Errorf("include warnings = %d, want only the outside one", got)
	}
}

func TestCollectIgnoresNonYAMLTraefikFiles(t *testing.T) {
	runner := &fakeRunner{files: map[string]string{
		// The find(1) name filter includes *.conf, but Traefik parsing is
		// YAML-only: the file is read and then skipped before any parser.
		"/etc/traefik/static.conf": "http: [unterminated",
	}}

	snapshot := Collect(context.Background(), runner, testNow)
	if len(snapshot.Routes) != 0 || len(snapshot.Warnings) != 0 {
		t.Errorf("snapshot = %+v, want a silent skip of the non-YAML file", snapshot)
	}
}

func TestCollectTraefikStaticDirectory(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"inside the allowlist", "providers:\n  file:\n    directory: /etc/traefik/dynamic\n"},
		{"no directory at all", "entryPoints:\n  web:\n    address: ':80'\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{files: map[string]string{"/etc/traefik/traefik.yml": tc.content}}
			snapshot := Collect(context.Background(), runner, testNow)
			if joined := strings.Join(snapshot.Warnings, "\n"); strings.Contains(joined, "providers.file.directory is outside the allowlist") {
				t.Errorf("warnings = %v, want no directory warning", snapshot.Warnings)
			}
		})
	}
}

func TestCollectSkipsReferencedCertAfterFileCap(t *testing.T) {
	const cert = "/etc/letsencrypt/live/late/fullchain.pem"
	certPEM, _ := makeTestCert()
	files := map[string]string{cert: string(certPEM)}
	for i := 0; i < atcingress.MaxFiles; i++ {
		files[fmt.Sprintf("/etc/nginx/conf.d/site-%03d.conf", i)] = "server { listen 80; }"
	}
	// This config is read within the cap and references a certificate that
	// find(1) does not list: the reference loop must skip it because the
	// 200-file read cap is already reached.
	files["/etc/nginx/conf.d/site-000.conf"] = "server { listen 443 ssl; ssl_certificate " + cert + "; }"
	runner := &fakeRunner{files: files, hidden: map[string]bool{cert: true}}

	Collect(context.Background(), runner, testNow)

	if reads := countPrefix(runner.commands, "head -c "); reads != atcingress.MaxFiles {
		t.Fatalf("reads = %d, want exactly the %d-file cap", reads, atcingress.MaxFiles)
	}
	for _, cmd := range runner.commands {
		if strings.HasPrefix(cmd, "head -c ") && strings.Contains(cmd, cert) {
			t.Errorf("referenced certificate was read past the cap: %q", cmd)
		}
	}
}

func TestCollectDoesNotReReadReferencedCertificate(t *testing.T) {
	certPEM, _ := makeTestCert()
	const cert = "/etc/nginx/ssl/site.pem"
	runner := &fakeRunner{files: map[string]string{
		cert:                    string(certPEM),
		"/etc/nginx/nginx.conf": "server { listen 443 ssl; ssl_certificate " + cert + "; }",
	}}

	snapshot := Collect(context.Background(), runner, testNow)
	if len(snapshot.Certificates) != 1 {
		t.Fatalf("certificates = %+v, want the one discovered certificate", snapshot.Certificates)
	}

	reads := 0
	for _, cmd := range runner.commands {
		if strings.HasPrefix(cmd, "head -c ") && strings.Contains(cmd, cert) {
			reads++
		}
	}
	if reads != 1 {
		t.Errorf("certificate reads = %d, want 1 (discovery, not the reference loop)", reads)
	}
}

func TestCollectWarnsOnMalformedCertificates(t *testing.T) {
	const refCert = "/etc/letsencrypt/live/bad/fullchain.pem"
	runner := &fakeRunner{
		files: map[string]string{
			"/etc/nginx/bad.pem":    "not a certificate",
			"/etc/nginx/nginx.conf": "server { listen 443 ssl; ssl_certificate " + refCert + "; }",
			refCert:                 "also not a certificate",
		},
		hidden: map[string]bool{refCert: true},
	}

	snapshot := Collect(context.Background(), runner, testNow)
	joined := strings.Join(snapshot.Warnings, "\n")
	for _, want := range []string{
		"/etc/nginx/bad.pem: no certificate block found",
		refCert + ": no certificate block found",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings = %v, want %q", snapshot.Warnings, want)
		}
	}
}

func makeCerts(n int) []atcingress.Certificate {
	certs := make([]atcingress.Certificate, 0, n)
	for i := 0; i < n; i++ {
		certs = append(certs, atcingress.Certificate{Path: fmt.Sprintf("/etc/letsencrypt/live/site-%04d/fullchain.pem", i)})
	}
	return certs
}

func TestCapEntries(t *testing.T) {
	cases := []struct {
		name       string
		certs      int
		routes     int
		wantCerts  int
		wantRoutes int
		wantWarn   string
	}{
		{"certificates truncated", 2001, 0, 2000, 0, "some certificates were skipped"},
		{"routes truncated after certificates", 1999, 2, 1999, 1, "some routes were skipped"},
		{"exactly the cap keeps everything", 2000, 0, 2000, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := atcingress.Snapshot{Certificates: makeCerts(tc.certs)}
			for i := 0; i < tc.routes; i++ {
				snapshot.Routes = append(snapshot.Routes, atcingress.Route{
					Proxy:      "nginx",
					SourceFile: fmt.Sprintf("/etc/nginx/site-%d.conf", i),
				})
			}

			capEntries(&snapshot)

			if len(snapshot.Certificates) != tc.wantCerts {
				t.Errorf("certificates = %d, want %d", len(snapshot.Certificates), tc.wantCerts)
			}
			if len(snapshot.Routes) != tc.wantRoutes {
				t.Errorf("routes = %d, want %d", len(snapshot.Routes), tc.wantRoutes)
			}
			joined := strings.Join(snapshot.Warnings, "\n")
			if hasCap := strings.Contains(joined, "entry cap reached (2000)"); hasCap != (tc.wantWarn != "") {
				t.Errorf("warnings = %v, cap warning present = %v, want %v", snapshot.Warnings, hasCap, tc.wantWarn != "")
			}
			if tc.wantWarn != "" && !strings.Contains(joined, tc.wantWarn) {
				t.Errorf("warnings = %v, want %q", snapshot.Warnings, tc.wantWarn)
			}
		})
	}
}
