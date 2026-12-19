package readonlyapi

import (
	"encoding/json"
	"testing"
)

// These tests pin the edge branches of the pure container parsers with literal
// command/API output fixtures; no host or runner is involved.

func TestParseStatsJSONEdgeCases(t *testing.T) {
	if got := parseStatsJSON(""); len(got) != 0 {
		t.Fatalf("empty stats = %v", got)
	}
	// Libpod socket envelope with no Stats entries: parsed but empty.
	if got := parseStatsJSON(`{"Error":null,"Stats":[]}`); len(got) != 0 {
		t.Fatalf("empty socket stats = %v", got)
	}
	// Malformed JSON array and a non-array scalar both yield no entries.
	for _, raw := range []string{`[not json`, `42`} {
		if got := parseStatsJSON(raw); len(got) != 0 {
			t.Fatalf("parseStatsJSON(%q) = %v", raw, got)
		}
	}
	// Numeric cpu_percent goes through firstString's float64 branch.
	got := parseStatsJSON(`[{"ID":"abc","cpu_percent":0.5,"mem_usage":"1MiB / 2MiB"}]`)
	if got["abc"].CPU != "0.5" || got["abc"].Memory != "1MiB" {
		t.Fatalf("numeric stats = %+v", got)
	}
}

func TestRawPodmanContainerAccessors(t *testing.T) {
	empty := rawPodmanContainer{}
	if empty.id() != "" || empty.name() != "" {
		t.Fatalf("empty accessors = (%q, %q)", empty.id(), empty.name())
	}
	if got := (rawPodmanContainer{IDUpper: "UPPER"}).id(); got != "UPPER" {
		t.Fatalf("IDUpper = %q", got)
	}
	if got := (rawPodmanContainer{IDLower: "lower"}).id(); got != "lower" {
		t.Fatalf("IDLower = %q", got)
	}
	if got := (rawPodmanContainer{Names: "web"}).name(); got != "web" {
		t.Fatalf("string name = %q", got)
	}
	if got := (rawPodmanContainer{ID: "id", Names: []interface{}{}}).name(); got != "id" {
		t.Fatalf("name fallback = %q", got)
	}
}

func TestParseRootContainersEdgeCases(t *testing.T) {
	for _, raw := range []string{"", "not-json", `[not json`} {
		if got := parseRootContainers(raw, nil); len(got) != 0 {
			t.Fatalf("parseRootContainers(%q) = %v", raw, got)
		}
	}

	raw := `[
		{"Id":"","Names":["no-image"],"State":"running"},
		{"Id":"iiiiiiiiiiiiiiii","Names":["odd"],"State":"running","Status":"weird"},
		{"Id":"jjjjjjjjjjjjjjjj","Names":["blank"]},
		{"Id":"kkkkkkkkkkkkkkkk","Names":["stats-by-name"],"Status":"Up 1 minute",
		 "Labels":{"com.docker.compose.project":"proj","com.docker.compose.service":"svc","com.docker.compose.project.config_files":"/srv/x.yaml"}},
		{"Id":"llllllllllllllll","Names":["podman-labels"],"Labels":{"io.podman.compose.project":"pproj"}}
	]`
	stats := map[string]statEntry{"stats-by-name": {CPU: "3.00%", Memory: "64 MiB"}}
	got := parseRootContainers(raw, stats)
	if len(got) != 5 {
		t.Fatalf("containers = %d, want 5: %+v", len(got), got)
	}
	if got[0].Image != "no-image:latest" || got[0].Status != "running" {
		t.Errorf("state-only container = %+v", got[0])
	}
	if got[1].Status != "running (weird)" {
		t.Errorf("combined status = %q", got[1].Status)
	}
	if got[2].Status != "Running" {
		t.Errorf("default status = %q", got[2].Status)
	}
	if got[3].CPU != "3.00%" || got[3].Memory != "64 MiB" ||
		got[3].ComposeProject != "proj" || got[3].ComposeService != "svc" || got[3].ComposeConfigFiles != "/srv/x.yaml" {
		t.Errorf("stats/labels container = %+v", got[3])
	}
	if got[4].ComposeProject != "pproj" {
		t.Errorf("podman compose fallback = %+v", got[4])
	}
}

func TestParseRootPodsEdgeCases(t *testing.T) {
	for _, raw := range []string{"", "nope", `[bad`} {
		if got := parseRootPods(raw, "n1.ts.net"); len(got) != 0 {
			t.Fatalf("parseRootPods(%q) = %v", raw, got)
		}
	}

	pods := parseRootPods(`[
		{"Status":"Running"},
		{"Id":"id-only","Ports":[{"container_port":80,"protocol":"tcp"}]}
	]`, "n1.ts.net")
	if len(pods) != 2 {
		t.Fatalf("pods = %+v", pods)
	}
	if pods[0].Name != "pod: system-pod" || pods[0].ID != "system-pod" || pods[0].Ports != "Host: n1.ts.net" {
		t.Errorf("default pod = %+v", pods[0])
	}
	if pods[1].Name != "pod: id-only" || pods[1].Ports != "80/tcp" {
		t.Errorf("ports pod = %+v", pods[1])
	}
}

