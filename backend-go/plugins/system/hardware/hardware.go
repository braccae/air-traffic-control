// Package hardware is the compile-time `system/hardware` plugin: it reads
// CPU, memory, GPU, disk and system identity from a host through the generic
// plugin.Runner. Because the runner is the only host surface, the plugin works
// unchanged over SSH or the opt-in `connection/agent` transport.
//
// This increment is deliberately READ-ONLY. No action is declared, so nothing
// in this package can mutate the host.
package hardware

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical identifier of the hardware inventory plugin.
const PluginID = "system/hardware"

// Section markers echoed between the batched read invocations so one round
// trip returns every section. They are fixed constants, never built from host
// input.
const (
	markerCPU    = "===HW_CPU==="
	markerMemory = "===HW_MEMORY==="
	markerPCI    = "===HW_PCI==="
	markerGPU    = "===HW_GPU==="
	markerDisks  = "===HW_DISKS==="
	markerDMI    = "===HW_DMI==="
)

// sectionMarkers is the fixed order the batched read command emits.
var sectionMarkers = []string{markerCPU, markerMemory, markerPCI, markerGPU, markerDisks, markerDMI}

const (
	// source describes where the inventory comes from.
	source = "procfs + sysfs + lsblk + lspci"
	// probeCommand is one fixed shell snippet: each missing tool prints a
	// stable MISSING:<name> line that parseMissingTools recognizes.
	probeCommand = "command -v lscpu || echo MISSING:lscpu; command -v lsblk || echo MISSING:lsblk"
)

// Component is one piece of discovered hardware.
type Component struct {
	Kind   string `json:"kind"` // cpu, memory, gpu, disk, system
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Serial string `json:"serial,omitempty"`
	Size   string `json:"size,omitempty"`
	Extra  string `json:"extra,omitempty"`
}

// Inventory is the JSON-serializable payload returned by Read. Components is
// declared first because the generic frontend view renders the first array
// property of a reader payload as a table.
type Inventory struct {
	Components  []Component `json:"components"`
	Source      string      `json:"source"`      // fixed provenance string
	CollectedAt string      `json:"collectedAt"` // RFC3339 UTC
	ReadOnly    bool        `json:"readOnly"`    // always true
	Warnings    []string    `json:"warnings,omitempty"`
}

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements read-only hardware inventory.
type Plugin struct{}

// New returns a new hardware plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the hardware inventory plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "hardware",
		Label:       "Hardware",
		Icon:        "memory",
		Order:       20,
		Description: "CPU, memory, GPU and disk identity read over the daemon connection",
	}
}

// Compatible reports whether the host OS can be inventoried. Windows is
// excluded; Probe decides real availability on everything else.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows"
}

// Requirements lists the host packages that provide lscpu/lsblk (util-linux)
// and lspci (pciutils). nvidia-smi is driver-provided and optional, so it is
// never a requirement. No Galaxy collection is needed: this plugin declares no
// mutation action.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"apt": {"util-linux", "pciutils"},
			"dnf": {"util-linux", "pciutils"},
			"apk": {"util-linux", "pciutils"},
		},
	}
}

// CollectionSchedule returns the standard system-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindSystem)
}

// CollectionSchema documents the payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "hardware",
		Description: "CPU, memory, GPU, disk and system identity inventory",
	}
}

// Probe checks for lscpu and lsblk with one fixed command. It never returns an
// error and never panics; the caller's context bounds the round trip.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}

	out, err := r.RunCommand(ctx, probeCommand)
	if err != nil && strings.TrimSpace(out) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("command lookup failed: %v", err),
		}, nil
	}
	if missing := parseMissingTools(out); len(missing) > 0 {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "missing required command(s): " + strings.Join(missing, ", "),
		}, nil
	}
	return plugin.Detection{
		Detected: true,
		Status:   "ONLINE",
		Details:  "hardware inventory available (lscpu, lsblk)",
	}, nil
}

// readCommand batches every read-only invocation into one shell run with fixed
// sentinel separators, so a read costs one round trip. The GPU command is
// conditional on nvidia-smi being installed; that check is part of the fixed
// command text, never host input.
func readCommand() string {
	var b strings.Builder
	b.WriteString("lscpu 2>&1")
	sections := []struct {
		marker string
		cmd    string
	}{
		{markerMemory, "cat /proc/meminfo"},
		{markerPCI, "lspci -mm -nn"},
		{markerGPU, "if command -v nvidia-smi >/dev/null 2>&1; then nvidia-smi --query-gpu=name,memory.total,serial --format=csv,noheader; fi"},
		{markerDisks, "lsblk -d -P -o NAME,TYPE,SIZE,MODEL,SERIAL,ROTA,TRAN"},
		{markerDMI, "cat /sys/class/dmi/id/sys_vendor /sys/class/dmi/id/product_name /sys/class/dmi/id/product_serial"},
	}
	for _, section := range sections {
		fmt.Fprintf(&b, "; echo '%s'; %s 2>&1", section.marker, section.cmd)
	}
	return b.String()
}

