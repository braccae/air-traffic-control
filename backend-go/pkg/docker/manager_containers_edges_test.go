package docker

import "testing"

// TestParseDockerContainersJSONSkipsNamelessEntries covers the API-array entry
// that has neither an Id/ID nor a usable Names value.
func TestParseDockerContainersJSONSkipsNamelessEntries(t *testing.T) {
	out := `[
		{"Image":"nameless"},
		{"Id":"real00000001","Names":["/web"],"Image":"nginx:latest"}
	]`
	containers := ParseDockerContainersJSON(out, "root", 0)
	if len(containers) != 1 || containers[0].Name != "web" {
		t.Fatalf("expected only the named container, got %+v", containers)
	}
}

// TestParseContainerLinesStringLabelsConfigFiles covers the string-form Labels
// branch for com.docker.compose.project.config_files (CLI output emits a
// comma-separated k=v string rather than the API's label map).
func TestParseContainerLinesStringLabelsConfigFiles(t *testing.T) {
	out := `{"ID":"abc123456789","Names":"/web","Image":"nginx:latest","Labels":"com.docker.compose.project=shop,com.docker.compose.service=web,com.docker.compose.project.config_files=/srv/shop/compose.yml"}`
	containers := parseContainerLines(out, "root", 0)
	if len(containers) != 1 {
		t.Fatalf("expected one container, got %+v", containers)
	}
	got := containers[0]
	if got.ComposeProject != "shop" || got.ComposeService != "web" || got.ComposeConfigFiles != "/srv/shop/compose.yml" {
		t.Fatalf("expected string labels parsed, got %+v", got)
	}
}
