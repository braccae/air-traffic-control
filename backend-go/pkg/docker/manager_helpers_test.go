package docker

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

// fakeResponse is one ordered canned reply. The first entry whose match is a
// substring of the command wins, so map-ordering nondeterminism never leaks
// into a test run.
type fakeResponse struct {
	match  string
	output string
	err    error
}

// fakeRunner is the offline CommandRunner seam: no Docker socket, no network,
// no root and no host binaries. It records every command it receives.
type fakeRunner struct {
	responses []fakeResponse
	calls     []string
}

func (f *fakeRunner) RunCommand(_ ssh.Config, command string) (string, error) {
	f.calls = append(f.calls, command)
	for _, r := range f.responses {
		if strings.Contains(command, r.match) {
			return r.output, r.err
		}
	}
	return "", nil
}

func TestShellQuote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "'plain'"},
		{"alpine:3.19", "'alpine:3.19'"},
		{"it's", `'it'\''s'`},
		{"two 'quotes'", `'two '\''quotes'\'''`},
		{"", "''"},
	}
	for _, tc := range cases {
		if got := shellQuote(tc.in); got != tc.want {
			t.Errorf("shellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRootlessSocketPath(t *testing.T) {
	if got, want := RootlessSocketPath(1000), "/run/user/1000/docker.sock"; got != want {
		t.Fatalf("RootlessSocketPath(1000) = %q, want %q", got, want)
	}
	if got, want := RootlessSocketPath(0), "/run/user/0/docker.sock"; got != want {
		t.Fatalf("RootlessSocketPath(0) = %q, want %q", got, want)
	}
}

func TestRootSocketOrCLICommandEscalationOrder(t *testing.T) {
	cmd := RootSocketOrCLICommand("/images/json", "images --format '{{json .}}'")
	if !strings.Contains(cmd, "curl -s --unix-socket /var/run/docker.sock http://localhost/images/json") {
		t.Fatalf("expected curl against the rootful socket, got: %s", cmd)
	}
	// Strict AGENTS.md §3 order: run0 -> sudo -> doas -> direct curl -> the same
	// chain for the CLI fallback.
	ordered := []string{
		"run0 --background=no curl",
		"sudo -n curl",
		"doas -n curl",
		"|| curl -s --unix-socket",
		"run0 --background=no docker images",
		"sudo -n docker images",
		"doas -n docker images",
		"|| docker images",
	}
	assertOrdered(t, cmd, ordered)
}

func TestUserSocketOrCLICommandEscalationOrder(t *testing.T) {
	cmd := UserSocketOrCLICommand("core", 1000, "/containers/json?all=1", "ps -a --format '{{json .}}'")
	if !strings.Contains(cmd, "curl -s --unix-socket /run/user/1000/docker.sock http://localhost/containers/json?all=1") {
		t.Fatalf("expected curl against the rootless user socket, got: %s", cmd)
	}
	ordered := []string{
		"run0 --background=no curl",
		"sudo -n curl",
		"doas -n curl",
		"run0 --background=no --user core curl",
		"sudo -n -u core curl",
		"doas -n -u core curl",
		"|| curl -s --unix-socket /run/user/1000/docker.sock",
		"run0 --background=no --user core docker ps",
		"sudo -n -u core XDG_RUNTIME_DIR=/run/user/1000 docker ps",
		"doas -n -u core XDG_RUNTIME_DIR=/run/user/1000 docker ps",
		"|| XDG_RUNTIME_DIR=/run/user/1000 docker ps",
	}
	assertOrdered(t, cmd, ordered)
}

// assertOrdered fails unless every marker occurs exactly in the given order.
func assertOrdered(t *testing.T, haystack string, markers []string) {
	t.Helper()
	last := -1
	for _, marker := range markers {
		idx := strings.Index(haystack, marker)
		if idx < 0 {
			t.Fatalf("marker %q missing from command: %s", marker, haystack)
		}
		if idx <= last {
			t.Fatalf("marker %q out of order in command: %s", marker, haystack)
		}
		last = idx
	}
}

func TestFormatDockerAPIPorts(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, ""},
		{"string is trimmed", "  8080/tcp  ", "8080/tcp"},
		{"unsupported type", 42, ""},
		{"typed map slice is not []any", []map[string]any{{"PrivatePort": 80}}, ""},
		{
			name: "api array variants, dedupe and skips",
			in: []any{
				map[string]any{"IP": "0.0.0.0", "PrivatePort": float64(80), "PublicPort": float64(8080), "Type": "tcp"},
				map[string]any{"IP": "::", "PrivatePort": float64(443), "PublicPort": float64(8443), "Type": "tcp"},
				map[string]any{"PrivatePort": float64(5432), "PublicPort": float64(15432)},
				map[string]any{"PrivatePort": float64(9000), "Type": "udp"},
				map[string]any{"IP": "127.0.0.1", "PrivatePort": float64(80), "PublicPort": float64(8080), "Type": "tcp"},
				map[string]any{"IP": "0.0.0.0", "PrivatePort": float64(80), "PublicPort": float64(8080), "Type": "tcp"},
				"not-a-map",
				map[string]any{"PrivatePort": float64(0)},
			},
			want: "0.0.0.0:8080->80/tcp, :::8443->443/tcp, 15432->5432/tcp, 9000/udp, 127.0.0.1:8080->80/tcp",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatDockerAPIPorts(tc.in); got != tc.want {
				t.Fatalf("formatDockerAPIPorts() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestToInt(t *testing.T) {
	cases := []struct {
		in   any
		want int
	}{
		{float64(80.9), 80},
		{int(5432), 5432},
		{"8080", 8080},
		{" 42 ", 42},
		{"abc", 0},
		{"", 0},
		{nil, 0},
		{true, 0},
	}
	for _, tc := range cases {
		if got := toInt(tc.in); got != tc.want {
			t.Errorf("toInt(%#v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestFormatImageBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, ""},
		{-1, ""},
		{999, "999B"},
		{1000, "1.0kB"},
		{1500, "1.5kB"},
		{1_000_000, "1.0MB"},
		{7_300_000, "7.3MB"},
		{1_000_000_000, "1.00GB"},
		{2_500_000_000, "2.50GB"},
	}
	for _, tc := range cases {
		if got := formatImageBytes(tc.in); got != tc.want {
			t.Errorf("formatImageBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatLabelsMap(t *testing.T) {
	if got := formatLabelsMap(nil); got != "" {
		t.Errorf("formatLabelsMap(nil) = %q, want empty", got)
	}
	if got := formatLabelsMap(map[string]string{}); got != "" {
		t.Errorf("formatLabelsMap(empty) = %q, want empty", got)
	}
	got := formatLabelsMap(map[string]string{"z": "last", "a": "first", "m": "mid"})
	if want := "a=first,m=mid,z=last"; got != want {
		t.Errorf("formatLabelsMap() = %q, want sorted %q", got, want)
	}
}

func TestIsPodmanVersionJSON(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{`{"Platform":{"Name":"Podman Engine"}}`, true},
		{"Libpod", true},
		{"PODMAN", true},
		{`{"Platform":{"Name":"Docker Engine - Community"}}`, false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsPodmanVersionJSON(tc.in); got != tc.want {
			t.Errorf("IsPodmanVersionJSON(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParseVersionJSON(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		valid   bool
		version string
	}{
		{"empty", "", false, ""},
		{"whitespace", "  \n\t ", false, ""},
		{"podman text", "podman version 5.2.0", false, ""},
		{"podman platform", `{"Platform":{"Name":"Podman Engine"},"Version":"5.2.0"}`, false, ""},
		{"libpod component", `{"Components":[{"Name":"Libpod","Version":"5.2.0"}]}`, false, ""},
		{"version field", `{"Version":"27.3.1","ApiVersion":"1.47"}`, true, "27.3.1"},
		{"component version", `{"Components":[{"Name":"Engine","Version":"26.1.0"}]}`, true, "26.1.0"},
		{"api version", `{"ApiVersion":"1.45"}`, true, "1.45"},
		{"empty object", `{}`, false, ""},
		{"malformed json", `{"Version":`, false, ""},
		{"plain text", "  27.3.1 \n", true, "27.3.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			valid, version := ParseVersionJSON(tc.raw)
			if valid != tc.valid || version != tc.version {
				t.Fatalf("ParseVersionJSON(%q) = (%v, %q), want (%v, %q)", tc.raw, valid, version, tc.valid, tc.version)
			}
		})
	}
}

func TestParseContainerLinesJSONRecords(t *testing.T) {
	out := strings.Join([]string{
		`{"ID":"a1b2c3d4e5f6aabbcc","Names":"/web","Image":"nginx:latest","State":"running","Ports":[{"PrivatePort":80,"Type":"tcp"}],"Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web","com.docker.compose.project.config_files":"/srv/shop/compose.yml"}}`,
		`{"Id":"ffeeddccbbaa99887766","Names":["/db"],"Image":"postgres:15","Status":"Up 5 minutes","Ports":"5432/tcp","Labels":"com.docker.compose.project=shop,com.docker.compose.service=db"}`,
		`{"ID":"","Id":"","Names":"","Image":"ghost"}`,
		`not-json`,
		``,
		`{"ID":"broken`,
	}, "\n")

	containers := parseContainerLines(out, "core", 1000)
	if len(containers) != 2 {
		t.Fatalf("expected 2 containers, got %d: %+v", len(containers), containers)
	}

	web := containers[0]
	if web.ID != "a1b2c3d4e5f6" || web.Name != "web" || web.Status != "running" || web.Ports != "80/tcp" {
		t.Errorf("unexpected web container: %+v", web)
	}
	if web.ComposeProject != "shop" || web.ComposeService != "web" || web.ComposeConfigFiles != "/srv/shop/compose.yml" {
		t.Errorf("expected map labels extracted, got %+v", web)
	}
	if !web.Rootless || web.User != "core" || web.UID != 1000 {
		t.Errorf("expected rootless ownership, got %+v", web)
	}

	db := containers[1]
	if db.ID != "ffeeddccbbaa" || db.Name != "db" || db.Status != "Up 5 minutes" || db.Ports != "5432/tcp" {
		t.Errorf("unexpected db container: %+v", db)
	}
	if db.ComposeProject != "shop" || db.ComposeService != "db" || db.ComposeConfigFiles != "" {
		t.Errorf("expected string labels parsed, got %+v", db)
	}
}

func TestParseContainerLinesFiltersPauseAndInfra(t *testing.T) {
	out := strings.Join([]string{
		`{"ID":"pause0000001","Names":"/k8s_POD_coredns","Image":"registry.k8s.io/pause:3.9","State":"running"}`,
		`{"ID":"infra0000001","Names":"/worker-infra","Image":"busybox","State":"running"}`,
		`{"ID":"real00000001","Names":"/web","Image":"nginx:latest","State":"running","Status":"Up 2 hours","Ports":[{"PrivatePort":80,"Type":"tcp"}],"Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web"}}`,
	}, "\n")

	containers := parseContainerLines(out, "root", 0)
	if len(containers) != 1 {
		t.Fatalf("expected only the real container, got %d: %+v", len(containers), containers)
	}
	got := containers[0]
	if got.ID != "real00000001" || got.Name != "web" || got.Image != "nginx:latest" ||
		got.Status != "Up 2 hours" || got.Ports != "80/tcp" ||
		got.ComposeProject != "shop" || got.ComposeService != "web" {
		t.Errorf("unexpected real container: %+v", got)
	}
}

func TestParseDockerContainersJSONFiltersPauseAndInfra(t *testing.T) {
	t.Run("api array", func(t *testing.T) {
		out := `[
			{"Id":"pause0000001","Names":["/k8s_POD_pause"],"Image":"registry.k8s.io/pause:3.9"},
			{"Id":"infra0000001","Names":["/worker-infra"],"Image":"busybox"},
			{"Id":"real00000001","Names":["/web"],"Image":"nginx:latest"}
		]`
		containers := ParseDockerContainersJSON(out, "root", 0)
		if len(containers) != 1 || containers[0].Name != "web" {
			t.Fatalf("expected only the real container, got %+v", containers)
		}
	})

	t.Run("delimited lines", func(t *testing.T) {
		out := strings.Join([]string{
			"pause0000001::: k8s_POD_pause ::: registry.k8s.io/pause:3.9 ::: running",
			"infra0000001::: worker-infra ::: busybox ::: running",
			"real00000001::: web ::: nginx:latest ::: running",
		}, "\n")
		containers := parseContainerLines(out, "root", 0)
		if len(containers) != 1 || containers[0].Name != "web" {
			t.Fatalf("expected only the real container, got %+v", containers)
		}
	})
}

func TestParseContainerLinesDelimitedRecords(t *testing.T) {
	out := strings.Join([]string{
		"abc123def456789::: /web ::: nginx:latest ::: Up 2 hours ::: shop ::: web ::: /srv/shop/compose.yml",
		"short:::only-two",
		":::noname:::image:::status",
		"id1:::pause-one:::image:::status",
		"id2:::real:::pause-image:::status",
		"id3:::real2:::image:::status",
		"{{.ID}}:::template:::image:::status",
	}, "\n")

	containers := parseContainerLines(out, "root", 0)
	if len(containers) != 2 {
		t.Fatalf("expected 2 containers, got %d: %+v", len(containers), containers)
	}
	first := containers[0]
	if first.ID != "abc123def456" || first.Name != "web" || first.Image != "nginx:latest" || first.Status != "Up 2 hours" {
		t.Errorf("unexpected first container: %+v", first)
	}
	if first.ComposeProject != "shop" || first.ComposeService != "web" || first.ComposeConfigFiles != "/srv/shop/compose.yml" {
		t.Errorf("expected compose fields from parts 5-7, got %+v", first)
	}
	if first.Rootless {
		t.Errorf("expected rootful container, got %+v", first)
	}
	if second := containers[1]; second.ID != "id3" || second.Name != "real2" || second.ComposeProject != "" {
		t.Errorf("unexpected second container: %+v", second)
	}
}
