package hostcache

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

func TestParseOSRelease(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{
			name: "quoted pretty name",
			data: "NAME=\"Fedora Linux\"\nVERSION=\"41 (Workstation Edition)\"\nID=fedora\nPRETTY_NAME=\"Fedora Linux 41 (Workstation Edition)\"\n",
			want: "Fedora Linux 41 (Workstation Edition)",
		},
		{
			name: "unquoted pretty name",
			data: "NAME=Debian\nPRETTY_NAME=Debian GNU/Linux 12\n",
			want: "Debian GNU/Linux 12",
		},
		{
			name: "name and version id fallback",
			data: "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\n",
			want: "Ubuntu 24.04",
		},
		{
			name: "name only",
			data: "NAME=\"Alpine Linux\"\n",
			want: "Alpine Linux",
		},
		{
			name: "empty pretty name falls back to name",
			data: "PRETTY_NAME=\"\"\nNAME=Arch\n",
			want: "Arch",
		},
		{
			name: "empty input",
			data: "",
			want: "",
		},
		{
			name: "garbage input",
			data: "not an os-release file\n\x00\x01binary junk\n",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseOSRelease([]byte(tt.data)); got != tt.want {
				t.Errorf("parseOSRelease(%q) = %q, want %q", tt.data, got, tt.want)
			}
		})
	}
}

func TestParseCpuInfo(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		want     string
		fallback bool
	}{
		{
			name: "model name line",
			data: "processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD Ryzen 9 5950X 16-Core Processor\ncpu MHz\t\t: 3400.000\n",
			want: "AMD Ryzen 9 5950X 16-Core Processor",
		},
		{
			name: "mixed case key",
			data: "Processor: 0\nModel Name : Intel(R) Core(TM) i7-9750H CPU @ 2.60GHz\n",
			want: "Intel(R) Core(TM) i7-9750H CPU @ 2.60GHz",
		},
		{
			name: "upper case key",
			data: "MODEL NAME: Apple M2\n",
			want: "Apple M2",
		},
		{
			name:     "no model line",
			data:     "processor\t: 0\nvendor_id\t: GenuineIntel\nflags\t\t: fpu vme de\n",
			fallback: true,
		},
		{
			name:     "empty model value",
			data:     "model name\t: \n",
			fallback: true,
		},
		{
			name:     "empty input",
			data:     "",
			fallback: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseCpuInfo([]byte(tt.data))
			if tt.fallback {
				if !strings.Contains(got, runtime.GOARCH) {
					t.Errorf("parseCpuInfo(%q) = %q, want fallback containing %q", tt.data, got, runtime.GOARCH)
				}
				return
			}
			if got != tt.want {
				t.Errorf("parseCpuInfo(%q) = %q, want %q", tt.data, got, tt.want)
			}
		})
	}
}

func TestParseMemTotal(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    int
	}{
		{
			name:    "proc meminfo kB",
			content: "MemTotal:       16384000 kB\nMemFree:         1234567 kB\nBuffers:          123456 kB\n",
			want:    15,
		},
		{
			name:    "free -m style",
			content: "               total        used        free      shared  buff/cache   available\nMem:            7867        2345        1234         123        4288        5342\nSwap:           2047           0        2047\n",
			want:    7,
		},
		{
			name:    "sub-gib value clamps to one",
			content: "MemTotal:         512 kB\n",
			want:    1,
		},
		{
			name:    "empty",
			content: "",
			want:    1,
		},
		{
			name:    "garbage",
			content: "total memory is plenty\nMemTotal: not-a-number kB\n",
			want:    1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseMemTotal(tt.content); got != tt.want {
				t.Errorf("parseMemTotal(%q) = %d, want %d", tt.content, got, tt.want)
			}
		})
	}
}

func TestParseUptimeSeconds(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    float64
	}{
		{name: "normal", content: "12345.67 23456.78\n", want: 12345.67},
		{name: "integer", content: "42 42\n", want: 42},
		{name: "empty", content: "", want: 0},
		{name: "garbage", content: "not-a-number 12.0\n", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseUptimeSeconds(tt.content); got != tt.want {
				t.Errorf("parseUptimeSeconds(%q) = %v, want %v", tt.content, got, tt.want)
			}
		})
	}
}

func TestFormatUptime(t *testing.T) {
	tests := []struct {
		name    string
		seconds float64
		want    string
	}{
		{name: "days", seconds: 1*86400 + 22*3600 + 5*60, want: "1d 22h"},
		{name: "hours", seconds: 8*3600 + 12*60 + 30, want: "8h 12m"},
		{name: "minutes", seconds: 5*60 + 30, want: "5m"},
		{name: "under a minute", seconds: 59, want: "<1m"},
		{name: "zero", seconds: 0, want: "unknown"},
		{name: "negative", seconds: -10, want: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatUptime(tt.seconds); got != tt.want {
				t.Errorf("formatUptime(%v) = %q, want %q", tt.seconds, got, tt.want)
			}
		})
	}
}

// TestDetectLocalhostSmoke covers the local introspection path end to end. It
// only reads /proc and /etc files, so it stays offline and does not write
// anything.
func TestDetectLocalhostSmoke(t *testing.T) {
	rec := DetectLocalhost()

	if rec.ID != "localhost" {
		t.Errorf("ID = %q, want %q", rec.ID, "localhost")
	}
	if rec.Name == "" {
		t.Error("Name is empty")
	}
	if rec.Port != 22 {
		t.Errorf("Port = %d, want 22", rec.Port)
	}
	if rec.Status != "online" {
		t.Errorf("Status = %q, want %q", rec.Status, "online")
	}

	var payload struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rec.NodeJSON, &payload); err != nil {
		t.Fatalf("NodeJSON does not unmarshal: %v", err)
	}
	if payload.ID != "localhost" {
		t.Errorf("NodeJSON id = %q, want %q", payload.ID, "localhost")
	}
	if payload.Name == "" {
		t.Error("NodeJSON name is empty")
	}
}