// Read collects one read-only hardware snapshot. Every section is parsed
// independently and a failed or empty section is reported in Warnings with its
// real first error line. Read returns an error only when no section yields any
// component.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	out, err := r.RunCommand(ctx, readCommand())
	if err != nil && strings.TrimSpace(out) == "" {
		return nil, fmt.Errorf("hardware inventory: %w", err)
	}

	sections := splitSections(out)
	inv := Inventory{
		Components:  make([]Component, 0, 8),
		Source:      source,
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		ReadOnly:    true,
	}
	warn := func(section, name string) {
		if line := firstNonEmptyLine(section); line != "" {
			inv.Warnings = append(inv.Warnings, name+": "+line)
			return
		}
		inv.Warnings = append(inv.Warnings, name+": no data")
	}

	if cpu, ok := parseCPU(sections[markerCPU]); ok {
		inv.Components = append(inv.Components, cpu)
	} else {
		warn(sections[markerCPU], "cpu")
	}
	if mem, ok := parseMemory(sections[markerMemory]); ok {
		inv.Components = append(inv.Components, mem)
	} else {
		warn(sections[markerMemory], "memory")
	}

	pciSection := sections[markerPCI]
	gpuSection := sections[markerGPU]
	pciGPUs := parsePCIGPUs(pciSection)
	nvidiaGPUs := parseNvidiaSMI(gpuSection)
	inv.Components = append(inv.Components, pciGPUs...)
	inv.Components = append(inv.Components, nvidiaGPUs...)
	if strings.TrimSpace(pciSection) == "" {
		warn(pciSection, "pci")
	}
	// The GPU section is optional: an empty one only means no NVIDIA driver,
	// which is not a failure. A non-empty one that parsed nothing is.
	if len(nvidiaGPUs) == 0 && strings.TrimSpace(gpuSection) != "" {
		warn(gpuSection, "gpu")
	}

	if disks := parseDisks(sections[markerDisks]); len(disks) > 0 {
		inv.Components = append(inv.Components, disks...)
	} else {
		warn(sections[markerDisks], "disks")
	}

	if system, ok := parseSystem(sections[markerDMI]); ok {
		inv.Components = append(inv.Components, system)
	} else {
		warn(sections[markerDMI], "dmi")
	}

	if len(inv.Components) == 0 {
		reason := firstNonMarkerLine(out)
		if reason == "" {
			reason = "empty output"
		}
		return nil, fmt.Errorf("no hardware data readable: %s", reason)
	}
	return inv, nil
}

// splitSections cuts the batched output on whole-line sentinel markers. The
// first section (cpu) has no leading marker. A missing marker simply leaves
// that section empty instead of shifting later output into it.
func splitSections(out string) map[string]string {
	sections := make(map[string]string, len(sectionMarkers))
	current := markerCPU
	var b strings.Builder
	flush := func() {
		sections[current] = strings.TrimSpace(b.String())
		b.Reset()
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if isSectionMarker(trimmed) {
			flush()
			current = trimmed
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	flush()
	return sections
}

// isSectionMarker reports whether a trimmed line is one of the fixed sentinels.
func isSectionMarker(line string) bool {
	for _, marker := range sectionMarkers {
		if line == marker {
			return true
		}
	}
	return false
}

// firstNonEmptyLine returns the first non-blank line, used for honest error text.
func firstNonEmptyLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// firstNonMarkerLine returns the first non-blank line that is not a sentinel.
func firstNonMarkerLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !isSectionMarker(trimmed) {
			return trimmed
		}
	}
	return ""
}

// parseMissingTools extracts the MISSING:<name> lines emitted by probeCommand.
func parseMissingTools(out string) []string {
	var missing []string
	for _, line := range strings.Split(out, "\n") {
		name, ok := strings.CutPrefix(strings.TrimSpace(line), "MISSING:")
		if !ok {
			continue
		}
		if name = strings.TrimSpace(name); name != "" {
			missing = append(missing, name)
		}
	}
	return missing
}

// parseColonFields parses "Key: value" lines case-insensitively. Empty keys and
// values are skipped.
func parseColonFields(out string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		fields[key] = value
	}
	return fields
}

