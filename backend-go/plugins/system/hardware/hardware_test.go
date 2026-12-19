package hardware

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// fakeRunner is an offline command runner: scripted output and errors, no
// host and no shell.
type fakeRunner struct {
	calls []string
	fn    func(ctx context.Context, cmd string) (string, error)
}

func (f *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.fn == nil {
		return "", nil
	}
	return f.fn(ctx, cmd)
}

func linuxFacts() plugin.HostFacts {
	return plugin.HostFacts{NodeID: "server-1", OSFamily: "linux", HostRoute: "192.0.2.10"}
}

const (
	lscpuFixture = `Architecture:            x86_64
CPU(s):                  16
Thread(s) per core:      2
Core(s) per socket:      4
Socket(s):               2
Model name:              Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz
`
	meminfoFixture = `MemTotal:       16777216 kB
MemFree:         1000000 kB
`
	lspciFixture = `00:02.0 "VGA compatible controller [0300]" "Intel Corporation [8086]" "HD Graphics 530 [1912]" -r 06 "Dell [1028]" "Inspiron [07b0]"
01:00.0 "3D controller [0302]" "NVIDIA Corporation [10de]" "TU117M [1f91]" -r a1
02:00.0 "Ethernet controller [0200]" "Intel Corporation [8086]" "I219-LM [15bb]"
03:00.0 "Display controller [0380]" "AMD [1002]" "Radeon [1234]"
malformed line without quotes
`
	nvidiaFixture = `NVIDIA GeForce RTX 3080, 10240 MiB, 1234567890
Tesla V100, 16384 MiB, [N/A]
`
	lsblkFixture = `NAME="nvme0n1" TYPE="disk" SIZE="931.5G" MODEL="Samsung SSD 970 EVO Plus" SERIAL="S4EWNX0M123456" ROTA="0" TRAN="nvme"
NAME="loop0" TYPE="loop" SIZE="50M" MODEL="" SERIAL="" ROTA="0" TRAN=""
NAME="sda" TYPE="disk" SIZE="1.8T" MODEL="WDC WD20EZRZ-00Z" SERIAL="WD-ABC123" ROTA="1" TRAN="sata"
NAME="ram0" TYPE="ram" SIZE="4M" MODEL="" SERIAL="" ROTA="0" TRAN=""
NAME="sr0" TYPE="rom" SIZE="1024M" MODEL="DVD-RW" SERIAL="" ROTA="1" TRAN="sata"
NAME="sdb" TYPE="disk" SIZE="500G" MODEL="Samsung SSD 860 \"EVO\"" SERIAL="" ROTA="0" TRAN="sata"
NAME="zram0" TYPE="disk" SIZE="8G" MODEL="" SERIAL="" ROTA="0" TRAN=""
`
	dmiFixture = `Dell Inc.
PowerEdge R740
7XKQ1Z2
`
)

func fullReadOutput() string {
	return lscpuFixture +
		markerMemory + "\n" + meminfoFixture +
		markerPCI + "\n" + lspciFixture +
		markerGPU + "\n" + nvidiaFixture +
		markerDisks + "\n" + lsblkFixture +
		markerDMI + "\n" + dmiFixture
}

func TestMeta(t *testing.T) {
	meta := New().Meta()
	want := plugin.Meta{
		ID:          "system/hardware",
		Kind:        plugin.KindSystem,
		Name:        "hardware",
		Label:       "Hardware",
		Icon:        "memory",
		Order:       20,
		Description: "CPU, memory, GPU and disk identity read over the daemon connection",
	}
	if meta != want {
		t.Errorf("Meta() = %+v, want %+v", meta, want)
	}
}

func TestRegistered(t *testing.T) {
	if _, ok := plugin.Get(PluginID); !ok {
		t.Fatalf("%s is not registered", PluginID)
	}
}