func TestSeparatePodsAndStandaloneEdgeCases(t *testing.T) {
	existing := []podItem{
		{}, // empty ID/Name and nil Containers exercise the guard branches
		{ID: "pod-abcdef", Name: "plain"},
		{ID: "named-id", Name: "app"},
		{ID: "totals", Name: "pod: totals"},
	}
	containers := []containerItem{
		{ID: "c1", Name: "one", PodID: "pod-abc"},      // matches by id prefix
		{ID: "c2", Name: "two", PodName: "app"},        // matches by direct name key
		{ID: "c3", Name: "three", PodName: "pod: app"}, // matches by normalized name
		{ID: "c4", Name: "four", PodID: "new-pod", CPU: "1.5", Memory: "512 MiB"},
		{ID: "c4", Name: "four", PodID: "new-pod"}, // duplicate is ignored
		{ID: "c5", Name: "five", PodID: "totals", CPU: "2.5%", Memory: "1 GiB", Status: "running"},
	}
	standalone, pods := separatePodsAndStandalone(containers, existing)
	if len(standalone) != 0 {
		t.Fatalf("standalone = %+v", standalone)
	}

	byID := map[string]podItem{}
	for _, p := range pods {
		byID[p.ID] = p
	}
	if got := byID["pod-abcdef"]; len(got.Containers) != 1 || got.Containers[0].ID != "c1" {
		t.Errorf("id-prefix pod = %+v", got)
	}
	if got := byID["named-id"]; len(got.Containers) != 2 {
		t.Errorf("name-matched pod = %+v", got)
	}
	created := byID["new-pod"]
	if created.Name != "pod: new-pod" || created.User != "root" || created.Ports != "Host Mesh" {
		t.Errorf("created pod = %+v", created)
	}
	if len(created.Containers) != 1 {
		t.Errorf("duplicate container must be dropped: %+v", created.Containers)
	}
	if totals := byID["totals"]; totals.TotalCPU != "2.50%" || totals.TotalRam != "1.00 GiB" {
		t.Errorf("totals = %+v", totals)
	}
}

func TestCalculatePodTotalsUnits(t *testing.T) {
	cases := []struct{ mem, want string }{
		{"512 MiB", "512.0 MiB"},
		{"900 kB", "900 KiB"},
		{"12 B", "12 B"},
		{"- {}", ""},
	}
	for _, c := range cases {
		if _, ram := calculatePodTotals([]containerItem{{Memory: c.mem}}); ram != c.want {
			t.Errorf("calculatePodTotals(%q) ram = %q, want %q", c.mem, ram, c.want)
		}
	}
	if got := parseMemoryStringToBytes("1.2.3 GiB"); got != 0 {
		t.Errorf("malformed number = %v, want 0", got)
	}
	if got := parseMemoryStringToBytes("42"); got != 42 {
		t.Errorf("unitless = %v, want 42", got)
	}
}

func TestParseDockerPsOutputEdgeCases(t *testing.T) {
	// Podman emulating the docker CLI must not be reported as Docker.
	if has, c := parseDockerPsOutput("[]", `{"Version":"4.9","Platform":{"Name":"Podman"}}`); has || len(c) != 0 {
		t.Fatalf("podman emulation = (%v, %+v)", has, c)
	}
	// Empty CLI check: Docker presence is inferred from the raw output.
	has, c := parseDockerPsOutput(`[{"Id":"aaaaaaaaaaaaaaaa","Names":["/x"],"Image":"","Status":""}]`, "")
	if !has || len(c) != 1 {
		t.Fatalf("socket parse = (%v, %+v)", has, c)
	}
	if c[0].Image != "docker/image:latest" || c[0].Status != "Running" {
		t.Fatalf("docker fallbacks = %+v", c[0])
	}
}

func TestParseIdentitiesLingerWithoutSubuid(t *testing.T) {
	ids := parseIdentities(
		"svc:x:1200:1200::/srv:/sbin/nologin\ncore:x:1000:1000::/home/core:/bin/bash\n",
		"", "svc\n",
	)
	if len(ids) != 2 {
		t.Fatalf("identities = %+v", ids)
	}
	if ids[0].User != "core" || ids[0].RolesGroups != "wheel, sudo, systemd-journal" {
		t.Errorf("core identity = %+v", ids[0])
	}
	if ids[1].User != "svc" || ids[1].LingerSubUID != "Linger: Enabled (uid)" || ids[1].AuthMechanism != "/sbin/nologin" {
		t.Errorf("svc identity = %+v", ids[1])
	}
}

func TestContainersEnvelopeHelpers(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null")} {
		if got := string(orEmptyArray(raw)); got != "[]" {
			t.Errorf("orEmptyArray(%q) = %q", raw, got)
		}
	}
	if got := string(concatJSONArrays(nil, nil)); got != "[]" {
		t.Errorf("concatJSONArrays(nil, nil) = %q", got)
	}
}