// atoiDefault parses an integer or returns def.
func atoiDefault(s string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

// firstInt returns the leading integer of s, or 0.
func firstInt(s string) int64 {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0
	}
	v, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// humanizeBytes renders a byte count with binary units.
func humanizeBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	value := float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	rendered := strconv.FormatFloat(value, 'f', 1, 64)
	rendered = strings.TrimSuffix(rendered, ".0")
	return rendered + " " + units[i]
}

// parseCPU builds the single CPU component from lscpu output.
func parseCPU(out string) (Component, bool) {
	fields := parseColonFields(out)
	model := fields["model name"]
	arch := fields["architecture"]
	if model == "" && arch == "" {
		return Component{}, false
	}
	name := model
	if name == "" {
		name = arch
	}

	sockets := atoiDefault(fields["socket(s)"], 0)
	coresPerSocket := atoiDefault(fields["core(s) per socket"], 0)
	threadsPerCore := atoiDefault(fields["thread(s) per core"], 0)
	totalCPUs := atoiDefault(fields["cpu(s)"], 0)
	if sockets == 0 && coresPerSocket > 0 {
		sockets = 1
	}
	cores := sockets * coresPerSocket
	if cores == 0 {
		cores = totalCPUs
	}
	threads := cores * threadsPerCore
	if threads == 0 {
		threads = totalCPUs
	}

	var parts []string
	if sockets > 0 {
		parts = append(parts, fmt.Sprintf("%d socket(s)", sockets))
	}
	if cores > 0 {
		parts = append(parts, fmt.Sprintf("%d core(s)", cores))
	}
	if threads > 0 {
		parts = append(parts, fmt.Sprintf("%d thread(s)", threads))
	}

	// CPU serial numbers live in SMBIOS and need root dmidecode; they are a
	// documented ceiling, never faked.
	return Component{
		Kind:   "cpu",
		Name:   name,
		Detail: strings.Join(parts, ", "),
		Extra:  arch,
	}, true
}

// parseMemory builds the single memory component from /proc/meminfo.
func parseMemory(out string) (Component, bool) {
	fields := parseColonFields(out)
	kb := firstInt(fields["memtotal"])
	if kb <= 0 {
		return Component{}, false
	}
	// Per-DIMM size, count and serial need root dmidecode; only the total is
	// readable unprivileged.
	return Component{
		Kind: "memory",
		Name: "System memory",
		Size: humanizeBytes(kb * 1024),
	}, true
}

// quotedFields extracts the double-quoted fields of a machine-readable lspci
// line, unescaping \" and \\.
func quotedFields(line string) []string {
	var fields []string
	var b strings.Builder
	inQuote := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case !inQuote && c == '"':
			inQuote = true
			b.Reset()
		case inQuote && c == '\\' && i+1 < len(line):
			i++
			b.WriteByte(line[i])
		case inQuote && c == '"':
			inQuote = false
			fields = append(fields, b.String())
		case inQuote:
			b.WriteByte(c)
		}
	}
	return fields
}

// isDisplayClass reports whether a PCI class string is a display or 3D
// controller (class codes 0300, 0302 and 0380).
func isDisplayClass(class string) bool {
	lower := strings.ToLower(class)
	return strings.Contains(lower, "vga compatible controller") ||
		strings.Contains(lower, "3d controller") ||
		strings.Contains(lower, "display controller") ||
		strings.Contains(class, "[0300]") ||
		strings.Contains(class, "[0302]") ||
		strings.Contains(class, "[0380]")
}

// parsePCIGPUs extracts display/3D controllers from `lspci -mm -nn` in the
// order lspci printed them.
func parsePCIGPUs(out string) []Component {
	var gpus []Component
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := quotedFields(line)
		if len(fields) < 3 || !isDisplayClass(fields[0]) {
			continue
		}
		vendor, device := fields[1], fields[2]
		name := device
		if name == "" {
			name = "GPU at " + strings.Fields(line)[0]
		}
		component := Component{
			Kind:   "gpu",
			Name:   name,
			Detail: strings.TrimSpace(vendor + " " + device),
		}
		if len(fields) > 3 {
			component.Extra = "subsystem: " + strings.Join(fields[3:], " ")
		}
		gpus = append(gpus, component)
	}
	return gpus
}

// cleanNVMLValue drops nvidia-smi's "[N/A]" placeholder.
func cleanNVMLValue(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "[N/A]") || strings.EqualFold(value, "N/A") {
		return ""
	}
	return value
}