func TestCompatible(t *testing.T) {
	p := New()
	cases := []struct {
		os   string
		want bool
	}{
		{"linux", true},
		{"windows", false},
		{"darwin", true},
		{"router_switch", true},
		{"", true},
	}
	for _, tc := range cases {
		if got := p.Compatible(plugin.HostFacts{OSFamily: tc.os}); got != tc.want {
			t.Errorf("Compatible(%q) = %v, want %v", tc.os, got, tc.want)
		}
	}
}

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	for _, manager := range []string{"apt", "dnf", "apk"} {
		packages := req.HostPackages[manager]
		if len(packages) != 2 || packages[0] != "util-linux" || packages[1] != "pciutils" {
			t.Errorf("%s packages = %v", manager, packages)
		}
	}
	if len(req.ControllerCollections) != 0 {
		t.Errorf("controller collections = %v, want none", req.ControllerCollections)
	}
}

func TestCollectionContract(t *testing.T) {
	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindSystem); got != want {
		t.Errorf("CollectionSchedule() = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "hardware" || schema.Description == "" {
		t.Errorf("CollectionSchema() = %+v", schema)
	}
}

func TestProbe(t *testing.T) {
	cases := []struct {
		name        string
		runner      plugin.Runner
		wantStatus  string
		wantError   string
		wantDetails string
	}{
		{
			name:       "nil runner",
			runner:     nil,
			wantStatus: "OFFLINE",
			wantError:  "runner is nil",
		},
		{
			name: "both tools missing",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "MISSING:lscpu\nMISSING:lsblk\n", nil
			}},
			wantStatus: "UNAVAILABLE",
			wantError:  "missing required command(s): lscpu, lsblk",
		},
		{
			name: "lsblk missing",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "/usr/bin/lscpu\nMISSING:lsblk\n", nil
			}},
			wantStatus: "UNAVAILABLE",
			wantError:  "missing required command(s): lsblk",
		},
		{
			name: "lookup error with no output",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "", errors.New("no shell")
			}},
			wantStatus: "UNAVAILABLE",
			wantError:  "command lookup failed: no shell",
		},
		{
			name: "lookup error with partial output",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "MISSING:lscpu\n", errors.New("exit 1")
			}},
			wantStatus: "UNAVAILABLE",
			wantError:  "missing required command(s): lscpu",
		},
		{
			name: "online",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "/usr/bin/lscpu\n/usr/bin/lsblk\n", nil
			}},
			wantStatus:  "ONLINE",
			wantDetails: "hardware inventory available (lscpu, lsblk)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			det, err := New().Probe(context.Background(), tc.runner, linuxFacts())
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if det.Status != tc.wantStatus || det.Error != tc.wantError || det.Details != tc.wantDetails {
				t.Errorf("detection = %+v", det)
			}
			if tc.wantStatus == "ONLINE" != det.Detected {
				t.Errorf("Detected = %v for status %s", det.Detected, det.Status)
			}
		})
	}
}

func TestProbeUsesFixedCommand(t *testing.T) {
	r := &fakeRunner{}
	if _, err := New().Probe(context.Background(), r, linuxFacts()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if len(r.calls) != 1 || r.calls[0] != probeCommand {
		t.Errorf("calls = %v", r.calls)
	}
}

func TestReadNilRunner(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, linuxFacts()); err == nil {
		t.Fatal("Read with a nil runner must fail")
	}
}

func TestReadBatchErrorWithNoOutput(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return "", errors.New("ssh closed")
	}}
	_, err := New().Read(context.Background(), r, linuxFacts())
	if err == nil || !strings.Contains(err.Error(), "hardware inventory") || !strings.Contains(err.Error(), "ssh closed") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadBatchErrorWithOutputIsBestEffort(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return markerMemory + "\nMemTotal: 1024 kB\n", errors.New("exit 1")
	}}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Components) != 1 || inv.Components[0].Kind != "memory" {
		t.Errorf("components = %+v", inv.Components)
	}
	if len(inv.Warnings) == 0 {
		t.Error("empty sections must still warn")
	}
}

