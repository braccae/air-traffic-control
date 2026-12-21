package alertsapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// Severities emitted by the rules, in display order.
const (
	SeverityCritical = "critical"
	SeverityWarning  = "warning"
)

// Alert kinds. Each kind names the rule that fired. A new kind must also join
// alertKinds in silences.go, the mute list: a kind the rules can emit but the
// list misses can never be silenced or acknowledged.
const (
	KindDiskUsage           = "disk_usage"
	KindPoolUsage           = "pool_usage"
	KindUPSOnBattery        = "ups_on_battery"
	KindUPSLowBattery       = "ups_low_battery"
	KindUPSOverloaded       = "ups_overloaded"
	KindCPUTemperature      = "cpu_temperature"
	KindMemoryUsage         = "memory_usage"
	KindSMARTHealth         = "smart_health"
	KindServiceFailed       = "service_failed"
	KindMDRAIDDegraded      = "mdraid_degraded"
	KindMDRAIDFailed        = "mdraid_failed"
	KindCertificateExpiry   = "certificate_expiry"
	KindZFSPoolDegraded     = "zfs_pool_degraded"
	KindZFSPoolFailed       = "zfs_pool_failed"
	KindSecurityCritical    = "security_critical"
	KindSecurityWarning     = "security_warning"
	KindSensorCritical      = "sensor_critical"
	KindSensorWarning       = "sensor_warning"
	KindClockUnsynchronized = "clock_unsynchronized"
	KindRebootRequired      = "reboot_required"
	KindKernelUpdatePending = "kernel_update_pending"
)

// Default usage thresholds shared by the disk and pool rules: a resource at or
// above the warning threshold is a warning, at or above the critical one
// critical. Thresholds carries the values actually used for one evaluation.
const (
	UsageWarningPercent  = 90.0
	UsageCriticalPercent = 95.0
)

// Default CPU temperature thresholds: a reading at or above the warning
// threshold is a warning, at or above the critical one critical. Thresholds
// carries the values actually used for one evaluation, defaulted from these.
const (
	CPUTempWarningC  = 85.0
	CPUTempCriticalC = 95.0
)

// Fixed memory usage thresholds: at or above the warning threshold is a
// warning, at or above the critical one critical. Unlike the disk, pool and CPU
// temperature rules they are not configurable in this increment: no setting and
// no per-host override.
const (
	MemoryWarningPercent  = 90.0
	MemoryCriticalPercent = 95.0
)

// telemetryMaxAge bounds how old a cached telemetry row may be before it is
// ignored. The default Glances poll is 45s; five minutes tolerates missed
// polls but never alerts from ancient data.
const telemetryMaxAge = 5 * time.Minute

// Thresholds are the values that turn a reading into a warning or a critical
// alert: usage percentages for disks and pools, degrees Celsius for CPU
// temperature.
type Thresholds struct {
	DiskWarning  float64
	DiskCritical float64
	PoolWarning  float64
	PoolCritical float64
	CPUWarning   float64
	CPUCritical  float64
}

// DefaultThresholds returns the built-in thresholds: 90% warning and 95%
// critical for both disks and pools, 85°C warning and 95°C critical for the
// CPU temperature.
func DefaultThresholds() Thresholds {
	return Thresholds{
		DiskWarning:  UsageWarningPercent,
		DiskCritical: UsageCriticalPercent,
		PoolWarning:  UsageWarningPercent,
		PoolCritical: UsageCriticalPercent,
		CPUWarning:   CPUTempWarningC,
		CPUCritical:  CPUTempCriticalC,
	}
}

// Validate rejects values that cannot produce a sensible alert: disk and pool
// percentages must be finite numbers in (0, 100], CPU temperatures finite
// numbers in (0, 150], and each warning must be strictly below its critical
// threshold. The error names the offending field.
func (t Thresholds) Validate() error {
	for _, field := range []struct {
		name  string
		value float64
	}{
		{"diskWarning", t.DiskWarning},
		{"diskCritical", t.DiskCritical},
		{"poolWarning", t.PoolWarning},
		{"poolCritical", t.PoolCritical},
	} {
		if math.IsNaN(field.value) || math.IsInf(field.value, 0) || field.value <= 0 || field.value > 100 {
			return fmt.Errorf("%s must be a finite number in (0, 100]", field.name)
		}
	}
	for _, field := range []struct {
		name  string
		value float64
	}{
		{"cpuWarning", t.CPUWarning},
		{"cpuCritical", t.CPUCritical},
	} {
		if math.IsNaN(field.value) || math.IsInf(field.value, 0) || field.value <= 0 || field.value > 150 {
			return fmt.Errorf("%s must be a finite number in (0, 150]", field.name)
		}
	}
	if t.DiskWarning >= t.DiskCritical {
		return fmt.Errorf("diskWarning must be < diskCritical")
	}
	if t.PoolWarning >= t.PoolCritical {
		return fmt.Errorf("poolWarning must be < poolCritical")
	}
	if t.CPUWarning >= t.CPUCritical {
		return fmt.Errorf("cpuWarning must be < cpuCritical")
	}
	return nil
}

// Cached host_section_cache sections evaluated by the rules.
const (
	sectionStorage = "storage"
	sectionUPS     = "ups"
	sectionDisks   = "disks"
	sectionService = "service"
	sectionMDRAID  = "mdraid"
	sectionIngress = "ingress"
	sectionSensors = "sensors"
)

// sectionTelemetry is a pseudo-section key, not a host_section_cache row: the
// API fills it from host_telemetry_cache (the opaque telemetry blob) so the
// telemetry rule goes through the same sections map as the cached sections.
const sectionTelemetry = "telemetry"

// Alert is one rule violation for one host resource. Source names the mount
// point, pool or UPS device the alert is about.
type Alert struct {
	HostID     string `json:"hostId"`
	Hostname   string `json:"hostname"`
	Datacenter string `json:"datacenter"`
	Severity   string `json:"severity"`
	Kind       string `json:"kind"`
	Source     string `json:"source"`
	Message    string `json:"message"`
	// Silenced is set when an active silence mutes this alert. It is omitted
	// from the wire payload when false.
	Silenced bool `json:"silenced,omitempty"`
	// Acknowledged is set when an active acknowledgment mutes this alert. It
	// is omitted from the wire payload when false.
	Acknowledged bool `json:"acknowledged,omitempty"`
	// Maintained is set when a maintenance window covers the host. It is
	// omitted from the wire payload when false.
	Maintained bool `json:"maintained,omitempty"`
}

// Muted reports whether a silence, an acknowledgment or maintenance mutes this
// alert: it stays visible and counted, but the notifier does not deliver it.
func (a Alert) Muted() bool { return a.Silenced || a.Acknowledged || a.Maintained }

// hostMeta is the host identity copied into every alert it produces.
type hostMeta struct {
	hostID     string
	hostname   string
	datacenter string
}

func (m hostMeta) alert(severity, kind, source, message string) Alert {
	return Alert{
		HostID:     m.hostID,
		Hostname:   m.hostname,
		Datacenter: m.datacenter,
		Severity:   severity,
		Kind:       kind,
		Source:     source,
		Message:    message,
	}
}

// Evaluate inspects one host's cached sections and returns its alerts and
// decode warnings.
//
// A section absent from sections is skipped silently. A malformed or partial
// payload yields a warning, never an error, so one bad host cannot take the
// whole snapshot down. Unknown fields are ignored. The returned slices are
// always non-nil and sorted (alerts by severity, then host, kind and source;
// warnings lexicographically).
func Evaluate(host hostcache.NodeRecord, sections map[string]json.RawMessage) ([]Alert, []string) {
	return EvaluateWithThresholds(host, sections, DefaultThresholds())
}