// parseNvidiaSMI parses `nvidia-smi --query-gpu=name,memory.total,serial
// --format=csv,noheader` rows. Names are prefixed with NVIDIA so they stay
// distinct from lspci rows.
func parseNvidiaSMI(out string) []Component {
	var gpus []Component
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cols := strings.SplitN(line, ",", 3)
		if len(cols) < 2 {
			// Plain error text is not a GPU row.
			continue
		}
		name := strings.TrimSpace(cols[0])
		if name == "" {
			continue
		}
		if !strings.HasPrefix(strings.ToUpper(name), "NVIDIA") {
			name = "NVIDIA " + name
		}
		component := Component{Kind: "gpu", Name: name, Detail: "nvidia-smi"}
		component.Size = cleanNVMLValue(cols[1])
		if len(cols) > 2 {
			component.Serial = cleanNVMLValue(cols[2])
		}
		gpus = append(gpus, component)
	}
	return gpus
}

// parsePairs parses lsblk -P `KEY="value"` pairs. Values may contain spaces and
// escaped quotes (\" or \x22); unquoted values run to the next space.
func parsePairs(line string) map[string]string {
	pairs := make(map[string]string)
	i := 0
	for i < len(line) {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		start := i
		for i < len(line) && line[i] != '=' {
			i++
		}
		if i >= len(line) {
			break
		}
		key := strings.TrimSpace(line[start:i])
		i++ // '='
		if i >= len(line) || line[i] != '"' {
			start = i
			for i < len(line) && line[i] != ' ' {
				i++
			}
			pairs[key] = line[start:i]
			continue
		}
		i++ // opening quote
		var b strings.Builder
		for i < len(line) {
			c := line[i]
			if c == '\\' && i+1 < len(line) {
				next := line[i+1]
				switch next {
				case '"', '\\':
					b.WriteByte(next)
					i += 2
					continue
				case 'x':
					if i+3 < len(line) {
						if v, err := strconv.ParseUint(line[i+2:i+4], 16, 8); err == nil {
							b.WriteByte(byte(v))
							i += 4
							continue
						}
					}
				}
				b.WriteByte(c)
				i++
				continue
			}
			if c == '"' {
				i++
				break
			}
			b.WriteByte(c)
			i++
		}
		pairs[key] = b.String()
	}
	return pairs
}

// isRealDisk keeps only physical disk rows: loop, ram, rom, cdrom and zram
// pseudo devices are skipped.
func isRealDisk(name, kind string) bool {
	if !strings.EqualFold(kind, "disk") {
		return false
	}
	lower := strings.ToLower(name)
	for _, prefix := range []string{"loop", "ram", "zram", "sr", "fd"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

// normalizeDiskSize keeps lsblk's already-human size or humanizes raw bytes.
func normalizeDiskSize(size string) string {
	size = strings.TrimSpace(size)
	if size == "" {
		return ""
	}
	if bytes, err := strconv.ParseInt(size, 10, 64); err == nil {
		return humanizeBytes(bytes)
	}
	return size
}

// diskMedia labels a disk as rotational or solid-state when ROTA is known.
func diskMedia(rota, transport string) string {
	switch strings.TrimSpace(rota) {
	case "1":
		return "rotational (HDD)"
	case "0":
		return "solid-state (SSD)"
	}
	return strings.TrimSpace(transport)
}

// parseDisks parses `lsblk -d -P` rows and sorts the components by device name
// for a deterministic payload.
func parseDisks(out string) []Component {
	var disks []Component
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "=") {
			continue
		}
		fields := parsePairs(line)
		name, kind := fields["NAME"], fields["TYPE"]
		if !isRealDisk(name, kind) {
			continue
		}
		component := Component{
			Kind:   "disk",
			Name:   "/dev/" + name,
			Detail: fields["MODEL"],
			Serial: fields["SERIAL"],
			Size:   normalizeDiskSize(fields["SIZE"]),
			Extra:  diskMedia(fields["ROTA"], fields["TRAN"]),
		}
		if component.Detail == "" {
			component.Detail = fields["TRAN"]
		}
		disks = append(disks, component)
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Name < disks[j].Name })
	return disks
}

// parseSystem builds the system identity component from the three DMI files.
// cat error lines are dropped; a serial is only reported when it was readable.
func parseSystem(out string) (Component, bool) {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "cat:") {
			continue
		}
		lines = append(lines, trimmed)
	}
	if len(lines) == 0 {
		return Component{}, false
	}
	component := Component{Kind: "system", Name: "System", Detail: lines[0]}
	if len(lines) > 1 {
		component.Name = lines[1]
	}
	if len(lines) > 2 {
		component.Serial = lines[2]
	}
	return component, true
}
