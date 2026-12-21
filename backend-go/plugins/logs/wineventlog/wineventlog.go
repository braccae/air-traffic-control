// Package wineventlog implements read-only Windows Event Log collection.
// Get-WinEvent runs through the node's Windows transport (WinRM or OpenSSH)
// via pkg/winshell; filters are validated against allow-lists and quoted as
// PowerShell literals before they reach a script. Nothing is ever mutated.
package wineventlog

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/winshell"
)

const (
	// PluginID is the canonical identifier for the Windows Event Log plugin.
	PluginID = "logs/wineventlog"
	// SettingsPageID is the settings page backing the read defaults.
	SettingsPageID = "logs/wineventlog"
	// DefaultLog is the event log queried when nothing else is configured.
	DefaultLog = "System"
	// DefaultLines is the event count retrieved when nothing else is configured.
	DefaultLines = 100
	// MaxEntries caps how many events one read may return.
	MaxEntries = 500
	// MaxMessageRunes caps one event message, ellipsis included.
	MaxMessageRunes  = 2000
	truncationSuffix = "..."
)

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.Reader                      = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin        = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

var (
	// reLogName matches "System" or "Microsoft-Windows-Sysmon/Operational".
	reLogName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 ._/-]{0,64}$`)
	// reProvider matches "Service Control Manager".
	reProvider = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._/-]{0,120}$`)
	// reLines matches a plain count; the 1..MaxEntries range is checked after parsing.
	reLines = regexp.MustCompile(`^[0-9]{1,3}$`)
)

// levelNumbers maps accepted level names onto Get-WinEvent level values.
var levelNumbers = map[string]int{
	"critical": 1, "error": 2, "warning": 3, "information": 4, "verbose": 5,
}

// Plugin implements read-only Windows Event Log collection for Windows hosts.
type Plugin struct{}

// New returns a new Windows Event Log plugin.
func New() *Plugin {
	return &Plugin{}
}

// Meta returns metadata for the Windows Event Log plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindLogs,
		Name:        "wineventlog",
		Label:       "Windows Event Logs",
		Icon:        "event_note",
		Description: "Read-only Windows Event Log query with log, level, and provider filters over WinRM or OpenSSH",
		Order:       20,
	}
}

// Compatible reports whether the host runs Windows.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return strings.EqualFold(strings.TrimSpace(h.OSFamily), "windows")
}

// Requirements returns none: Get-WinEvent is built into Windows PowerShell.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule returns the standard logs polling cadence and cache TTL.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{Version: "v2", RootKey: "entries", Description: p.Meta().Description}
}

// CategorizedSettingsPage declares datacenter-wide query defaults.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(SettingsPageID, "Windows Event Log Defaults").
		WithIcon(meta.Icon).
		WithCategory(string(meta.Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("Datacenter-wide defaults for read-only Windows Event Log queries: log name, level, provider and event count.").
		StringField("defaultLog", "Default Event Log", DefaultLog,
			settingsframework.WithPlaceholder(DefaultLog),
			settingsframework.WithDescription("Event log queried when a host does not override it (System, Application, Security, ...).")).
		StringField("defaultLevel", "Default Level Filter", "",
			settingsframework.WithDescription("Comma-separated levels (critical, error, warning, information, verbose); empty reads every level.")).
		StringField("defaultProvider", "Default Provider Filter", "",
			settingsframework.WithDescription("Optional event provider name filter (e.g. Service Control Manager).")).
		IntField("defaultLines", "Default Event Count", DefaultLines,
			settingsframework.WithMinMax(1, MaxEntries),
			settingsframework.WithDescription("Number of newest events retrieved per read (1-500).")).
		BuildCategorized()
}

// SettingsPage returns the underlying plugin.SettingsPage for legacy consumers.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

// defaultLogName is the configured event log, falling back to DefaultLog.
func defaultLogName() string {
	return settingsframework.NewStoreAdapter(nil).StringOrDefault(SettingsPageID, "defaultLog", DefaultLog)
}

// defaultLevelFilter is the configured level list; empty means every level.
func defaultLevelFilter() string {
	return strings.TrimSpace(settingsframework.NewStoreAdapter(nil).StringOrDefault(SettingsPageID, "defaultLevel", ""))
}

// defaultProviderFilter is the configured provider; empty means unfiltered.
func defaultProviderFilter() string {
	return strings.TrimSpace(settingsframework.NewStoreAdapter(nil).StringOrDefault(SettingsPageID, "defaultProvider", ""))
}

// defaultLinesString is the configured event count clamped to the accepted range.
func defaultLinesString() string {
	n := settingsframework.NewStoreAdapter(nil).IntOrDefault(SettingsPageID, "defaultLines", DefaultLines)
	if n < 1 || n > MaxEntries {
		n = DefaultLines
	}
	return strconv.Itoa(n)
}

// readOption returns a trimmed override when set, otherwise the fallback.
func readOption(h plugin.HostFacts, key, fallback string) string {
	if h.Overrides != nil {
		if value, ok := h.Overrides[key]; ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return fallback
}

// probeScript verifies that Get-WinEvent exists on the host.
const probeScript = `$ErrorActionPreference = 'Stop'
if (-not (Get-Command Get-WinEvent -ErrorAction SilentlyContinue)) { throw 'Get-WinEvent is not available' }
'Get-WinEvent available'`

// Probe detects Get-WinEvent availability without ever returning a Go error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	out, err := winshell.Run(ctx, r, h, probeScript)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: err.Error()}, nil
	}
	if strings.TrimSpace(out) == "" {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: "Get-WinEvent returned no output"}, nil
	}
	return plugin.Detection{Detected: true, Status: "Get-WinEvent available"}, nil
}