func TestReadFullInventory(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return fullReadOutput(), nil
	}}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d, want one batched command", len(r.calls))
	}
	for _, want := range []string{"lscpu", "cat /proc/meminfo", "lspci -mm -nn", "nvidia-smi --query-gpu", "lsblk -d -P", "/sys/class/dmi/id/product_serial"} {
		if !strings.Contains(r.calls[0], want) {
			t.Errorf("batched command missing %q: %q", want, r.calls[0])
		}
	}

	inv := got.(Inventory)
	if !inv.ReadOnly || inv.Source != source || inv.CollectedAt == "" {
		t.Errorf("inventory metadata = %+v", inv)
	}
	if len(inv.Warnings) != 0 {
		t.Errorf("warnings = %v", inv.Warnings)
	}
	if len(inv.Components) != 11 {
		t.Fatalf("components = %d: %+v", len(inv.Components), inv.Components)
	}
	var kinds []string
	for _, c := range inv.Components {
		kinds = append(kinds, c.Kind)
	}
	wantKinds := "cpu,memory,gpu,gpu,gpu,gpu,gpu,disk,disk,disk,system"
	if got := strings.Join(kinds, ","); got != wantKinds {
		t.Errorf("kinds = %s, want %s", got, wantKinds)
	}

	cpu := inv.Components[0]
	if cpu.Name != "Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz" || cpu.Extra != "x86_64" ||
		cpu.Detail != "2 socket(s), 8 core(s), 16 thread(s)" || cpu.Serial != "" {
		t.Errorf("cpu = %+v", cpu)
	}
	if mem := inv.Components[1]; mem.Name != "System memory" || mem.Size != "16 GiB" {
		t.Errorf("memory = %+v", mem)
	}
	if gpu := inv.Components[2]; gpu.Name != "HD Graphics 530 [1912]" ||
		gpu.Detail != "Intel Corporation [8086] HD Graphics 530 [1912]" ||
		!strings.Contains(gpu.Extra, "subsystem: Dell [1028] Inspiron [07b0]") {
		t.Errorf("pci gpu = %+v", gpu)
	}
	if gpu := inv.Components[5]; gpu.Name != "NVIDIA GeForce RTX 3080" || gpu.Size != "10240 MiB" || gpu.Serial != "1234567890" {
		t.Errorf("nvidia gpu = %+v", gpu)
	}
	if gpu := inv.Components[6]; gpu.Name != "NVIDIA Tesla V100" || gpu.Serial != "" {
		t.Errorf("nvidia gpu without serial = %+v", gpu)
	}
	if disk := inv.Components[7]; disk.Name != "/dev/nvme0n1" || disk.Detail != "Samsung SSD 970 EVO Plus" ||
		disk.Size != "931.5G" || disk.Extra != "solid-state (SSD)" {
		t.Errorf("nvme = %+v", disk)
	}
	if disk := inv.Components[8]; disk.Name != "/dev/sda" || disk.Extra != "rotational (HDD)" {
		t.Errorf("sda = %+v", disk)
	}
	if disk := inv.Components[9]; disk.Name != "/dev/sdb" || disk.Detail != `Samsung SSD 860 "EVO"` || disk.Serial != "" {
		t.Errorf("sdb = %+v", disk)
	}
	if system := inv.Components[10]; system.Name != "PowerEdge R740" || system.Detail != "Dell Inc." || system.Serial != "7XKQ1Z2" {
		t.Errorf("system = %+v", system)
	}

	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(string(raw), `"components":[`) {
		t.Errorf("components must serialize as an array first: %s", raw)
	}
	if strings.Index(string(raw), `"components"`) > strings.Index(string(raw), `"source"`) {
		t.Errorf("components must be the first property: %s", raw)
	}
}