// EvaluateWithThresholds is Evaluate with explicit thresholds for the disk,
// pool and CPU temperature rules. The UPS rules have no thresholds and are
// unaffected.
func EvaluateWithThresholds(host hostcache.NodeRecord, sections map[string]json.RawMessage, thresholds Thresholds) ([]Alert, []string) {
	meta := hostMeta{
		hostID:     host.ID,
		hostname:   hostDisplayName(host),
		datacenter: hostDatacenter(host.NodeJSON),
	}

	alerts := []Alert{}
	warnings := []string{}

	if raw, ok := sections[sectionStorage]; ok {
		a, w := evaluateStorage(meta, raw, thresholds)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionUPS]; ok {
		a, w := evaluateUPS(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionDisks]; ok {
		a, w := evaluateDisks(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionService]; ok {
		a, w := evaluateService(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionMDRAID]; ok {
		a, w := evaluateMDRAID(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionIngress]; ok {
		a, w := evaluateIngress(meta, raw, time.Now())
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionZFS]; ok {
		a, w := evaluateZFS(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionSecurity]; ok {
		a, w := evaluateSecurity(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionSensors]; ok {
		a, w := evaluateSensors(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionClock]; ok {
		a, w := evaluateClock(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionKernel]; ok {
		a, w := evaluateKernel(meta, raw)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}
	if raw, ok := sections[sectionTelemetry]; ok {
		a, w := evaluateTelemetry(meta, raw, thresholds)
		alerts = append(alerts, a...)
		warnings = append(warnings, w...)
	}

	sortAlerts(alerts)
	warnings = sortedUnique(warnings)
	return alerts, warnings
}

// severityRank orders severities for output: critical first, then warning.
func severityRank(severity string) int {
	switch severity {
	case SeverityCritical:
		return 0
	case SeverityWarning:
		return 1
	default:
		return 2
	}
}

// sortAlerts puts alerts in their deterministic wire order: severity rank,
// then hostname, kind, source, host id and message.
func sortAlerts(alerts []Alert) {
	sort.SliceStable(alerts, func(i, j int) bool {
		a, b := alerts[i], alerts[j]
		if ra, rb := severityRank(a.Severity), severityRank(b.Severity); ra != rb {
			return ra < rb
		}
		if a.Hostname != b.Hostname {
			return a.Hostname < b.Hostname
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.HostID != b.HostID {
			return a.HostID < b.HostID
		}
		return a.Message < b.Message
	})
}

// sortedUnique sorts values and drops duplicates.
func sortedUnique(values []string) []string {
	sort.Strings(values)
	out := values[:0]
	for i, value := range values {
		if i == 0 || value != values[i-1] {
			out = append(out, value)
		}
	}
	return out
}

// usageSeverity maps a usage percentage onto a severity, or "" below the
// warning threshold.
func usageSeverity(percent, warning, critical float64) string {
	switch {
	case percent >= critical:
		return SeverityCritical
	case percent >= warning:
		return SeverityWarning
	default:
		return ""
	}
}

// thresholdFor returns the percentage that triggered severity.
func thresholdFor(severity string, warning, critical float64) float64 {
	if severity == SeverityCritical {
		return critical
	}
	return warning
}

// formatThreshold renders a threshold without trailing zeros ("90", "90.5").
func formatThreshold(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// clampPercent clamps a percentage to [0,100] and rounds it to two decimals so
// threshold comparisons are not decided by floating point noise.
func clampPercent(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	value = math.Max(0, math.Min(100, value))
	return math.Round(value*100) / 100
}

// percentOf returns used/size as a clamped percentage.
func percentOf(used, size float64) float64 {
	if size <= 0 {
		return 0
	}
	return clampPercent(used / size * 100)
}

// sizeUnits maps the suffix findmnt and zpool use for human-readable sizes
// onto binary multipliers ("1.8T" is 1.8 TiB).
var sizeUnits = map[string]float64{
	"":  1,
	"B": 1,
	"K": 1 << 10,
	"M": 1 << 20,
	"G": 1 << 30,
	"T": 1 << 40,
	"P": 1 << 50,
	"E": 1 << 60,
}

// parseSizeBytes parses a human-readable size such as "1.8T", "512M", "1.5GiB"
// or "1024" into bytes. It reports false for anything it cannot read.
func parseSizeBytes(text string) (float64, bool) {
	text = strings.TrimSpace(text)
	end := 0
	for end < len(text) && ((text[end] >= '0' && text[end] <= '9') || text[end] == '.') {
		end++
	}
	if end == 0 {
		return 0, false
	}
	value, err := strconv.ParseFloat(text[:end], 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	unit := strings.ToUpper(strings.TrimSpace(text[end:]))
	unit = strings.TrimSuffix(unit, "B")
	unit = strings.TrimSuffix(unit, "I")
	multiplier, ok := sizeUnits[unit]
	if !ok {
		return 0, false
	}
	return value * multiplier, true
}

// parsePercentText parses "53%" or "53" into a percentage.
func parsePercentText(text string) (float64, bool) {
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "%"))
	if text == "" {
		return 0, false
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

// ---------------------------------------------------------------------------
// host metadata
// ---------------------------------------------------------------------------

// hostDisplayName is the display name used in alerts, falling back from the
// human name to the short name and finally the id.
func hostDisplayName(host hostcache.NodeRecord) string {
	for _, candidate := range []string{host.Name, host.ShortName, host.ID} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return "unknown"
}

// hostDatacenter extracts the datacenter from node_json. A malformed blob
// falls back to an empty field instead of failing the host.
func hostDatacenter(nodeJSON json.RawMessage) string {
	var meta struct {
		Datacenter string `json:"datacenter"`
	}
	if len(nodeJSON) > 0 {
		_ = json.Unmarshal(nodeJSON, &meta)
	}
	return strings.TrimSpace(meta.Datacenter)
}

// ---------------------------------------------------------------------------
// storage section
// ---------------------------------------------------------------------------

// storagePayload is the cached "storage" section written by the read-only
// storage handler: raw command output kept as strings.
type storagePayload struct {
	Findmnt   json.RawMessage `json:"findmnt"`
	ZpoolList json.RawMessage `json:"zpoolList"`
}

func evaluateStorage(meta hostMeta, raw json.RawMessage, thresholds Thresholds) ([]Alert, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, []string{"storage section is empty"}
	}
	// The store writes [] for an empty blob; it carries no storage data.
	if bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("[]")) {
		return nil, nil
	}
	var payload storagePayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, []string{fmt.Sprintf("storage section: %v", err)}
	}

	alerts := []Alert{}
	warnings := []string{}

	a, w := evaluateMountUsage(meta, payload.Findmnt, thresholds.DiskWarning, thresholds.DiskCritical)
	alerts = append(alerts, a...)
	warnings = append(warnings, w...)

	a, w = evaluatePoolUsage(meta, payload.ZpoolList, thresholds.PoolWarning, thresholds.PoolCritical)
	alerts = append(alerts, a...)
	warnings = append(warnings, w...)

	return alerts, warnings
}

// decodeStringField decodes a cached command-output field. It reports whether
// the field was present, and a warning when it was present with a wrong type.
func decodeStringField(raw json.RawMessage) (value string, present bool, warning string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, ""
	}
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", true, "expected a string"
	}
	return value, true, ""
}

// decodeScalarText decodes a string or number field into its text form.
func decodeScalarText(raw json.RawMessage) (string, bool, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, ""
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		return text, true, ""
	}
	var number json.Number
	if err := json.Unmarshal(trimmed, &number); err == nil {
		return number.String(), true, ""
	}
	return "", false, "expected a string or number"
}

// findmntEntry is one filesystem mount from `findmnt -J -l`. Capacity fields
// are kept raw so one malformed value only costs that mount.
type findmntEntry struct {
	Target string          `json:"target"`
	Source string          `json:"source"`
	FSType string          `json:"fstype"`
	Size   json.RawMessage `json:"size"`
	Used   json.RawMessage `json:"used"`
	UsePct json.RawMessage `json:"use%"`
}

func evaluateMountUsage(meta hostMeta, raw json.RawMessage, warnAt, critAt float64) ([]Alert, []string) {
	text, present, warning := decodeStringField(raw)
	if warning != "" {
		return nil, []string{"storage findmnt: " + warning}
	}
	if !present || strings.TrimSpace(text) == "" {
		return nil, nil
	}

	entries, err := decodeFindmnt(text)
	if err != nil {
		return nil, []string{"storage findmnt: " + err.Error()}
	}

	alerts := []Alert{}
	warnings := []string{}
	for i, entryRaw := range entries {
		var entry findmntEntry
		if err := json.Unmarshal(entryRaw, &entry); err != nil {
			warnings = append(warnings, fmt.Sprintf("storage findmnt entry %d: %v", i, err))
			continue
		}
		source := strings.TrimSpace(entry.Target)
		if source == "" {
			source = strings.TrimSpace(entry.Source)
		}
		if source == "" {
			warnings = append(warnings, fmt.Sprintf("storage findmnt entry %d: missing target and source", i))
			continue
		}

		percent, ok, warning := mountUsagePercent(entry)
		if warning != "" {
			warnings = append(warnings, fmt.Sprintf("storage findmnt %s: %s", source, warning))
			continue
		}
		if !ok {
			continue
		}
		severity := usageSeverity(percent, warnAt, critAt)
		if severity == "" {
			continue
		}
		alerts = append(alerts, meta.alert(severity, KindDiskUsage, source,
			fmt.Sprintf("mount %s is %.1f%% full (%s threshold %s%%)", source, percent, severity, formatThreshold(thresholdFor(severity, warnAt, critAt)))))
	}
	return alerts, warnings
}

// decodeFindmnt accepts both `findmnt -J` shapes: {"filesystems":[...]} and a
// bare array of mount entries.
func decodeFindmnt(text string) ([]json.RawMessage, error) {
	trimmed := []byte(strings.TrimSpace(text))
	var entries []json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err == nil {
		return entries, nil
	}
	var doc struct {
		Filesystems []json.RawMessage `json:"filesystems"`
	}
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("not valid findmnt JSON")
	}
	return doc.Filesystems, nil
}

// mountUsagePercent derives one mount's used percentage, preferring the
// used/size pair and falling back to findmnt's use% string. A mount without
// capacity fields is skipped silently; a malformed one is a warning.
func mountUsagePercent(entry findmntEntry) (float64, bool, string) {
	size, sizeOK, sizeWarning := parseSizeField(entry.Size)
	if sizeWarning != "" {
		return 0, false, "malformed size: " + sizeWarning
	}
	used, usedOK, usedWarning := parseSizeField(entry.Used)
	if usedWarning != "" {
		return 0, false, "malformed used: " + usedWarning
	}
	if sizeOK && usedOK {
		if size <= 0 {
			return 0, false, ""
		}
		return percentOf(used, size), true, ""
	}

	text, pctOK, pctWarning := decodeScalarText(entry.UsePct)
	if pctWarning != "" {
		return 0, false, "malformed use%: " + pctWarning
	}
	if pctOK {
		if percent, ok := parsePercentText(text); ok {
			return clampPercent(percent), true, ""
		}
		return 0, false, fmt.Sprintf("unreadable use%% value %q", text)
	}
	return 0, false, ""
}

// parseSizeField decodes a raw size field into bytes.
func parseSizeField(raw json.RawMessage) (float64, bool, string) {
	text, present, warning := decodeScalarText(raw)
	if warning != "" {
		return 0, false, warning
	}
	if !present {
		return 0, false, ""
	}
	value, ok := parseSizeBytes(text)
	if !ok {
		return 0, false, fmt.Sprintf("unreadable size %q", text)
	}
	return value, true, ""
}

func evaluatePoolUsage(meta hostMeta, raw json.RawMessage, warnAt, critAt float64) ([]Alert, []string) {
	text, present, warning := decodeStringField(raw)
	if warning != "" {
		return nil, []string{"storage zpoolList: " + warning}
	}
	if !present {
		return nil, nil
	}
	text = strings.TrimSpace(text)
	lower := strings.ToLower(text)
	if text == "" || strings.Contains(text, "NO_ZPOOL_LIST") || strings.Contains(lower, "no pools available") {
		return nil, nil
	}

	alerts := []Alert{}
	warnings := []string{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			// Header fragments and notes carry no pool row.
			continue
		}
		name := fields[0]
		if name == "NAME" || name == "-" {
			continue
		}
		if fields[1] == "-" || fields[2] == "-" {
			// Unavailable capacity columns are partial data, not garbage.
			continue
		}
		size, ok := parseSizeBytes(fields[1])
		if !ok {
			warnings = append(warnings, fmt.Sprintf("storage zpoolList: pool %q has unreadable size %q", name, fields[1]))
			continue
		}
		if size <= 0 {
			continue
		}
		allocated, ok := parseSizeBytes(fields[2])
		if !ok {
			warnings = append(warnings, fmt.Sprintf("storage zpoolList: pool %q has unreadable allocated %q", name, fields[2]))
			continue
		}
		percent := percentOf(allocated, size)
		severity := usageSeverity(percent, warnAt, critAt)
		if severity == "" {
			continue
		}
		alerts = append(alerts, meta.alert(severity, KindPoolUsage, name,
			fmt.Sprintf("pool %s is %.1f%% full (%s threshold %s%%)", name, percent, severity, formatThreshold(thresholdFor(severity, warnAt, critAt)))))
	}
	return alerts, warnings
}

// ---------------------------------------------------------------------------
// ups section
// ---------------------------------------------------------------------------

// upsDevice is the subset of one cached UPS device the rules need.
type upsDevice struct {
	Name       string
	OnBattery  bool
	LowBattery bool
	Overloaded bool
}

func evaluateUPS(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	devices, warnings := decodeUPSDevices(raw)

	alerts := []Alert{}
	for _, device := range devices {
		if device.OnBattery {
			alerts = append(alerts, meta.alert(SeverityWarning, KindUPSOnBattery, device.Name,
				fmt.Sprintf("UPS %s is running on battery", device.Name)))
		}
		if device.LowBattery {
			alerts = append(alerts, meta.alert(SeverityCritical, KindUPSLowBattery, device.Name,
				fmt.Sprintf("UPS %s reports a low battery", device.Name)))
		}
		if device.Overloaded {
			alerts = append(alerts, meta.alert(SeverityCritical, KindUPSOverloaded, device.Name,
				fmt.Sprintf("UPS %s is overloaded", device.Name)))
		}
	}
	return alerts, warnings
}

// decodeUPSDevices tolerantly decodes a cached ups section. Accepted shapes,
// matching the system/ups plugin and the UPS overview API:
//   - the plugin payload {"devices":[...],"source":"upsc","warnings":[...]}
//   - an envelope {"ups":{...}} or {"data":{...}}
//   - a bare array of devices
//
// Unknown fields are ignored; a malformed entry is skipped with a warning.
func decodeUPSDevices(raw json.RawMessage) ([]upsDevice, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, []string{"ups section is empty"}
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}

	var entries []json.RawMessage
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, []string{fmt.Sprintf("ups section: %v", err)}
		}
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, []string{fmt.Sprintf("ups section: %v", err)}
		}
		// Unwrap a RootKey/CollectionEnvelope wrapper first, one level only.
		for _, key := range []string{"ups", "data"} {
			inner, ok := obj[key]
			if !ok {
				continue
			}
			inner = bytes.TrimSpace(inner)
			if len(inner) == 0 || inner[0] != '{' {
				continue
			}
			var innerObj map[string]json.RawMessage
			if err := json.Unmarshal(inner, &innerObj); err == nil {
				obj = innerObj
				break
			}
		}
		devicesRaw, ok := obj["devices"]
		if !ok {
			return nil, []string{"ups section has no devices list"}
		}
		if err := json.Unmarshal(devicesRaw, &entries); err != nil {
			return nil, []string{"ups devices field is not a list"}
		}
	default:
		return nil, []string{"ups section is not a JSON object or device list"}
	}

	devices := []upsDevice{}
	warnings := []string{}
	for i, entryRaw := range entries {
		device, deviceWarnings := decodeUPSDevice(i, entryRaw)
		warnings = append(warnings, deviceWarnings...)
		if device.Name == "" {
			warnings = append(warnings, fmt.Sprintf("ups device %d: missing name, skipped", i))
			continue
		}
		devices = append(devices, device)
	}
	return devices, warnings
}