// Entry is one normalized event log record.
type Entry struct {
	Time     string `json:"time"`
	ID       int    `json:"id"`
	Level    string `json:"level"`
	Provider string `json:"provider"`
	Message  string `json:"message"`
}

// wireEvent mirrors the read script's JSON projection. Missing/null strings
// decode to ""; Id stays raw because it may be a number or a numeric string.
type wireEvent struct {
	TimeCreated      string          `json:"TimeCreated"`
	ID               json.RawMessage `json:"Id"`
	LevelDisplayName string          `json:"LevelDisplayName"`
	ProviderName     string          `json:"ProviderName"`
	Message          string          `json:"Message"`
}

// eventID decodes Id from a number or numeric string, defaulting to 0.
func (w wireEvent) eventID() int {
	raw := strings.TrimSpace(string(w.ID))
	if raw == "" || raw == "null" {
		return 0
	}
	var n int
	if err := json.Unmarshal(w.ID, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(w.ID, &s); err == nil {
		if parsed, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return parsed
		}
	}
	return 0
}

// quotePowerShell renders s as a PowerShell single-quoted literal.
func quotePowerShell(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// buildReadScript renders the single Get-WinEvent pipeline. Every value is
// already validated; it is still quoted as a literal rather than spliced bare.
func buildReadScript(logName string, levels []string, provider string, maxEvents int) string {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	fmt.Fprintf(&b, "$f = @{ LogName = %s }\n", quotePowerShell(logName))
	if len(levels) > 0 {
		numbers := make([]string, len(levels))
		for i, level := range levels {
			numbers[i] = strconv.Itoa(levelNumbers[level])
		}
		fmt.Fprintf(&b, "$f.Level = @(%s)\n", strings.Join(numbers, ","))
	}
	if provider != "" {
		fmt.Fprintf(&b, "$f.ProviderName = %s\n", quotePowerShell(provider))
	}
	// A filter that matches nothing makes Get-WinEvent raise the
	// NoMatchingEventsFound error. Under 'Stop' that terminates the script, so
	// it is caught by error id (the message is localized) and answered with an
	// empty array; every other failure is rethrown.
	b.WriteString("try {\n" +
		fmt.Sprintf("  Get-WinEvent -FilterHashtable $f -MaxEvents %d |\n", maxEvents) +
		"    Select-Object @{n='TimeCreated';e={$_.TimeCreated.ToString('o')}}, Id,\n" +
		"                  LevelDisplayName, ProviderName, Message |\n" +
		"    ConvertTo-Json -Depth 3 -Compress\n" +
		"} catch {\n" +
		"  if ($_.FullyQualifiedErrorId -notlike 'NoMatchingEvents*') { throw }\n" +
		"  '[]'\n" +
		"}")
	return b.String()
}

// parseLevelFilter validates a comma-separated level list and returns the
// normalized names (lowercase, trimmed, de-duplicated) in input order.
func parseLevelFilter(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > len(levelNumbers) {
		return nil, fmt.Errorf("invalid Windows event level filter %q: at most %d levels: %w", raw, len(levelNumbers), plugin.ErrInvalidInput)
	}
	levels := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		name := strings.ToLower(strings.TrimSpace(part))
		if _, ok := levelNumbers[name]; !ok {
			return nil, fmt.Errorf("invalid Windows event level %q (accepted: critical, error, warning, information, verbose): %w", name, plugin.ErrInvalidInput)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		levels = append(levels, name)
	}
	return levels, nil
}

// decodeEvents accepts the object ConvertTo-Json emits for one event and the
// array it emits for several. Empty and null output mean no matching events.
func decodeEvents(raw, logName string) ([]wireEvent, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var events []wireEvent
		if err := json.Unmarshal([]byte(trimmed), &events); err != nil {
			return nil, fmt.Errorf("decode %s events: %w", logName, err)
		}
		return events, nil
	}
	var event wireEvent
	if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
		return nil, fmt.Errorf("decode %s events: %w", logName, err)
	}
	return []wireEvent{event}, nil
}