func TestReadPartialFailureWarns(t *testing.T) {
	output := "lscpu: command not found\n" +
		markerMemory + "\nMemTotal: 1024 kB\n" +
		markerPCI + "\n" +
		markerGPU + "\n" +
		markerDisks + "\n" +
		markerDMI + "\n"
	r := &fakeRunner{fn: func(context.Context, string) (string, error) { return output, nil }}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Warnings) != 4 {
		t.Fatalf("warnings = %v, want cpu, pci, disks, dmi", inv.Warnings)
	}
	if !strings.HasPrefix(inv.Warnings[0], "cpu: lscpu: command not found") {
		t.Errorf("cpu warning = %q", inv.Warnings[0])
	}
	// An empty GPU section is optional (no NVIDIA driver), never a warning.
	for _, warning := range inv.Warnings {
		if strings.HasPrefix(warning, "gpu:") {
			t.Errorf("unexpected gpu warning: %q", warning)
		}
	}
}

func TestReadFailedGPUWarns(t *testing.T) {
	output := markerMemory + "\nMemTotal: 1024 kB\n" +
		markerGPU + "\nnvidia-smi: command not found\n"
	r := &fakeRunner{fn: func(context.Context, string) (string, error) { return output, nil }}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	found := false
	for _, warning := range got.(Inventory).Warnings {
		if strings.HasPrefix(warning, "gpu: nvidia-smi: command not found") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want a gpu warning", got.(Inventory).Warnings)
	}
}

