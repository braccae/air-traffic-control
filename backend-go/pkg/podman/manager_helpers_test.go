package podman

import (
	"math"
	"testing"

	"air-traffic-control/backend/pkg/types"
)

func TestParseMemStringToBytes(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"1024", 1024},
		{"1.5 GiB", 1.5 * 1024 * 1024 * 1024},
		{"512MiB", 512 * 1024 * 1024},
		{"10 kB", 10 * 1024},
		{"42 B", 42},
		{"2g", 2 * 1024 * 1024 * 1024},
		{"123 MB / 1 GB", 123 * 1024 * 1024},
		{"  ", 0},
		{"garbage", 0},
	}
	for _, tc := range cases {
		if got := parseMemStringToBytes(tc.in); math.Abs(got-tc.want) > 0.001 {
			t.Errorf("parseMemStringToBytes(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestComputePodTotals(t *testing.T) {
	cases := []struct {
		name    string
		in      []types.PodmanContainer
		wantCPU string
		wantMem string
	}{
		{
			name: "sums cpu and memory across containers",
			in: []types.PodmanContainer{
				{CPU: "1.5%", Memory: "1 GiB"},
				{CPU: "2.25", Memory: "512 MiB"},
				{CPU: "bad", Memory: "bad"},
			},
			wantCPU: "3.75%",
			wantMem: "1.50 GiB",
		},
		{
			name:    "mib branch",
			in:      []types.PodmanContainer{{Memory: "1.5 MiB"}},
			wantMem: "1.5 MiB",
		},
		{
			name:    "kib branch",
			in:      []types.PodmanContainer{{Memory: "10 KiB"}},
			wantMem: "10 KiB",
		},
		{
			name:    "bytes branch",
			in:      []types.PodmanContainer{{Memory: "500 B"}},
			wantMem: "500 B",
		},
		{
			name: "empty when nothing parses",
			in:   []types.PodmanContainer{{CPU: "n/a", Memory: ""}},
		},
		{
			name: "no containers",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cpu, mem := computePodTotals(tc.in)
			if cpu != tc.wantCPU || mem != tc.wantMem {
				t.Errorf("computePodTotals() = (%q, %q), want (%q, %q)", cpu, mem, tc.wantCPU, tc.wantMem)
			}
		})
	}
}

func TestMatchesPod(t *testing.T) {
	cases := []struct {
		name string
		c    types.PodmanContainer
		p    types.PodmanPod
		want bool
	}{
		{"pod id equals pod id", types.PodmanContainer{PodID: "p1"}, types.PodmanPod{ID: "p1"}, true},
		{"pod id equals pod name", types.PodmanContainer{PodID: "media"}, types.PodmanPod{Name: "media"}, true},
		{"pod id has pod id prefix", types.PodmanContainer{PodID: "abcdef123456"}, types.PodmanPod{ID: "abcdef"}, true},
		{"pod id is prefix of pod id", types.PodmanContainer{PodID: "abc"}, types.PodmanPod{ID: "abcdef"}, true},
		{"pod name equals pod name", types.PodmanContainer{PodName: "media"}, types.PodmanPod{Name: "media"}, true},
		{"pod name equals pod id", types.PodmanContainer{PodName: "p1"}, types.PodmanPod{ID: "p1"}, true},
		{"pod prefix is stripped from both sides", types.PodmanContainer{PodName: "pod:media"}, types.PodmanPod{Name: "pod:media"}, true},
		{"no identifiers", types.PodmanContainer{}, types.PodmanPod{ID: "p1", Name: "media"}, false},
		{"mismatch", types.PodmanContainer{PodID: "x", PodName: "y"}, types.PodmanPod{ID: "p1", Name: "media"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesPod(tc.c, tc.p); got != tc.want {
				t.Errorf("matchesPod(%+v, %+v) = %v, want %v", tc.c, tc.p, got, tc.want)
			}
		})
	}
}

func TestFormatLibpodPorts(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"plain string", " 8080:80/tcp ", "8080:80/tcp"},
		{"nil", nil, ""},
		{"unsupported type", 42, ""},
		{"empty slice", []any{}, ""},
		{
			name: "libpod map with host ip",
			in:   []any{map[string]any{"host_ip": "127.0.0.1", "host_port": 8080, "container_port": 80, "protocol": "tcp"}},
			want: "127.0.0.1:8080->80/tcp",
		},
		{
			name: "docker style keys and default protocol",
			in:   []any{map[string]any{"HostIP": "0.0.0.0", "PublicPort": 443, "PrivatePort": 443}},
			want: "0.0.0.0:443->443/tcp",
		},
		{
			name: "host port only",
			in:   []any{map[string]any{"host_port": 9000}},
			want: "9000/tcp",
		},
		{
			name: "container port only",
			in:   []any{map[string]any{"container_port": 53, "protocol": "udp"}},
			want: "53/udp",
		},
		{
			name: "string port values",
			in:   []any{map[string]any{"host_port": "8080", "container_port": "80"}},
			want: "8080->80/tcp",
		},
		{
			name: "duplicates and empty entries are dropped",
			in: []any{
				map[string]any{"host_port": 80, "container_port": 80},
				map[string]any{"host_port": 80, "container_port": 80},
				"80->80/tcp",
				" 80->80/tcp ",
				"",
				123,
				map[string]any{},
			},
			want: "80->80/tcp",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatLibpodPorts(tc.in); got != tc.want {
				t.Errorf("FormatLibpodPorts(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFirstStrAndFirstInt(t *testing.T) {
	m := map[string]any{
		"empty":   "  ",
		"number":  7,
		"alias":   "value",
		"count":   float64(3),
		"int":     4,
		"strnum":  "5",
		"bad":     "not-a-number",
		"zero":    0,
		"strzero": "0",
	}
	if got := firstStr(m, "missing", "empty", "number", "alias"); got != "value" {
		t.Errorf("firstStr() = %q, want value", got)
	}
	if got := firstStr(m, "missing"); got != "" {
		t.Errorf("firstStr() on missing keys = %q, want empty", got)
	}
	if got := firstInt(m, "missing", "zero", "count"); got != 3 {
		t.Errorf("firstInt() float = %d, want 3", got)
	}
	if got := firstInt(m, "int"); got != 4 {
		t.Errorf("firstInt() int = %d, want 4", got)
	}
	if got := firstInt(m, "strnum"); got != 5 {
		t.Errorf("firstInt() string = %d, want 5", got)
	}
	if got := firstInt(m, "bad", "strzero"); got != 0 {
		t.Errorf("firstInt() invalid/zero = %d, want 0", got)
	}
}