// parseEventTime parses PowerShell's ISO-8601 "o" format, returning the zero
// time when the value is missing or unrecognized.
func parseEventTime(raw string) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

// capMessage truncates a message to MaxMessageRunes including the ellipsis.
func capMessage(message string) (string, bool) {
	runes := []rune(message)
	if len(runes) <= MaxMessageRunes {
		return message, false
	}
	keep := MaxMessageRunes - len([]rune(truncationSuffix))
	return string(runes[:keep]) + truncationSuffix, true
}

// timedEntry carries the parsed timestamp so the sort parses each time once.
type timedEntry struct {
	entry Entry
	when  time.Time
}

// buildEntries normalizes decoded events, sorts them newest first (zero times
// last, event id descending as the deterministic tie-break) and applies the
// entry and message caps.
func buildEntries(events []wireEvent) ([]Entry, bool) {
	timed := make([]timedEntry, 0, len(events))
	truncated := false
	for _, event := range events {
		message, cut := capMessage(event.Message)
		truncated = truncated || cut
		entry := Entry{
			Time:     strings.TrimSpace(event.TimeCreated),
			ID:       event.eventID(),
			Level:    strings.TrimSpace(event.LevelDisplayName),
			Provider: strings.TrimSpace(event.ProviderName),
			Message:  message,
		}
		timed = append(timed, timedEntry{entry: entry, when: parseEventTime(entry.Time)})
	}

	sort.SliceStable(timed, func(i, j int) bool {
		left, right := timed[i], timed[j]
		leftZero, rightZero := left.when.IsZero(), right.when.IsZero()
		if leftZero != rightZero {
			return rightZero
		}
		if !leftZero && !left.when.Equal(right.when) {
			return left.when.After(right.when)
		}
		return left.entry.ID > right.entry.ID
	})

	entries := make([]Entry, 0, len(timed))
	for _, item := range timed {
		entries = append(entries, item.entry)
	}
	if len(entries) > MaxEntries {
		entries = entries[:MaxEntries]
		truncated = true
	}
	return entries, truncated
}

// Read queries the Windows Event Log and returns the normalized entries.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	logName := readOption(h, "log", defaultLogName())
	levelFilter := readOption(h, "level", defaultLevelFilter())
	provider := readOption(h, "provider", defaultProviderFilter())
	lines := readOption(h, "lines", defaultLinesString())

	// Every effective value is validated before a script is built, so invalid
	// operator input can never reach the runner.
	if !reLogName.MatchString(logName) {
		return nil, fmt.Errorf("invalid Windows event log name %q: %w", logName, plugin.ErrInvalidInput)
	}
	levels, err := parseLevelFilter(levelFilter)
	if err != nil {
		return nil, err
	}
	if provider != "" && !reProvider.MatchString(provider) {
		return nil, fmt.Errorf("invalid Windows event provider %q: %w", provider, plugin.ErrInvalidInput)
	}
	if !reLines.MatchString(lines) {
		return nil, fmt.Errorf("invalid Windows event count %q: %w", lines, plugin.ErrInvalidInput)
	}
	maxEvents, err := strconv.Atoi(lines)
	if err != nil || maxEvents < 1 || maxEvents > MaxEntries {
		return nil, fmt.Errorf("invalid Windows event count %q (expected 1-%d): %w", lines, MaxEntries, plugin.ErrInvalidInput)
	}

	out, err := winshell.Run(ctx, r, h, buildReadScript(logName, levels, provider, maxEvents))
	if err != nil {
		return nil, fmt.Errorf("Get-WinEvent query failed: %w", err)
	}
	events, err := decodeEvents(out, logName)
	if err != nil {
		return nil, err
	}
	entries, truncated := buildEntries(events)

	return map[string]any{
		"entries":   entries,
		"log":       logName,
		"levels":    levels,
		"provider":  provider,
		"count":     len(entries),
		"truncated": truncated,
	}, nil
}