func TestReadAllSectionsEmpty(t *testing.T) {
	markersOnly := markerCPU + "\n" + markerMemory + "\n" + markerPCI + "\n" +
		markerGPU + "\n" + markerDisks + "\n" + markerDMI + "\n"
	r := &fakeRunner{fn: func(context.Context, string) (string, error) { return markersOnly, nil }}
	_, err := New().Read(context.Background(), r, linuxFacts())
	if err == nil || !strings.Contains(err.Error(), "no hardware data readable") || !strings.Contains(err.Error(), "empty output") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadAllSectionsFailedKeepsRealReason(t *testing.T) {
	output := "lscpu: not found\n" + markerMemory + "\ncat: /proc/meminfo: denied\n"
	r := &fakeRunner{fn: func(context.Context, string) (string, error) { return output, nil }}
	_, err := New().Read(context.Background(), r, linuxFacts())
	if err == nil || !strings.Contains(err.Error(), "lscpu: not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestSplitSections(t *testing.T) {
	sections := splitSections(fullReadOutput())
	for marker, want := range map[string]string{
		markerCPU:    "Model name",
		markerMemory: "MemTotal",
		markerPCI:    "VGA compatible",
		markerGPU:    "GeForce",
		markerDisks:  "nvme0n1",
		markerDMI:    "PowerEdge",
	} {
		if !strings.Contains(sections[marker], want) {
			t.Errorf("%s = %q, want %q", marker, sections[marker], want)
		}
	}

	onlyCPU := splitSections("Architecture: x86_64\n")
	if onlyCPU[markerCPU] != "Architecture: x86_64" {
		t.Errorf("cpu = %q", onlyCPU[markerCPU])
	}
	if onlyCPU[markerMemory] != "" || onlyCPU[markerDMI] != "" {
		t.Errorf("missing markers must leave empty sections: %+v", onlyCPU)
	}

	spaced := splitSections("x\n  " + markerMemory + "  \nMemTotal: 1 kB\n")
	if spaced[markerMemory] != "MemTotal: 1 kB" {
		t.Errorf("spaced marker not recognized: %+v", spaced)
	}
}

func TestFirstNonEmptyAndMarkerLine(t *testing.T) {
	if got := firstNonEmptyLine("\n  \nreal error\nsecond\n"); got != "real error" {
		t.Errorf("firstNonEmptyLine = %q", got)
	}
	if got := firstNonEmptyLine("  \n"); got != "" {
		t.Errorf("firstNonEmptyLine empty = %q", got)
	}
	if got := firstNonMarkerLine(markerCPU + "\n" + markerMemory + "\n"); got != "" {
		t.Errorf("firstNonMarkerLine markers = %q", got)
	}
	if got := firstNonMarkerLine(markerCPU + "\nboom\n"); got != "boom" {
		t.Errorf("firstNonMarkerLine = %q", got)
	}
}

func TestParseMissingTools(t *testing.T) {
	got := parseMissingTools("MISSING:lscpu\n/usr/bin/lsblk\nMISSING:\n MISSING: lsblk \n")
	if len(got) != 2 || got[0] != "lscpu" || got[1] != "lsblk" {
		t.Errorf("parseMissingTools = %v", got)
	}
	if got := parseMissingTools(""); len(got) != 0 {
		t.Errorf("empty = %v", got)
	}
}

func TestParseColonFields(t *testing.T) {
	got := parseColonFields("Model name: Xeon\n\nNo colon here\nEmpty:   \n: no key\nArchitecture : x86_64\n")
	if len(got) != 2 || got["model name"] != "Xeon" || got["architecture"] != "x86_64" {
		t.Errorf("parseColonFields = %v", got)
	}
}

func TestAtoiDefaultAndFirstInt(t *testing.T) {
	if got := atoiDefault(" 12 ", 0); got != 12 {
		t.Errorf("atoiDefault = %d", got)
	}
	if got := atoiDefault("nope", 7); got != 7 {
		t.Errorf("atoiDefault fallback = %d", got)
	}
	if got := firstInt("16384 kB"); got != 16384 {
		t.Errorf("firstInt = %d", got)
	}
	if got := firstInt(""); got != 0 {
		t.Errorf("firstInt empty = %d", got)
	}
	if got := firstInt("nope"); got != 0 {
		t.Errorf("firstInt invalid = %d", got)
	}
}

func TestHumanizeBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{-1, "0 B"},
		{512, "512 B"},
		{1024, "1 KiB"},
		{1536, "1.5 KiB"},
		{16 * 1024 * 1024 * 1024, "16 GiB"},
		{3 * 1024 * 1024 * 1024 * 1024 * 1024, "3 PiB"},
	}
	for _, tc := range cases {
		if got := humanizeBytes(tc.in); got != tc.want {
			t.Errorf("humanizeBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseCPU(t *testing.T) {
	cases := []struct {
		name       string
		in         string
		wantOK     bool
		wantName   string
		wantDetail string
	}{
		{"full", lscpuFixture, true, "Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz", "2 socket(s), 8 core(s), 16 thread(s)"},
		{"arch only", "Architecture: aarch64\n", true, "aarch64", ""},
		{"no sockets falls back to total", "Model name: ARM\nCPU(s): 8\nCore(s) per socket: 4\n", true, "ARM", "1 socket(s), 4 core(s), 8 thread(s)"},
		{"empty", "", false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseCPU(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got.Kind != "cpu" || got.Name != tc.wantName || got.Detail != tc.wantDetail {
				t.Errorf("parseCPU = %+v", got)
			}
			if got.Serial != "" {
				t.Errorf("cpu serial must never be faked: %+v", got)
			}
		})
	}
}

func TestParseMemory(t *testing.T) {
	if got, ok := parseMemory(meminfoFixture); !ok || got.Size != "16 GiB" || got.Name != "System memory" {
		t.Errorf("parseMemory = %+v, %v", got, ok)
	}
	if _, ok := parseMemory("MemFree: 1 kB\n"); ok {
		t.Error("missing MemTotal must not parse")
	}
	if _, ok := parseMemory("MemTotal: lots kB\n"); ok {
		t.Error("non-numeric MemTotal must not parse")
	}
}

func TestQuotedFields(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"plain", `00:00.0 "Host bridge" "Intel" "Xeon"`, []string{"Host bridge", "Intel", "Xeon"}},
		{"escapes", `a "say \"hi\"" "back\\slash"`, []string{`say "hi"`, `back\slash`}},
		{"unterminated", `a "never closed`, nil},
		{"no quotes", "plain tokens", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := quotedFields(tc.in)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("quotedFields(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsDisplayClass(t *testing.T) {
	for _, class := range []string{
		"VGA compatible controller [0300]",
		"3D controller [0302]",
		"Display controller [0380]",
		"VGA compatible controller",
	} {
		if !isDisplayClass(class) {
			t.Errorf("isDisplayClass(%q) = false", class)
		}
	}
	if isDisplayClass("Ethernet controller [0200]") {
		t.Error("ethernet must not be a display class")
	}
}

func TestParsePCIGPUs(t *testing.T) {
	gpus := parsePCIGPUs(lspciFixture)
	if len(gpus) != 3 {
		t.Fatalf("gpus = %+v, want 3", gpus)
	}
	if gpus[0].Name != "HD Graphics 530 [1912]" || !strings.Contains(gpus[0].Extra, "subsystem:") {
		t.Errorf("gpu[0] = %+v", gpus[0])
	}
	if gpus[1].Name != "TU117M [1f91]" || gpus[1].Extra != "" {
		t.Errorf("gpu[1] = %+v", gpus[1])
	}
	if gpus[2].Name != "Radeon [1234]" {
		t.Errorf("gpu[2] = %+v", gpus[2])
	}
	fallback := parsePCIGPUs(`00:01.0 "VGA compatible controller" "Vendor" ""`)
	if len(fallback) != 1 || fallback[0].Name != "GPU at 00:01.0" {
		t.Errorf("fallback = %+v", fallback)
	}
	if got := parsePCIGPUs(""); len(got) != 0 {
		t.Errorf("empty = %+v", got)
	}
}

func TestParseNvidiaSMI(t *testing.T) {
	gpus := parseNvidiaSMI(nvidiaFixture)
	if len(gpus) != 2 {
		t.Fatalf("gpus = %+v", gpus)
	}
	if gpus[0].Name != "NVIDIA GeForce RTX 3080" || gpus[0].Size != "10240 MiB" || gpus[0].Serial != "1234567890" {
		t.Errorf("gpu[0] = %+v", gpus[0])
	}
	if gpus[1].Name != "NVIDIA Tesla V100" || gpus[1].Serial != "" || gpus[1].Size != "16384 MiB" {
		t.Errorf("gpu[1] = %+v", gpus[1])
	}
	if got := parseNvidiaSMI("\n, , \nName only, 1 MiB\n"); len(got) != 1 || got[0].Name != "NVIDIA Name only" || got[0].Size != "1 MiB" || got[0].Serial != "" {
		t.Errorf("sparse rows = %+v", got)
	}
	if got := parseNvidiaSMI("nvidia-smi: command not found"); len(got) != 0 {
		t.Errorf("error text must not become a GPU: %+v", got)
	}
	if got := parseNvidiaSMI(""); len(got) != 0 {
		t.Errorf("empty = %+v", got)
	}
	if got := cleanNVMLValue(" [N/A] "); got != "" {
		t.Errorf("cleanNVMLValue = %q", got)
	}
	if got := cleanNVMLValue(" 1024 MiB "); got != "1024 MiB" {
		t.Errorf("cleanNVMLValue = %q", got)
	}
}

func TestParsePairs(t *testing.T) {
	pairs := parsePairs(`NAME="sda" TYPE=disk MODEL="Samsung \"EVO\" 860" SERIAL="a\x22b" NOTE="line\nbreak"`)
	if pairs["NAME"] != "sda" || pairs["TYPE"] != "disk" {
		t.Errorf("pairs = %v", pairs)
	}
	if pairs["MODEL"] != `Samsung "EVO" 860` {
		t.Errorf("MODEL = %q", pairs["MODEL"])
	}
	if pairs["SERIAL"] != `a"b` {
		t.Errorf("SERIAL = %q", pairs["SERIAL"])
	}
	if pairs["NOTE"] != `line\nbreak` {
		t.Errorf("NOTE = %q", pairs["NOTE"])
	}
	if got := parsePairs("no equals sign"); len(got) != 0 {
		t.Errorf("malformed = %v", got)
	}
	if got := parsePairs(`K="bad\xzz"`); got["K"] != `bad\xzz` {
		t.Errorf("invalid hex escape = %q", got["K"])
	}
}

func TestIsRealDisk(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		want       bool
	}{
		{"sda", "disk", true},
		{"nvme0n1", "DISK", true},
		{"loop0", "loop", false},
		{"ram0", "ram", false},
		{"sr0", "rom", false},
		{"zram0", "disk", false},
		{"sda1", "part", false},
		{"", "", false},
	} {
		if got := isRealDisk(tc.name, tc.kind); got != tc.want {
			t.Errorf("isRealDisk(%q, %q) = %v, want %v", tc.name, tc.kind, got, tc.want)
		}
	}
}

func TestNormalizeDiskSizeAndMedia(t *testing.T) {
	if got := normalizeDiskSize(""); got != "" {
		t.Errorf("empty size = %q", got)
	}
	if got := normalizeDiskSize("1073741824"); got != "1 GiB" {
		t.Errorf("byte size = %q", got)
	}
	if got := normalizeDiskSize("1.8T"); got != "1.8T" {
		t.Errorf("human size = %q", got)
	}
	if got := diskMedia("1", "sata"); got != "rotational (HDD)" {
		t.Errorf("rota 1 = %q", got)
	}
	if got := diskMedia("0", "nvme"); got != "solid-state (SSD)" {
		t.Errorf("rota 0 = %q", got)
	}
	if got := diskMedia("", "sata"); got != "sata" {
		t.Errorf("unknown rota = %q", got)
	}
	if got := diskMedia("", ""); got != "" {
		t.Errorf("no media = %q", got)
	}
}

func TestParseDisksSortedAndFiltered(t *testing.T) {
	disks := parseDisks(lsblkFixture)
	if len(disks) != 3 {
		t.Fatalf("disks = %+v", disks)
	}
	if disks[0].Name != "/dev/nvme0n1" || disks[1].Name != "/dev/sda" || disks[2].Name != "/dev/sdb" {
		t.Errorf("disks not sorted by name: %+v", disks)
	}
	if disks[1].Detail != "WDC WD20EZRZ-00Z" || disks[1].Serial != "WD-ABC123" {
		t.Errorf("sda = %+v", disks[1])
	}
	if disks[2].Serial != "" {
		t.Errorf("hidden serial must stay empty: %+v", disks[2])
	}
	if got := parseDisks("garbage\n\n"); len(got) != 0 {
		t.Errorf("garbage = %+v", got)
	}
	fallback := parseDisks(`NAME="sdc" TYPE="disk" SIZE="10G" MODEL="" SERIAL="X" ROTA="1" TRAN="usb"`)
	if len(fallback) != 1 || fallback[0].Detail != "usb" {
		t.Errorf("model fallback to transport = %+v", fallback)
	}
}

func TestParseSystem(t *testing.T) {
	if got, ok := parseSystem(dmiFixture); !ok || got.Name != "PowerEdge R740" || got.Detail != "Dell Inc." || got.Serial != "7XKQ1Z2" {
		t.Errorf("parseSystem = %+v, %v", got, ok)
	}
	if got, ok := parseSystem("Dell Inc.\n"); !ok || got.Name != "System" || got.Serial != "" {
		t.Errorf("vendor only = %+v, %v", got, ok)
	}
	if got, ok := parseSystem("Dell Inc.\nPowerEdge\ncat: /sys/class/dmi/id/product_serial: Permission denied\n"); !ok || got.Serial != "" {
		t.Errorf("unreadable serial = %+v, %v", got, ok)
	}
	if _, ok := parseSystem("cat: /sys/class/dmi/id/sys_vendor: No such file\n"); ok {
		t.Error("error lines only must not parse")
	}
}

func TestReadCommandIsFixed(t *testing.T) {
	cmd := readCommand()
	if strings.Contains(cmd, "$(") || strings.Contains(cmd, "`") {
		t.Errorf("read command must not use command substitution: %q", cmd)
	}
	for _, marker := range sectionMarkers[1:] {
		if !strings.Contains(cmd, "'"+marker+"'") {
			t.Errorf("read command missing marker %s: %q", marker, cmd)
		}
	}
	if !strings.HasPrefix(cmd, "lscpu") {
		t.Errorf("read command must start with the cpu section: %q", cmd)
	}
}