// decodeUPSDevice reads one device entry field by field so a wrong-typed
// field costs only that field instead of the whole device.
func decodeUPSDevice(index int, raw json.RawMessage) (upsDevice, []string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return upsDevice{}, []string{fmt.Sprintf("ups device %d: %v", index, err)}
	}

	device := upsDevice{}
	warnings := []string{}

	if field, ok := fields["name"]; ok {
		if err := json.Unmarshal(field, &device.Name); err != nil {
			warnings = append(warnings, fmt.Sprintf("ups device %d: name is not a string", index))
		}
		device.Name = strings.TrimSpace(device.Name)
	}

	label := fmt.Sprintf("ups device %d", index)
	if device.Name != "" {
		label = "ups device " + device.Name
	}

	readBool := func(key string, dst *bool) {
		field, ok := fields[key]
		if !ok {
			return
		}
		var value bool
		if err := json.Unmarshal(field, &value); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %s is not a boolean", label, key))
			return
		}
		*dst = value
	}
	readBool("onBattery", &device.OnBattery)
	readBool("lowBattery", &device.LowBattery)
	readBool("overloaded", &device.Overloaded)

	// Derive the flags from the status words too, so a partial payload that
	// only carries ups.status still surfaces battery/overload conditions.
	if field, ok := fields["status"]; ok {
		words, warning := decodeStatusWords(field)
		if warning != "" {
			warnings = append(warnings, fmt.Sprintf("%s: %s", label, warning))
		}
		for _, word := range words {
			switch strings.ToUpper(word) {
			case "OB":
				device.OnBattery = true
			case "LB":
				device.LowBattery = true
			case "OVER":
				device.Overloaded = true
			}
		}
	}

	return device, warnings
}

// decodeStatusWords accepts a JSON array of strings or one whitespace/comma
// separated string ("OL CHRG").
func decodeStatusWords(raw json.RawMessage) ([]string, string) {
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, ""
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return strings.FieldsFunc(one, func(r rune) bool {
			return r == ' ' || r == '\t' || r == ','
		}), ""
	}
	return nil, "status is not a string or a list of strings"
}

// ---------------------------------------------------------------------------
// service section
// ---------------------------------------------------------------------------

// maxServiceAlerts caps the failed-unit criticals one host can emit, so a host
// with a broken boot cannot storm the notifier. Units over the cap are counted
// in one aggregated warning.
const maxServiceAlerts = 20

// serviceUnit is the subset of one cached service unit the rule needs.
type serviceUnit struct {
	unit   string
	active string
	scope  string
}

// evaluateService judges the cached "service" section written by a
// system/service plugin read. Every unit whose active state is failed is one
// critical alert, deduplicated by scope and unit and capped at
// maxServiceAlerts; the hidden units are summarised in one warning.
func evaluateService(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	units, warning := decodeServiceUnits(raw)

	alerts := []Alert{}
	seen := make(map[string]struct{}, len(units))
	failed := 0
	for _, unit := range units {
		// Only the active state decides: sub may also read "failed" but
		// inactive/exited units are not failures.
		if !strings.EqualFold(unit.active, "failed") {
			continue
		}
		key := unit.scope + "\x00" + unit.unit
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		failed++
		if failed > maxServiceAlerts {
			continue
		}
		source := unit.unit
		message := fmt.Sprintf("Service %s failed", unit.unit)
		if unit.scope != "" && unit.scope != "system" {
			source = unit.scope + ":" + unit.unit
			message = fmt.Sprintf("Service %s failed (%s scope)", unit.unit, unit.scope)
		}
		alerts = append(alerts, meta.alert(SeverityCritical, KindServiceFailed, source, message))
	}

	warnings := []string{}
	if warning != "" {
		warnings = append(warnings, warning)
	}
	if hidden := failed - maxServiceAlerts; hidden > 0 {
		warnings = append(warnings, fmt.Sprintf("service: %d more failed units not shown", hidden))
	}
	return alerts, warnings
}

// decodeServiceUnits tolerantly extracts the unit list from a cached service
// section. Accepted shapes, matching the system/service plugin payload and the
// envelopes a generic plugin read may be wrapped in:
//   - {"manager":"systemd","services":[{"unit":...,"active":...,"sub":...,"scope":...}]}
//   - an envelope {"service":{...}} or {"data":{...}}
//   - a bare array of unit objects
//
// A missing, null or empty section is quiet: no data is not a failure. Unknown
// fields are ignored. A wrong-typed or undecodable section is one warning,
// never an error or a panic, and malformed entries are counted in one warning.
func decodeServiceUnits(raw json.RawMessage) ([]serviceUnit, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, ""
	}

	var entries []json.RawMessage
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, fmt.Sprintf("service section: %v", err)
		}
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, fmt.Sprintf("service section: %v", err)
		}
		// Unwrap a RootKey/CollectionEnvelope wrapper first, one level only.
		for _, key := range []string{"service", "data"} {
			inner, ok := obj[key]
			if !ok {
				continue
			}
			inner = bytes.TrimSpace(inner)
			if len(inner) == 0 || inner[0] != '{' {
				continue
			}
			var innerObj map[string]json.RawMessage
			if err := json.Unmarshal(inner, &innerObj); err == nil {
				obj = innerObj
				break
			}
		}
		servicesRaw, ok := obj["services"]
		if !ok {
			// An empty object (or one without the list) carries no units.
			return nil, ""
		}
		if err := json.Unmarshal(servicesRaw, &entries); err != nil {
			return nil, "service section: services field is not a list"
		}
	default:
		return nil, "service section is not a JSON object or unit list"
	}

	units := []serviceUnit{}
	malformed := 0
	for _, entryRaw := range entries {
		unit, ok := decodeServiceUnit(entryRaw)
		if !ok {
			malformed++
			continue
		}
		units = append(units, unit)
	}
	if malformed > 0 {
		return units, fmt.Sprintf("service section: %d malformed entries skipped", malformed)
	}
	return units, ""
}

// decodeServiceUnit reads one unit entry field by field. It reports false for
// a non-object entry, a wrong-typed field or an entry with no unit name.
func decodeServiceUnit(raw json.RawMessage) (serviceUnit, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return serviceUnit{}, false
	}
	unit := serviceUnit{}
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"unit", &unit.unit},
		{"active", &unit.active},
		{"scope", &unit.scope},
	} {
		value, ok := fields[field.key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(value, field.dst); err != nil {
			return serviceUnit{}, false
		}
	}
	unit.unit = strings.TrimSpace(unit.unit)
	unit.active = strings.TrimSpace(unit.active)
	unit.scope = strings.ToLower(strings.TrimSpace(unit.scope))
	return unit, unit.unit != ""
}

