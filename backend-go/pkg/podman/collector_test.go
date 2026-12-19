package podman

import (
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/types"
)

func TestFormatBytesShort(t *testing.T) {
	cases := []struct {
		in   uint64
		want string
	}{
		{0, "0B"},
		{999, "999B"},
		{1000, "1.0kB"},
		{12345, "12.3kB"},
		{1000 * 1000, "1.0MB"},
		{1500000, "1.5MB"},
		{1000 * 1000 * 1000, "1.00GB"},
		{2500000000, "2.50GB"},
	}
	for _, tc := range cases {
		if got := formatBytesShort(tc.in); got != tc.want {
			t.Errorf("formatBytesShort(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseStatsJSON_EmptyAndNull(t *testing.T) {
	for _, in := range []string{"", "  ", "null"} {
		stats, err := ParseStatsJSON(in)
		if err != nil {
			t.Fatalf("ParseStatsJSON(%q) returned error: %v", in, err)
		}
		if len(stats) != 0 {
			t.Errorf("ParseStatsJSON(%q) = %v, want empty map", in, stats)
		}
	}
}

func TestParseStatsJSON_CLIArrayFallbacks(t *testing.T) {
	out := `[
		{"id":"abcdef1234567890","name":"web","cpu_percent":"1.50%","mem_usage":"10MiB / 1GiB","mem_percent":"0.10%"},
		{"ID":"upper-id","Name":"upper","CPUPerc":"2.00%","MemUsage":"20MiB","MemPerc":"0.20%"},
		{"Id":"alt-id","CPU":"3.00%","Memory":"30MiB"},
		{"id":"only-id"},
		{"ID":"caps-id","Name":"CapsName","CPU":"5.00%"}
	]`

	stats, err := ParseStatsJSON(out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	web, ok := stats["abcdef1234567890"]
	if !ok {
		t.Fatalf("expected full id key for web, got %v", stats)
	}
	if web.CPUPerc != "1.50%" || web.MemUsage != "10MiB" || web.MemPerc != "0.10%" {
		t.Errorf("unexpected web stats: %+v", web)
	}
	if short, ok := stats["abcdef123456"]; !ok || short.Name != "web" {
		t.Errorf("expected 12-char short id key to map to web, got %+v (ok=%v)", short, ok)
	}

	upper := stats["upper-id"]
	if upper.Name != "upper" || upper.CPUPerc != "2.00%" || upper.MemUsage != "20MiB" || upper.MemPerc != "0.20%" {
		t.Errorf("unexpected uppercase-key stats: %+v", upper)
	}

	alt := stats["alt-id"]
	if alt.CPUPerc != "3.00%" || alt.MemUsage != "30MiB" {
		t.Errorf("unexpected alt-key stats: %+v", alt)
	}

	onlyID := stats["only-id"]
	if onlyID.ID != "only-id" || onlyID.CPUPerc != "" || onlyID.MemUsage != "" {
		t.Errorf("unexpected id-only stats: %+v", onlyID)
	}

	caps := stats["caps-id"]
	if caps.Name != "CapsName" || caps.CPUPerc != "5.00%" {
		t.Errorf("expected Name fallback to uppercase Name field, got %+v", caps)
	}
	if _, ok := stats["CapsName"]; ok {
		t.Errorf("stats must only be keyed by raw Name field, not the uppercase fallback")
	}
}

func TestParseStatsJSON_SocketEnvelope(t *testing.T) {
	out := `{"Error":null,"Stats":[
		{"ContainerID":"e377a55482d2c038d414d9eec7b89b52","Name":"caddy","CPU":0.18,"MemUsage":182583296,"MemPerc":0.56},
		{"ContainerID":"shortid","Name":"","CPU":0,"AvgCPU":1.25,"MemUsage":0,"MemPerc":0}
	]}`

	stats, err := ParseStatsJSON(out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	caddy := stats["e377a55482d2c038d414d9eec7b89b52"]
	if caddy.CPUPerc != "0.18%" || caddy.MemUsage != "182.6MB" || caddy.MemPerc != "0.56%" {
		t.Errorf("unexpected socket stats: %+v", caddy)
	}
	if _, ok := stats["e377a55482d2"]; !ok {
		t.Errorf("expected 12-char short id key in socket stats, got %v", stats)
	}
	if _, ok := stats["caddy"]; !ok {
		t.Errorf("expected name key in socket stats, got %v", stats)
	}

	fallback := stats["shortid"]
	if fallback.CPUPerc != "1.25%" || fallback.MemUsage != "" || fallback.MemPerc != "0.00%" {
		t.Errorf("expected AvgCPU fallback and empty memory, got %+v", fallback)
	}
	if _, ok := stats[""]; ok {
		t.Errorf("empty container name must not be used as a map key")
	}
}

func TestParseStatsJSON_InvalidJSON(t *testing.T) {
	if _, err := ParseStatsJSON(`{"Stats": [}`); err == nil || !strings.Contains(err.Error(), "failed to parse socket stats json") {
		t.Errorf("expected socket parse error, got %v", err)
	}
	if _, err := ParseStatsJSON(`[{"id":`); err == nil || !strings.Contains(err.Error(), "failed to parse stats json") {
		t.Errorf("expected CLI parse error, got %v", err)
	}
}

func TestEnrichContainersWithStats(t *testing.T) {
	containers := []types.PodmanContainer{
		{ID: "0123456789abcdef", Name: "full-id", CPU: "keep-cpu", Memory: "keep-mem"},
		{ID: "fedcba9876543210", Name: "short-id"},
		{ID: "unknown", Name: "by-name"},
		{ID: "unknown2", Name: "no-stats"},
	}
	stats := map[string]ContainerStats{
		"0123456789abcdef": {CPUPerc: "", MemUsage: ""},
		"fedcba987654":     {CPUPerc: "2.00%", MemUsage: "20MiB"},
		"by-name":          {CPUPerc: "3.00%", MemUsage: "30MiB"},
	}

	EnrichContainersWithStats(containers, stats)

	if containers[0].CPU != "keep-cpu" || containers[0].Memory != "keep-mem" {
		t.Errorf("empty stat fields must not overwrite existing values, got %+v", containers[0])
	}
	if containers[1].CPU != "2.00%" || containers[1].Memory != "20MiB" {
		t.Errorf("expected short id match, got %+v", containers[1])
	}
	if containers[2].CPU != "3.00%" || containers[2].Memory != "30MiB" {
		t.Errorf("expected name match, got %+v", containers[2])
	}
	if containers[3].CPU != "" || containers[3].Memory != "" {
		t.Errorf("expected unmatched container to stay empty, got %+v", containers[3])
	}
}

func TestCollectStats_CommandSelectionAndErrors(t *testing.T) {
	var cmds []string
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "failing-user") {
			return "", fmt.Errorf("boom")
		}
		return `[{"id":"abc","name":"web","cpu_percent":"1.00%","mem_usage":"1MiB","mem_percent":"0.01%"}]`, nil
	}}
	mgr := NewManager(runner, ssh.Config{Host: "localhost", Port: 22, User: "root"})

	if _, err := mgr.CollectStats("root", 0); err != nil {
		t.Fatalf("unexpected root stats error: %v", err)
	}
	if !strings.Contains(cmds[0], "/run/podman/podman.sock") {
		t.Errorf("expected rootful socket command for root, got %q", cmds[0])
	}

	if _, err := mgr.CollectStats("deployer", 1000); err != nil {
		t.Fatalf("unexpected user stats error: %v", err)
	}
	if !strings.Contains(cmds[1], "/run/user/1000/podman/podman.sock") {
		t.Errorf("expected rootless socket command for uid 1000, got %q", cmds[1])
	}

	if _, err := mgr.CollectStats("failing-user", 1001); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected runner error to propagate, got %v", err)
	}
}