// ---------------------------------------------------------------------------
// disks section
// ---------------------------------------------------------------------------

// diskEntry is the subset of one cached disk the SMART rule needs.
type diskEntry struct {
	name        string
	deviceType  string
	smartStatus string
}

// evaluateDisks judges the per-disk SMART verdicts in a cached disks section.
// One critical alert is emitted per FAILED disk, and at most one aggregated
// warning per host for disks whose health is unknown, so a host without
// smartctl cannot storm the notifier. The smartHealth summary is deliberately
// ignored: the per-disk statuses are the ground truth and trusting both would
// double count.
func evaluateDisks(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	entries, warnings := decodeDiskEntries(raw)

	alerts := []Alert{}
	unknown := 0
	for i, entryRaw := range entries {
		entry, warning := decodeDiskEntry(i, entryRaw)
		if warning != "" {
			warnings = append(warnings, warning)
			continue
		}
		if entry.deviceType != "disk" {
			// Partitions, rom and loop devices carry no drive health.
			continue
		}
		name := strings.TrimSpace(entry.name)
		source := name
		if source == "" {
			source = fmt.Sprintf("disk[%d]", i)
		}
		status := strings.ToUpper(strings.TrimSpace(entry.smartStatus))
		switch {
		case strings.HasPrefix(status, "PASSED"), status == "KERNEL SYSFS: LIVE":
			// Healthy, including the legacy "PASSED (0 Errors)" text and the
			// kernel-sysfs marker used when smartctl is absent.
		case strings.HasPrefix(status, "FAILED"):
			alerts = append(alerts, meta.alert(SeverityCritical, KindSMARTHealth, source,
				fmt.Sprintf("SMART health FAILED on disk %s", source)))
		default:
			// UNKNOWN, any other non-empty value, an empty value or a missing
			// smartStatus all mean no trustworthy verdict.
			unknown++
		}
	}
	if unknown > 0 {
		noun := "disks"
		if unknown == 1 {
			noun = "disk"
		}
		alerts = append(alerts, meta.alert(SeverityWarning, KindSMARTHealth, "smart",
			fmt.Sprintf("SMART health unknown for %d %s", unknown, noun)))
	}
	return alerts, warnings
}

// decodeDiskEntries tolerantly extracts the disk list from a cached disks
// section. Accepted shapes, matching the disk/smart plugin and the legacy
// read-only handler:
//   - the payload {"disks":[...],"smartAvailable":true,"smartHealth":{...}}
//   - an envelope {"data":{"disks":[...]}}
//   - a bare array of disks
//
// Unknown fields are ignored. A malformed section is a warning, never an error.
func decodeDiskEntries(raw json.RawMessage) ([]json.RawMessage, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, []string{"disks section is empty"}
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}

	var entries []json.RawMessage
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, []string{fmt.Sprintf("disks section: %v", err)}
		}
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, []string{fmt.Sprintf("disks section: %v", err)}
		}
		// Unwrap a {"data":{...}} envelope one level only.
		if inner, ok := obj["data"]; ok {
			inner = bytes.TrimSpace(inner)
			if len(inner) > 0 && inner[0] == '{' {
				var innerObj map[string]json.RawMessage
				if err := json.Unmarshal(inner, &innerObj); err == nil {
					obj = innerObj
				}
			}
		}
		disksRaw, ok := obj["disks"]
		if !ok {
			return nil, []string{"disks section has no disks list"}
		}
		if err := json.Unmarshal(disksRaw, &entries); err != nil {
			return nil, []string{"disks list is not a list"}
		}
	default:
		return nil, []string{"disks section is not a JSON object or disk list"}
	}
	return entries, nil
}

// decodeDiskEntry reads one entry field by field. A non-object entry or a
// wrong-typed field skips only that entry with a deterministic warning.
func decodeDiskEntry(index int, raw json.RawMessage) (diskEntry, string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return diskEntry{}, fmt.Sprintf("disks entry %d: %v", index, err)
	}
	entry := diskEntry{}
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"name", &entry.name},
		{"type", &entry.deviceType},
		{"smartStatus", &entry.smartStatus},
	} {
		value, ok := fields[field.key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(value, field.dst); err != nil {
			return diskEntry{}, fmt.Sprintf("disks entry %d: %s is not a string", index, field.key)
		}
	}
	return entry, ""
}

// ---------------------------------------------------------------------------
// mdraid section
// ---------------------------------------------------------------------------

// mdraidArray is the subset of one cached md array the rule needs. Rebuild
// stays raw: any non-null value means a rebuild is in progress.
type mdraidArray struct {
	Name           string          `json:"name"`
	State          []string        `json:"state"`
	RaidDevices    int             `json:"raidDevices"`
	WorkingDevices int             `json:"workingDevices"`
	FailedDevices  int             `json:"failedDevices"`
	Degraded       bool            `json:"degraded"`
	Rebuild        json.RawMessage `json:"rebuild"`
	Devices        []struct {
		Failed bool `json:"failed"`
	} `json:"devices"`
}

// rebuilding reports whether the array has a rebuild in progress. A rebuild is
// recovery: the array may be degraded while it runs, but redundancy is coming
// back, so it is not an alert.
func (a mdraidArray) rebuilding() bool {
	trimmed := bytes.TrimSpace(a.Rebuild)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// inactive reports whether a kernel state word marks the array inactive.
func (a mdraidArray) inactive() bool {
	for _, word := range a.State {
		if strings.EqualFold(strings.TrimSpace(word), "inactive") {
			return true
		}
	}
	return false
}

// failedMembers counts failed members, never trusting a smaller failedDevices
// field: the device flags are the ground truth.
func (a mdraidArray) failedMembers() int {
	failed := a.FailedDevices
	counted := 0
	for _, member := range a.Devices {
		if member.Failed {
			counted++
		}
	}
	if counted > failed {
		return counted
	}
	return failed
}

// evaluateMDRAID judges one cached mdraid section: a degraded array is a
// warning, an inactive or device-less array a critical, and a rebuild in
// progress is recovery. At most one alert is emitted per array, so a mirror
// with several failed members cannot storm the notifier.
func evaluateMDRAID(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	arrays, warnings := decodeMDRAIDArrays(raw)

	alerts := []Alert{}
	for _, arr := range arrays {
		failed := arr.failedMembers()
		inactive := arr.inactive()
		switch {
		case inactive || arr.WorkingDevices == 0:
			reason := "is not running"
			if inactive {
				reason = "is inactive"
			}
			alerts = append(alerts, meta.alert(SeverityCritical, KindMDRAIDFailed, arr.Name,
				mdraidMessage(arr, reason, failed)))
		case arr.rebuilding():
			// Recovery, not an alert.
		case arr.Degraded:
			alerts = append(alerts, meta.alert(SeverityWarning, KindMDRAIDDegraded, arr.Name,
				mdraidMessage(arr, "is degraded", failed)))
		}
	}
	return alerts, warnings
}

// mdraidMessage renders one array alert: the reason, the redundancy pair and
// the failed member count when there is one.
func mdraidMessage(arr mdraidArray, reason string, failed int) string {
	message := fmt.Sprintf("md array %s %s: %d/%d devices working", arr.Name, reason, arr.WorkingDevices, arr.RaidDevices)
	switch failed {
	case 0:
	case 1:
		message += ", 1 failed member"
	default:
		message += fmt.Sprintf(", %d failed members", failed)
	}
	return message
}

// decodeMDRAIDArrays tolerantly decodes the cached mdraid payload
// {"source","arrays":[...],"summary":{...},"warnings":[...]}. Unknown fields
// are ignored, a malformed array entry is skipped with a warning, and a
// malformed section is a warning, never an error. Null or empty is quiet.
func decodeMDRAIDArrays(raw json.RawMessage) ([]mdraidArray, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, []string{"mdraid section is not a JSON object"}
	}
	var payload struct {
		Arrays []json.RawMessage `json:"arrays"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, []string{fmt.Sprintf("mdraid section: %v", err)}
	}

	arrays := []mdraidArray{}
	warnings := []string{}
	for i, entryRaw := range payload.Arrays {
		var arr mdraidArray
		if err := json.Unmarshal(entryRaw, &arr); err != nil {
			warnings = append(warnings, fmt.Sprintf("mdraid array %d: %v", i, err))
			continue
		}
		arr.Name = strings.TrimSpace(arr.Name)
		if arr.Name == "" {
			warnings = append(warnings, fmt.Sprintf("mdraid array %d: missing name, skipped", i))
			continue
		}
		arrays = append(arrays, arr)
	}
	return arrays, warnings
}

// ---------------------------------------------------------------------------
// zfs section
// ---------------------------------------------------------------------------

// zfsVdev is one row of a pool's config tree: a device, a mirror/raidz group
// or a section group (logs, cache, spares). Path is the row's ancestor names
// below the pool root plus its own name, so it reads tank/mirror-0/sdb.
type zfsVdev struct {
	Name  string
	State string
	Note  string
	Read  int64
	Write int64
	Cksum int64
	Path  []string
	Leaf  bool
}

// zfsPool is one pool stanza parsed from `zpool status`: the pool name, its
// state word, the errors line that follows its config tree and the tree's
// vdev rows in file order.
type zfsPool struct {
	Name   string
	State  string
	Errors string
	Vdevs  []zfsVdev
}

// zfsCriticalStates are the state words that mean a pool or vdev cannot serve
// its data safely. DEGRADED and OFFLINE still serve, so they only warn.
var zfsCriticalStates = map[string]bool{
	"FAULTED":   true,
	"UNAVAIL":   true,
	"REMOVED":   true,
	"SUSPENDED": true,
}

// evaluateZFS judges one cached zfs section (the storage/zfs Read payload):
// one alert per unhealthy pool plus one per unhealthy leaf vdev, so an
// otherwise online pool still reports a disk with checksum errors. A payload
// that cannot be judged (NO_ZPOOL, empty, malformed, wrong type) is a warning,
// never a fake alert.
func evaluateZFS(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	status, warnings := decodeZFSStatus(raw)
	if status == "" {
		return []Alert{}, warnings
	}

	pools, parseWarnings := parseZpoolStatus(status)
	warnings = append(warnings, parseWarnings...)

	alerts := []Alert{}
	for _, pool := range pools {
		severity, kind, ok := zfsPoolSeverity(pool)
		if !ok {
			continue
		}
		alerts = append(alerts, meta.alert(severity, kind, pool.Name, zfsPoolMessage(pool)))
	}
	for _, pool := range pools {
		alerts = append(alerts, zfsVdevAlerts(meta, pool)...)
	}
	if warnings == nil {
		warnings = []string{}
	}
	return alerts, warnings
}

// zfsPoolSeverity maps one pool onto a severity and kind. The third result is
// false for a healthy pool, which produces nothing.
func zfsPoolSeverity(pool zfsPool) (severity, kind string, alert bool) {
	if zfsCriticalStates[pool.State] || pool.hasDataErrors() {
		return SeverityCritical, KindZFSPoolFailed, true
	}
	if pool.State == "ONLINE" {
		return "", "", false
	}
	// DEGRADED, OFFLINE and any state word we do not know still need an
	// operator: warn rather than guess that the pool is healthy.
	return SeverityWarning, KindZFSPoolDegraded, true
}

// hasDataErrors reports whether the errors line is anything other than the
// clean "No known data errors" sentinel.
func (p zfsPool) hasDataErrors() bool {
	errors := strings.TrimSpace(p.Errors)
	return errors != "" && !strings.EqualFold(errors, "No known data errors")
}

// zfsPoolMessage renders one pool alert: the pool name, its state and, when
// there are data errors, the errors line.
func zfsPoolMessage(pool zfsPool) string {
	message := fmt.Sprintf("ZFS pool %s is %s", pool.Name, pool.State)
	if pool.hasDataErrors() {
		message += ": " + strings.TrimSpace(pool.Errors)
	}
	return message
}

// zfsVdevAlerts judges the leaf vdevs of one pool's config tree. The source is
// the pool plus the vdev path, so it names the device to replace.
func zfsVdevAlerts(meta hostMeta, pool zfsPool) []Alert {
	alerts := []Alert{}
	for _, vdev := range pool.Vdevs {
		if !vdev.Leaf {
			continue
		}
		severity, kind, ok := zfsVdevSeverity(vdev)
		if !ok {
			continue
		}
		source := pool.Name + "/" + strings.Join(vdev.Path, "/")
		alerts = append(alerts, meta.alert(severity, kind, source, zfsVdevMessage(pool, vdev)))
	}
	return alerts
}

// zfsVdevSeverity maps one leaf vdev onto a severity and kind. A spare row
// (AVAIL, INUSE) or a section group without a state is skipped, a faulted
// state or any error counter is critical and any other non-ONLINE state warns.
// The third result is false for a healthy ONLINE leaf with no error counters.
func zfsVdevSeverity(vdev zfsVdev) (severity, kind string, alert bool) {
	switch vdev.State {
	case "", "AVAIL", "INUSE":
		return "", "", false
	}
	if zfsCriticalStates[vdev.State] || vdev.Read > 0 || vdev.Write > 0 || vdev.Cksum > 0 {
		return SeverityCritical, KindZFSPoolFailed, true
	}
	if vdev.State != "ONLINE" {
		return SeverityWarning, KindZFSPoolDegraded, true
	}
	return "", "", false
}

// zfsVdevMessage renders one vdev alert: the vdev and pool names, the state,
// any non-zero READ/WRITE/CKSUM counters and the note zpool printed after them.
func zfsVdevMessage(pool zfsPool, vdev zfsVdev) string {
	message := fmt.Sprintf("ZFS vdev %s in pool %s is %s", vdev.Name, pool.Name, vdev.State)
	counters := []string{}
	if vdev.Read > 0 {
		counters = append(counters, fmt.Sprintf("read %d", vdev.Read))
	}
	if vdev.Write > 0 {
		counters = append(counters, fmt.Sprintf("write %d", vdev.Write))
	}
	if vdev.Cksum > 0 {
		counters = append(counters, fmt.Sprintf("cksum %d", vdev.Cksum))
	}
	if len(counters) > 0 {
		message += " (" + strings.Join(counters, ", ") + ")"
	}
	if note := strings.TrimSpace(vdev.Note); note != "" {
		message += ": " + note
	}
	return message
}

// decodeZFSStatus tolerantly decodes the cached zfs payload and returns the
// zpool status text. The canonical shape is a direct object with a string
// zpoolStatus field; a missing or wrong-typed field, an empty value and the
// NO_ZPOOL sentinel (an unprivileged host with no passwordless sudo) are each
// one warning and no status, never an error.
func decodeZFSStatus(raw json.RawMessage) (string, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", []string{"zfs section is empty"}
	}
	if trimmed[0] != '{' {
		return "", []string{"zfs section is not a JSON object"}
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return "", []string{fmt.Sprintf("zfs section: %v", err)}
	}
	statusRaw, ok := payload["zpoolStatus"]
	if !ok {
		return "", []string{"zfs section: missing zpoolStatus"}
	}
	var status string
	if err := json.Unmarshal(statusRaw, &status); err != nil {
		return "", []string{"zfs section: zpoolStatus is not a string"}
	}

	status = strings.TrimSpace(status)
	switch status {
	case "":
		return "", []string{"zfs section: empty zpoolStatus"}
	case "NO_ZPOOL":
		return "", []string{"zfs section: zpool status unavailable (NO_ZPOOL)"}
	}
	return status, nil
}

// parseZpoolStatus parses `zpool status` text line by line: a "pool:" line
// starts a pool, the following "state:" line is its state, every "errors:" line
// belongs to the current pool and the "config:" tree between them is parsed
// into vdev rows. A pool without a state is skipped with a warning.
func parseZpoolStatus(status string) ([]zfsPool, []string) {
	pools := []zfsPool{}
	warnings := []string{}

	// vdevFrame is one open config row: its indent, its path and its row in
	// current.Vdevs (-1 for the pool root, which is not a vdev).
	type vdevFrame struct {
		indent    int
		path      []string
		vdevIndex int
	}
	var current *zfsPool
	stack := []vdevFrame{}
	inConfig := false

	flush := func() {
		if current == nil {
			return
		}
		if current.State == "" {
			warnings = append(warnings, fmt.Sprintf("zfs pool %s: missing state", current.Name))
		} else {
			pools = append(pools, *current)
		}
		current = nil
		stack = stack[:0]
		inConfig = false
	}

	for _, line := range strings.Split(status, "\n") {
		trimmed := strings.TrimSpace(line)
		fields := strings.Fields(trimmed)
		switch {
		case strings.HasPrefix(trimmed, "pool:"):
			flush()
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "pool:"))
			if name == "" {
				warnings = append(warnings, "zfs pool: missing name, skipped")
				continue
			}
			current = &zfsPool{Name: name, Vdevs: []zfsVdev{}}
		case strings.HasPrefix(trimmed, "state:"):
			if current == nil {
				continue
			}
			current.State = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(trimmed, "state:")))
		case strings.HasPrefix(trimmed, "errors:"):
			if current == nil {
				continue
			}
			current.Errors = strings.TrimSpace(strings.TrimPrefix(trimmed, "errors:"))
			inConfig = false
		case trimmed == "config:":
			if current == nil {
				continue
			}
			inConfig = true
			stack = stack[:0]
		case inConfig && len(fields) > 0:
			if fields[0] == "NAME" && len(fields) > 1 && fields[1] == "STATE" {
				continue // the NAME STATE READ WRITE CKSUM header
			}
			indent := vdevIndent(line)
			if len(stack) == 0 && fields[0] == current.Name {
				// The pool root row is not a vdev, only the tree's root.
				stack = append(stack, vdevFrame{indent: indent, vdevIndex: -1})
				continue
			}
			vdev, rowWarnings, ok := parseZFSVdevRow(fields)
			warnings = append(warnings, rowWarnings...)
			if !ok {
				warnings = append(warnings, fmt.Sprintf("zfs pool %s: malformed vdev row %q, skipped", current.Name, trimmed))
				continue
			}
			for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
				stack = stack[:len(stack)-1]
			}
			vdev.Path = []string{vdev.Name}
			if len(stack) > 0 {
				parent := &stack[len(stack)-1]
				if parent.vdevIndex >= 0 {
					current.Vdevs[parent.vdevIndex].Leaf = false
				}
				vdev.Path = append(append([]string{}, parent.path...), vdev.Name)
			}
			vdev.Leaf = true
			current.Vdevs = append(current.Vdevs, vdev)
			stack = append(stack, vdevFrame{indent: indent, path: vdev.Path, vdevIndex: len(current.Vdevs) - 1})
		}
	}
	flush()
	return pools, warnings
}

// parseZFSVdevRow parses one config row: a single field is a group row (logs,
// cache, spares) with no state, otherwise the second field is the state, the
// next three are READ/WRITE/CKSUM and the rest is a free-form note. The third
// result is false for a malformed row whose second field is numeric. A count
// that does not parse is a warning and counts as 0.
func parseZFSVdevRow(fields []string) (zfsVdev, []string, bool) {
	vdev := zfsVdev{Name: fields[0]}
	if len(fields) == 1 {
		return vdev, nil, true
	}
	if _, err := strconv.ParseFloat(fields[1], 64); err == nil {
		return zfsVdev{}, nil, false
	}
	vdev.State = strings.ToUpper(fields[1])
	if len(fields) > 5 {
		vdev.Note = strings.Join(fields[5:], " ")
	}

	warnings := []string{}
	counts := []*int64{&vdev.Read, &vdev.Write, &vdev.Cksum}
	for i, column := range []string{"read", "write", "cksum"} {
		if 2+i >= len(fields) {
			break
		}
		count, ok := parseZFSCount(fields[2+i])
		if !ok {
			warnings = append(warnings, fmt.Sprintf("zfs vdev %s: unparsable %s count %q, treated as 0", vdev.Name, column, fields[2+i]))
			continue
		}
		*counts[i] = count
	}
	return vdev, warnings, true
}

// zfsCountSuffixes maps zpool's abbreviated count suffixes onto their
// 1024-based multipliers.
var zfsCountSuffixes = map[byte]int64{'K': 1 << 10, 'M': 1 << 20, 'G': 1 << 30, 'T': 1 << 40}

// parseZFSCount parses a zpool counter: a decimal integer or an abbreviated
// value with an optional fraction and a K/M/G/T suffix (case-insensitive,
// 1024-based). The second result is false for a value zpool could not emit.
func parseZFSCount(value string) (int64, bool) {
	s := strings.TrimSpace(value)
	multiplier := int64(1)
	if n := len(s); n > 0 {
		if suffix, ok := zfsCountSuffixes[strings.ToUpper(s[n-1:])[0]]; ok {
			multiplier = suffix
			s = s[:n-1]
		}
	}
	number, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return int64(number * float64(multiplier)), true
}

// vdevIndent counts the leading whitespace characters of a config row: the
// tree is built from their relative depth, never a fixed level per vdev type.
func vdevIndent(line string) int {
	indent := 0
	for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
		indent++
	}
	return indent
}

// ---------------------------------------------------------------------------
// ingress section
// ---------------------------------------------------------------------------

// Certificate expiry thresholds, in days: a certificate at most
// certificateWarningDays from expiry is a warning, at most
// certificateCriticalDays (or already expired) is critical.
const (
	certificateWarningDays  = 21
	certificateCriticalDays = 7
)

// ingressCertificate is the subset of one cached certificate the rule needs.
type ingressCertificate struct {
	Path      string    `json:"path"`
	SubjectCN string    `json:"subjectCn"`
	NotAfter  time.Time `json:"notAfter"`
}

// identity names a certificate for alerting: the subject CN when there is one,
// else the file path. Renewal history (Let's Encrypt archive/) repeats the same
// identity, so it is also the dedupe key.
func (c ingressCertificate) identity() string {
	if cn := strings.TrimSpace(c.SubjectCN); cn != "" {
		return cn
	}
	return strings.TrimSpace(c.Path)
}

// evaluateIngress judges one cached ingress section: one alert per certificate
// identity, a warning at most 21 days out, a critical at most 7 days out or
// already expired. Only the newest NotAfter per identity is evaluated so an
// archived renewal copy cannot keep an old alert alive.
func evaluateIngress(meta hostMeta, raw json.RawMessage, now time.Time) ([]Alert, []string) {
	certs, warnings := decodeIngressCertificates(raw)

	newest := make(map[string]ingressCertificate, len(certs))
	order := make([]string, 0, len(certs))
	for _, cert := range certs {
		identity := cert.identity()
		if identity == "" {
			warnings = append(warnings, "ingress certificate: missing path and subject CN, skipped")
			continue
		}
		existing, seen := newest[identity]
		if !seen {
			order = append(order, identity)
		}
		if !seen || cert.NotAfter.After(existing.NotAfter) {
			newest[identity] = cert
		}
	}

	alerts := []Alert{}
	for _, identity := range order {
		cert := newest[identity]
		severity := certificateExpirySeverity(cert.NotAfter, now)
		if severity == "" {
			continue
		}
		alerts = append(alerts, meta.alert(severity, KindCertificateExpiry, identity,
			certificateExpiryMessage(identity, cert, now)))
	}
	if warnings == nil {
		warnings = []string{}
	}
	return alerts, warnings
}

// certificateExpirySeverity maps a NotAfter onto a severity, or "" when the
// certificate is more than certificateWarningDays away.
func certificateExpirySeverity(notAfter, now time.Time) string {
	remaining := notAfter.Sub(now)
	switch {
	case remaining <= 0:
		return SeverityCritical
	case remaining <= certificateCriticalDays*24*time.Hour:
		return SeverityCritical
	case remaining <= certificateWarningDays*24*time.Hour:
		return SeverityWarning
	default:
		return ""
	}
}

// certificateExpiryMessage renders one certificate alert with whole days, and
// "less than a day" when the remaining time is positive but under 24 hours. The
// path is appended only when it differs from the identity so a CN-based alert
// still names the file it came from.
func certificateExpiryMessage(identity string, cert ingressCertificate, now time.Time) string {
	message := fmt.Sprintf("certificate %s expired", identity)
	if remaining := cert.NotAfter.Sub(now); remaining > 0 {
		switch days := int(remaining.Hours() / 24); {
		case days == 0:
			message = fmt.Sprintf("certificate %s expires in less than a day", identity)
		case days == 1:
			message = fmt.Sprintf("certificate %s expires in 1 day", identity)
		default:
			message = fmt.Sprintf("certificate %s expires in %d days", identity, days)
		}
	}
	if path := strings.TrimSpace(cert.Path); path != "" && path != identity {
		message += " (" + path + ")"
	}
	return message
}

// decodeIngressCertificates tolerantly decodes a cached ingress section. The
// canonical shape is the network/ingress Snapshot
// {"certificates":[...],"routes":[...],"warnings":[...]}; one {"ingress":...}
// or {"data":...} envelope level is unwrapped like the other rules do. Unknown
// fields are ignored and a malformed section is a warning, never an error.
func decodeIngressCertificates(raw json.RawMessage) ([]ingressCertificate, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, []string{"ingress section is empty"}
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, []string{"ingress section is not a JSON object"}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, []string{fmt.Sprintf("ingress section: %v", err)}
	}
	for _, key := range []string{"ingress", "data"} {
		inner, ok := obj[key]
		if !ok {
			continue
		}
		inner = bytes.TrimSpace(inner)
		if len(inner) == 0 || inner[0] != '{' {
			continue
		}
		var innerObj map[string]json.RawMessage
		if err := json.Unmarshal(inner, &innerObj); err == nil {
			obj = innerObj
			break
		}
	}

	certsRaw, ok := obj["certificates"]
	if !ok {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(certsRaw, &entries); err != nil {
		return nil, []string{"ingress certificates field is not a list"}
	}

	certs := []ingressCertificate{}
	warnings := []string{}
	for i, entryRaw := range entries {
		var cert ingressCertificate
		if err := json.Unmarshal(entryRaw, &cert); err != nil {
			warnings = append(warnings, fmt.Sprintf("ingress certificate %d: %v", i, err))
			continue
		}
		if cert.NotAfter.IsZero() {
			label := strings.TrimSpace(cert.Path)
			if label == "" {
				label = fmt.Sprintf("#%d", i)
			}
			warnings = append(warnings, fmt.Sprintf("ingress certificate %s: missing notAfter", label))
			continue
		}
		certs = append(certs, cert)
	}
	return certs, warnings
}

// ---------------------------------------------------------------------------
// security section
// ---------------------------------------------------------------------------

// maxSecurityTitles caps the finding titles named in one security message.
const maxSecurityTitles = 3

// securityFinding is the subset of one cached finding the rule needs.
type securityFinding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Title    string `json:"title"`
}

// securityPayload is the subset of the cached security section (the
// system/security plugin's State) the rule reads. Unknown fields are ignored;
// the counts stay authoritative over the rows because the summary covers every
// finding before the plugin's list cap.
type securityPayload struct {
	Summary struct {
		Findings int `json:"findings"`
		Critical int `json:"critical"`
		Warning  int `json:"warning"`
		Info     int `json:"info"`
		Checks   int `json:"checks"`
	} `json:"summary"`
	Findings  []securityFinding `json:"findings"`
	Truncated bool              `json:"truncated"`
}

// evaluateSecurity judges one cached security section: at most one critical
// alert when the summary counts critical findings and at most one warning when
// it counts warning findings. Info findings never alert, and a payload that
// cannot be decoded is one warning, never a fake alert.
func evaluateSecurity(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	payload, err := decodeSecurityPayload(raw)
	if err != nil {
		return nil, []string{"security: cannot decode cached payload"}
	}

	alerts := []Alert{}
	if payload.Summary.Critical > 0 {
		alerts = append(alerts, meta.alert(SeverityCritical, KindSecurityCritical, "posture",
			securityMessage(payload, SeverityCritical)))
	}
	if payload.Summary.Warning > 0 {
		alerts = append(alerts, meta.alert(SeverityWarning, KindSecurityWarning, "posture",
			securityMessage(payload, SeverityWarning)))
	}
	return alerts, nil
}

// decodeSecurityPayload decodes a cached security section. Anything that is
// not a JSON object (including null, an array and an empty blob) is an error,
// so the caller can turn it into the one documented warning.
func decodeSecurityPayload(raw json.RawMessage) (securityPayload, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return securityPayload{}, fmt.Errorf("security section is not a JSON object")
	}
	var payload securityPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return securityPayload{}, err
	}
	return payload, nil
}

// securityMessage renders one security alert: the summary count, the severity,
// the distinct matching titles (at most three) and, when the summary counts
// more findings than are shown, how many are left. The truncated marker is
// appended only when the plugin capped its list.
func securityMessage(payload securityPayload, severity string) string {
	count := payload.Summary.Critical
	if severity == SeverityWarning {
		count = payload.Summary.Warning
	}
	noun := "findings"
	if count == 1 {
		noun = "finding"
	}
	message := fmt.Sprintf("%d %s security %s", count, severity, noun)

	titles := securityTitles(payload.Findings, severity)
	if len(titles) > 0 {
		message += ": " + strings.Join(titles, "; ")
		if more := count - len(titles); more > 0 {
			message += fmt.Sprintf("; and %d more", more)
		}
	}
	if payload.Truncated {
		message += " (list truncated)"
	}
	return message
}

// securityTitles collects the distinct, non-empty titles of the findings whose
// severity matches, in payload order, at most maxSecurityTitles.
func securityTitles(findings []securityFinding, severity string) []string {
	titles := []string{}
	seen := make(map[string]struct{}, len(findings))
	for _, finding := range findings {
		if len(titles) == maxSecurityTitles {
			break
		}
		if !strings.EqualFold(strings.TrimSpace(finding.Severity), severity) {
			continue
		}
		title := strings.TrimSpace(finding.Title)
		if title == "" {
			continue
		}
		if _, ok := seen[title]; ok {
			continue
		}
		seen[title] = struct{}{}
		titles = append(titles, title)
	}
	return titles
}

// ---------------------------------------------------------------------------
// sensors section
// ---------------------------------------------------------------------------

// maxSensorNames caps the sensor readings named in one sensor message.
const maxSensorNames = 3

// Sensor status values the rule recognizes, matched case-insensitively.
const (
	sensorStatusCritical = "critical"
	sensorStatusWarning  = "warning"
)

// sensorSummary is the optional pre-cap summary of the cached sensors
// section. The counts cover every sensor on the host, the rows the plugin
// dropped at its visible-list cap included, so they stay authoritative.
type sensorSummary struct {
	Critical  int  `json:"critical"`
	Warning   int  `json:"warning"`
	Truncated bool `json:"truncated"`
}

// sensorReading is the subset of one cached sensor row the rule needs.
type sensorReading struct {
	Label  string  `json:"label"`
	Path   string  `json:"path"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Status string  `json:"status"`
}

// sensorChip is one hwmon chip and its decoded sensor rows.
type sensorChip struct {
	name    string
	sensors []sensorReading
}

// evaluateSensors judges one cached sensors section (the system/sensors Read
// payload): at most one critical alert when a sensor reports critical and at
// most one warning when one reports warning. It takes no thresholds: the hwmon
// chip publishes them and the plugin already applied them. A payload that
// cannot be decoded is a warning, never a fake alert.
func evaluateSensors(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	chips, summary, warnings := decodeSensorsPayload(raw)

	criticalNames := []string{}
	warningNames := []string{}
	criticalRows, warningRows := 0, 0
	seenCritical := make(map[string]struct{})
	seenWarning := make(map[string]struct{})
	for _, chip := range chips {
		for i, sensor := range chip.sensors {
			name := sensorDisplayName(chip, sensor, i)
			switch strings.ToLower(strings.TrimSpace(sensor.Status)) {
			case sensorStatusCritical:
				criticalRows++
				criticalNames = appendSensorName(criticalNames, seenCritical, name, sensor)
			case sensorStatusWarning:
				warningRows++
				warningNames = appendSensorName(warningNames, seenWarning, name, sensor)
			}
		}
	}

	// The summary covers the capped rows, so it wins over the visible list
	// when it is present; the names still come from the rows we can see.
	criticalCount, warningCount, truncated := criticalRows, warningRows, false
	if summary != nil {
		criticalCount = summary.Critical
		warningCount = summary.Warning
		truncated = summary.Truncated
	}

	alerts := []Alert{}
	if criticalCount > 0 {
		alerts = append(alerts, meta.alert(SeverityCritical, KindSensorCritical, "hwmon",
			sensorMessage(criticalCount, sensorStatusCritical, criticalNames, truncated)))
	}
	if warningCount > 0 {
		alerts = append(alerts, meta.alert(SeverityWarning, KindSensorWarning, "hwmon",
			sensorMessage(warningCount, sensorStatusWarning, warningNames, truncated)))
	}
	return alerts, warnings
}

// appendSensorName adds one distinct reading, rendered as "<name> <value>
// <unit>", while there is room for it. A repeated name is counted by the
// message's remainder but named only once.
func appendSensorName(names []string, seen map[string]struct{}, name string, sensor sensorReading) []string {
	if len(names) >= maxSensorNames {
		return names
	}
	if _, ok := seen[name]; ok {
		return names
	}
	seen[name] = struct{}{}
	return append(names, strings.TrimSpace(fmt.Sprintf("%s %s %s", name, formatThreshold(sensor.Value), sensor.Unit)))
}

// sensorDisplayName names one sensor: the chip and label, falling back to the
// sensor path and then to its index.
func sensorDisplayName(chip sensorChip, sensor sensorReading, index int) string {
	if name := strings.TrimSpace(chip.name + " " + sensor.Label); name != "" {
		return name
	}
	if path := strings.TrimSpace(sensor.Path); path != "" {
		return path
	}
	return fmt.Sprintf("sensor[%d]", index)
}

// sensorMessage renders one sensor alert: the count, the severity, the first
// distinct readings and, when the count is larger, how many are left. The
// truncated marker is appended only when the plugin capped its list.
func sensorMessage(count int, severity string, names []string, truncated bool) string {
	noun := "sensors"
	if count == 1 {
		noun = "sensor"
	}
	message := fmt.Sprintf("%d %s %s", count, noun, severity)
	if len(names) > 0 {
		message += ": " + strings.Join(names, "; ")
		if more := count - len(names); more > 0 {
			message += fmt.Sprintf("; and %d more", more)
		}
	}
	if truncated {
		message += " (list truncated)"
	}
	return message
}

// decodeSensorsPayload tolerantly decodes a cached sensors section. It accepts
// the system/sensors State and a one-level {"data":{...}} envelope. An empty
// blob is one warning and null is quiet; anything that is not a JSON object is
// one warning. A malformed list, chip or sensor costs only that list, chip or
// sensor with a deterministic warning, never the whole payload. The summary is
// optional: nil means the caller counts the listed sensors.
func decodeSensorsPayload(raw json.RawMessage) ([]sensorChip, *sensorSummary, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil, []string{"sensors section is empty"}
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	if trimmed[0] != '{' {
		return nil, nil, []string{"sensors section is not a JSON object"}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, nil, []string{fmt.Sprintf("sensors section: %v", err)}
	}
	// Unwrap a {"data":{...}} envelope one level only.
	if inner, ok := fields["data"]; ok {
		inner = bytes.TrimSpace(inner)
		if len(inner) > 0 && inner[0] == '{' {
			var innerFields map[string]json.RawMessage
			if err := json.Unmarshal(inner, &innerFields); err == nil {
				fields = innerFields
			}
		}
	}

	warnings := []string{}
	chips := []sensorChip{}
	if chipsRaw, ok := fields["chips"]; ok {
		var entries []json.RawMessage
		if err := json.Unmarshal(chipsRaw, &entries); err != nil {
			warnings = append(warnings, "sensors chips: not a list")
		}
		for i, entryRaw := range entries {
			chip, chipWarnings := decodeSensorChip(i, entryRaw)
			warnings = append(warnings, chipWarnings...)
			chips = append(chips, chip)
		}
	}
	var summary *sensorSummary
	if summaryRaw, ok := fields["summary"]; ok {
		var decoded sensorSummary
		if err := json.Unmarshal(summaryRaw, &decoded); err != nil {
			warnings = append(warnings, "sensors summary: not a JSON object")
		} else {
			summary = &decoded
		}
	}
	return chips, summary, warnings
}

// decodeSensorChip decodes one chip entry. A non-object entry is a warning for
// that chip; its sensors are decoded one by one so a bad sensor does not cost
// the others.
func decodeSensorChip(index int, raw json.RawMessage) (sensorChip, []string) {
	var entry struct {
		Name    string            `json:"name"`
		Sensors []json.RawMessage `json:"sensors"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return sensorChip{}, []string{fmt.Sprintf("sensors chip %d: %v", index, err)}
	}
	chip := sensorChip{name: entry.Name}
	warnings := []string{}
	for i, sensorRaw := range entry.Sensors {
		var sensor sensorReading
		if err := json.Unmarshal(sensorRaw, &sensor); err != nil {
			warnings = append(warnings, fmt.Sprintf("sensors chip %d sensor %d: %v", index, i, err))
			continue
		}
		chip.sensors = append(chip.sensors, sensor)
	}
	return chip, warnings
}

// ---------------------------------------------------------------------------
// clock section
// ---------------------------------------------------------------------------

// clockPayload is the subset of the cached clock section (the system/clock
// plugin's ClockState) the rule reads.
type clockPayload struct {
	ntpEnabled      bool
	ntpSynchronized bool
	ntpClient       string
}

// evaluateClock judges the cached "clock" section written by a system/clock
// plugin read: exactly one warning when NTP is enabled but the host is not
// synchronized. A host with NTP disabled is quiet (there is no reference to
// judge drift against) and a synchronized one is healthy, so at most one alert
// is ever emitted per host.
func evaluateClock(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	payload, quiet, warning := decodeClockPayload(raw)
	if warning != "" {
		return nil, []string{warning}
	}
	if quiet || !payload.ntpEnabled || payload.ntpSynchronized {
		return nil, nil
	}
	message := "Clock not synchronized (NTP enabled)"
	if client := strings.TrimSpace(payload.ntpClient); client != "" {
		message = fmt.Sprintf("Clock not synchronized (NTP enabled, client %s)", client)
	}
	return []Alert{meta.alert(SeverityWarning, KindClockUnsynchronized, "clock", message)}, nil
}

// decodeClockPayload tolerantly decodes a cached clock section. Accepted
// shapes, matching the system/clock plugin payload and the envelopes a generic
// plugin read may be wrapped in:
//   - the ClockState itself {"timezone":...,"ntpEnabled":...,"ntpSynchronized":...,"ntpClient":...}
//   - an envelope {"clock":{...}} or {"data":{...}}
//
// A missing, null or empty section is quiet. Unknown fields are ignored, and a
// wrong-typed ntpEnabled, ntpSynchronized or ntpClient field is one warning,
// never an error or a panic.
func decodeClockPayload(raw json.RawMessage) (clockPayload, bool, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return clockPayload{}, true, ""
	}
	if trimmed[0] != '{' {
		return clockPayload{}, false, "clock: undecodable section"
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return clockPayload{}, false, "clock: undecodable section"
	}
	// Unwrap a RootKey/CollectionEnvelope wrapper first, one level only.
	for _, key := range []string{"clock", "data"} {
		inner, ok := fields[key]
		if !ok {
			continue
		}
		inner = bytes.TrimSpace(inner)
		if len(inner) == 0 || inner[0] != '{' {
			continue
		}
		var innerFields map[string]json.RawMessage
		if err := json.Unmarshal(inner, &innerFields); err == nil {
			fields = innerFields
			break
		}
	}

	payload := clockPayload{}
	for _, field := range []struct {
		key string
		dst any
	}{
		{"ntpEnabled", &payload.ntpEnabled},
		{"ntpSynchronized", &payload.ntpSynchronized},
		{"ntpClient", &payload.ntpClient},
	} {
		rawValue, ok := fields[field.key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(rawValue, field.dst); err != nil {
			return clockPayload{}, false, "clock: undecodable section"
		}
	}
	payload.ntpClient = strings.TrimSpace(payload.ntpClient)
	return payload, false, ""
}

// ---------------------------------------------------------------------------
// kernel section
// ---------------------------------------------------------------------------

// maxNamedRebootPackages caps the packages named in a reboot message; the rest
// are counted as "(+N more)".
const maxNamedRebootPackages = 3

// kernelPayload is the subset of the cached kernel section (the system/kernel
// plugin's State) the rules read.
type kernelPayload struct {
	release               string
	newestInstalledKernel string
	rebootPackages        []string
	rebootRequired        bool
	kernelUpdatePending   bool
}

// evaluateKernel judges the cached "kernel" section written by a system/kernel
// plugin read: at most one warning for a pending reboot and at most one for a
// pending kernel update. The two conditions are independent, so one host can
// produce both alerts; a host that needs neither is quiet. A malformed field
// costs only its own condition with one warning.
func evaluateKernel(meta hostMeta, raw json.RawMessage) ([]Alert, []string) {
	payload, warnings := decodeKernelPayload(raw)
	alerts := []Alert{}
	if payload.rebootRequired {
		alerts = append(alerts, meta.alert(SeverityWarning, KindRebootRequired, "kernel",
			rebootRequiredMessage(payload.rebootPackages)))
	}
	if payload.kernelUpdatePending {
		alerts = append(alerts, meta.alert(SeverityWarning, KindKernelUpdatePending, "kernel",
			kernelUpdateMessage(payload.release, payload.newestInstalledKernel)))
	}
	return alerts, warnings
}

// rebootRequiredMessage names the packages that asked for the reboot, capped at
// maxNamedRebootPackages with the remainder counted.
func rebootRequiredMessage(packages []string) string {
	if len(packages) == 0 {
		return "Reboot required"
	}
	named := packages
	if len(named) > maxNamedRebootPackages {
		named = named[:maxNamedRebootPackages]
	}
	message := fmt.Sprintf("Reboot required (packages: %s)", strings.Join(named, ", "))
	if more := len(packages) - len(named); more > 0 {
		message += fmt.Sprintf(" (+%d more)", more)
	}
	return message
}

// kernelUpdateMessage compares the running release with the newest installed
// kernel, dropping each part it does not have.
func kernelUpdateMessage(release, newest string) string {
	release, newest = strings.TrimSpace(release), strings.TrimSpace(newest)
	if release == "" {
		return "Kernel update pending"
	}
	message := "Kernel update pending: running " + release
	if newest != "" {
		message += ", newest installed " + newest
	}
	return message
}

// decodeKernelPayload tolerantly decodes a cached kernel section. Accepted
// shapes, matching the system/kernel plugin payload and the envelopes a generic
// plugin read may be wrapped in:
//   - the State itself {"release":...,"rebootRequired":...,"summary":{...}}
//   - an envelope {"kernel":{...}} or {"data":{...}}
//
// A missing, null or empty section is quiet. Unknown fields are ignored, and a
// wrong-typed field is one warning with that field treated as false/empty; the
// other fields are still judged. rebootRequired and kernelUpdatePending are
// true when either the top-level field or its summary counterpart is true.
func decodeKernelPayload(raw json.RawMessage) (kernelPayload, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return kernelPayload{}, nil
	}
	if trimmed[0] != '{' {
		return kernelPayload{}, []string{"kernel: undecodable section"}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return kernelPayload{}, []string{"kernel: undecodable section"}
	}
	// Unwrap a RootKey/CollectionEnvelope wrapper first, one level only.
	for _, key := range []string{"kernel", "data"} {
		inner, ok := fields[key]
		if !ok {
			continue
		}
		inner = bytes.TrimSpace(inner)
		if len(inner) == 0 || inner[0] != '{' {
			continue
		}
		var innerFields map[string]json.RawMessage
		if err := json.Unmarshal(inner, &innerFields); err == nil {
			fields = innerFields
			break
		}
	}

	payload := kernelPayload{}
	warnings := []string{}
	decodeKernelBool(fields, "rebootRequired", &payload.rebootRequired, &warnings)
	decodeKernelBool(fields, "kernelUpdatePending", &payload.kernelUpdatePending, &warnings)
	decodeKernelString(fields, "release", &payload.release, &warnings)
	decodeKernelString(fields, "newestInstalledKernel", &payload.newestInstalledKernel, &warnings)
	if rawPackages, ok := fields["rebootPackages"]; ok {
		var packages []string
		if err := json.Unmarshal(rawPackages, &packages); err != nil {
			warnings = append(warnings, "kernel rebootPackages: not a list")
		} else {
			payload.rebootPackages = packages
		}
	}
	if rawSummary, ok := fields["summary"]; ok {
		var summary map[string]json.RawMessage
		if err := json.Unmarshal(rawSummary, &summary); err != nil {
			warnings = append(warnings, "kernel summary: not a JSON object")
		} else {
			decodeKernelBool(summary, "rebootRequired", &payload.rebootRequired, &warnings)
			decodeKernelBool(summary, "kernelUpdatePending", &payload.kernelUpdatePending, &warnings)
		}
	}
	return payload, warnings
}

// decodeKernelBool ORs one boolean field into dst so a false summary entry never
// hides a true top-level one. A wrong type is one warning and leaves dst alone.
func decodeKernelBool(fields map[string]json.RawMessage, key string, dst *bool, warnings *[]string) {
	raw, ok := fields[key]
	if !ok {
		return
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("kernel %s: not a boolean", key))
		return
	}
	*dst = *dst || value
}

// decodeKernelString decodes one trimmed string field. A wrong type is one
// warning and leaves dst empty.
func decodeKernelString(fields map[string]json.RawMessage, key string, dst *string, warnings *[]string) {
	raw, ok := fields[key]
	if !ok {
		return
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("kernel %s: not a string", key))
		return
	}
	*dst = strings.TrimSpace(value)
}

// ---------------------------------------------------------------------------
// telemetry pseudo-section
// ---------------------------------------------------------------------------

// telemetryPayload is the subset of the cached telemetry blob the rules read.
// Every field stays raw so a wrong type only costs that reading.
type telemetryPayload struct {
	CPUTempC       json.RawMessage `json:"cpuTempC"`
	MemoryUsedGiB  json.RawMessage `json:"memoryUsedGiB"`
	MemoryTotalGiB json.RawMessage `json:"memoryTotalGiB"`
}

// evaluateTelemetry evaluates the cached telemetry blob passed under
// sectionTelemetry: the CPU temperature rule with the effective thresholds and
// the memory usage rule with the fixed ones. The API has already dropped absent
// and stale rows, so the rules only judge the values they are given: an unknown
// reading (zero, negative or absent) never alerts. The two rules are
// independent, so one host can produce both alerts; a malformed field costs
// only its own rule with one warning.
func evaluateTelemetry(meta hostMeta, raw json.RawMessage, thresholds Thresholds) ([]Alert, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, []string{"telemetry section is empty"}
	}
	if trimmed[0] != '{' {
		return nil, []string{"telemetry section: not a JSON object"}
	}
	var payload telemetryPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, []string{fmt.Sprintf("telemetry section: %v", err)}
	}

	alerts := []Alert{}
	warnings := []string{}

	a, w := evaluateCPUTemperature(meta, payload.CPUTempC, thresholds)
	alerts = append(alerts, a...)
	warnings = append(warnings, w...)

	a, w = evaluateMemoryUsage(meta, payload.MemoryUsedGiB, payload.MemoryTotalGiB)
	alerts = append(alerts, a...)
	warnings = append(warnings, w...)

	return alerts, warnings
}

// evaluateCPUTemperature judges cpuTempC against the effective CPU temperature
// thresholds: at most one alert per host, source cpu.
func evaluateCPUTemperature(meta hostMeta, raw json.RawMessage, thresholds Thresholds) ([]Alert, []string) {
	text, present, warning := decodeScalarText(raw)
	if warning != "" {
		return nil, []string{"telemetry section: cpuTempC is not a number"}
	}
	if !present {
		return nil, nil
	}
	temp, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || math.IsNaN(temp) || math.IsInf(temp, 0) {
		return nil, []string{"telemetry section: cpuTempC is not a number"}
	}
	if temp <= 0 {
		// Zero or negative is the "no sensor reading" sentinel (Glances
		// leaves cpuTempC at 0 when it found no temperature), never an alert.
		return nil, nil
	}

	severity := usageSeverity(temp, thresholds.CPUWarning, thresholds.CPUCritical)
	if severity == "" {
		return nil, nil
	}
	threshold := thresholdFor(severity, thresholds.CPUWarning, thresholds.CPUCritical)
	return []Alert{meta.alert(severity, KindCPUTemperature, "cpu",
		fmt.Sprintf("CPU temperature %.1f°C is at or above the %s threshold (%s°C)", temp, severity, formatThreshold(threshold)))}, nil
}

// evaluateMemoryUsage judges memoryUsedGiB over memoryTotalGiB against the
// fixed memory thresholds: at most one alert per host, source memory. Zero or
// negative values are the baseTelemetry default when the probe failed, so they
// count as not measured instead of alerting.
func evaluateMemoryUsage(meta hostMeta, usedRaw, totalRaw json.RawMessage) ([]Alert, []string) {
	used, usedOK, usedWarning := decodeGiBField(usedRaw, "memoryUsedGiB")
	total, totalOK, totalWarning := decodeGiBField(totalRaw, "memoryTotalGiB")

	warnings := []string{}
	if usedWarning != "" {
		warnings = append(warnings, usedWarning)
	}
	if totalWarning != "" {
		warnings = append(warnings, totalWarning)
	}
	if len(warnings) > 0 || !usedOK || !totalOK || used <= 0 || total <= 0 {
		return nil, warnings
	}

	percent := percentOf(used, total)
	severity := usageSeverity(percent, MemoryWarningPercent, MemoryCriticalPercent)
	if severity == "" {
		return nil, nil
	}
	threshold := thresholdFor(severity, MemoryWarningPercent, MemoryCriticalPercent)
	return []Alert{meta.alert(severity, KindMemoryUsage, "memory",
		fmt.Sprintf("memory usage is %s%% (%s threshold %s%%)", formatThreshold(percent), severity, formatThreshold(threshold)))}, nil
}

// decodeGiBField decodes one telemetry memory field into GiB. It reports
// whether the field was present, and a warning naming it when it was present
// but not a number.
func decodeGiBField(raw json.RawMessage, field string) (value float64, present bool, warning string) {
	text, ok, decodeWarning := decodeScalarText(raw)
	if decodeWarning != "" {
		return 0, false, fmt.Sprintf("telemetry section: %s is not a number", field)
	}
	if !ok {
		return 0, false, ""
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false, fmt.Sprintf("telemetry section: %s is not a number", field)
	}
	return value, true, ""
}
