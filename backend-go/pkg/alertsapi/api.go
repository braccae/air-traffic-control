// Package alertsapi evaluates cached host inventory into read-only alerts and
// exposes them over HTTP.
//
// It reads only state the daemon already has: the cached "storage" section
// (written by the read-only storage handler and the storage plugins), the
// cached "ups" section (written by the system/ups plugin), the cached "service"
// section (written by the system/service plugin), the cached "ingress" section
// (written by the network/ingress plugin) and the cached telemetry blob
// (written on every telemetry read, evaluated only while it is fresh). It never
// probes a host, opens SSH, runs a command or mutates anything. A host without
// cached sections is skipped silently, a malformed section becomes a per-host
// warning, and no alert is ever fabricated.
package alertsapi

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/maintenance"
)

// requestTimeout bounds one snapshot request. hostcache does not accept a
// context, so the deadline is checked before every store call instead.
const requestTimeout = 5 * time.Second

// sectionZFS is the cached storage/zfs Read payload (the zpool status text
// lives in its zpoolStatus field). It is declared here because the snapshot
// loop below reads it for every host.
const sectionZFS = "zfs"

// sectionSecurity is the cached system/security Read payload (the plugin's
// State: per-host summary counts, the severity-ranked findings and a truncated
// flag). It is declared here because the snapshot loop below reads it for
// every host.
const sectionSecurity = "security"

// sectionClock is the cached system/clock Read payload (the plugin's
// ClockState: the NTP enabled/synchronized flags and the detected NTP client).
// It is declared here because the snapshot loop below reads it for every host.
const sectionClock = "clock"

// sectionKernel is the cached system/kernel Read payload (the plugin's State:
// the running release, the installed /boot kernels, the pending-reboot markers
// and their summary). It is declared here because the snapshot loop below reads
// it for every host.
const sectionKernel = "kernel"

// evaluatedSections are the cached sections read for every host, in order.
var evaluatedSections = []string{sectionStorage, sectionUPS, sectionDisks, sectionService, sectionMDRAID, sectionIngress, sectionZFS, sectionSecurity, sectionSensors, sectionClock, sectionKernel}

// Totals aggregates one snapshot. Critical and Warning count alerts; Hosts
// counts the distinct hosts with at least one alert.
type Totals struct {
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Hosts    int `json:"hosts"`
}

// Result is one evaluated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null, and every list is sorted for deterministic
// output.
type Result struct {
	Alerts   []Alert  `json:"alerts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
	Drained  []string `json:"drained"` // sorted host IDs under maintenance; always []
}

// Options configures the alerts API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
	// Settings optionally persists the global threshold overrides. Nil serves
	// the defaults and rejects writes (unit tests, embedders without storage).
	Settings Settings
	// History optionally serves the persisted alert transitions. Nil disables
	// the history route with a 503 and changes nothing else.
	History HistoryQuery
	// Maintenance optionally reads the maintenance windows from the shared
	// settings store. Nil disables suppression.
	Maintenance maintenance.Settings
}

// API serves the read-only alerts endpoint.
type API struct {
	store       *hostcache.Store
	settings    Settings
	settingsLog settingsFallbackLog
	history     HistoryQuery
	maintenance maintenance.Settings
	// settingsMu serializes every settings read-modify-write (threshold PUT
	// and the silence writes) so concurrent requests cannot clobber each
	// other's page fields.
	settingsMu sync.Mutex
	// now is the clock, injectable for tests. Nil uses time.Now.
	now func() time.Time
}

// NewAPI builds the alerts API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty alert list; a nil
// settings store is accepted and only disables persistence.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("alertsapi: store is required")
	}
	return &API{store: opts.Store, settings: opts.Settings, history: opts.History, maintenance: opts.Maintenance}, nil
}

// Register mounts the alerts routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/alerts", a.handleAlerts)
	mux.HandleFunc("/api/alerts/settings", a.handleAlertSettings)
	mux.HandleFunc("/api/alerts/silences", a.handleSilences)
	mux.HandleFunc("/api/alerts/acknowledgments", a.handleAcknowledgments)
	mux.HandleFunc("/api/alerts/history", a.handleAlertHistory)
	mux.HandleFunc("/api/alerts/history/export", a.handleAlertHistoryExport)
}

// Snapshot evaluates every host's cached sections with the effective
// thresholds: the persisted global set overlaid by each host's stored partial
// overrides when a store is configured, the built-in defaults otherwise. It is
// the path the webhook notifier uses, exported so tests and future consumers
// can reuse it without going through the wire.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	global, hosts := a.evaluationOverrides()
	return a.snapshot(ctx, func(hostID string) Thresholds {
		return hosts.forHost(hostID, global)
	})
}

// SnapshotWithThresholds is Snapshot with one explicit threshold set for every
// host, for the disk, pool and CPU temperature rules. Thresholds are validated
// by the HTTP handler, not here, so callers passing them directly own that
// check.
func (a *API) SnapshotWithThresholds(ctx context.Context, thresholds Thresholds) (Result, error) {
	return a.snapshot(ctx, func(string) Thresholds { return thresholds })
}

// snapshot is the shared evaluation loop. thresholdsFor resolves the set for
// one host, so the stored per-host overrides, the request query and a single
// explicit set all go through the same code.
func (a *API) snapshot(ctx context.Context, thresholdsFor func(hostID string) Thresholds) (Result, error) {
	result := Result{Alerts: []Alert{}, Warnings: []string{}, Drained: []string{}}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	// The clock is resolved once so every window, silence and acknowledgment
	// is judged at the same instant.
	now := a.clock()
	// Maintenance windows are loaded once too: a host inside one keeps its
	// alerts visible and counted but mutes them. A load error degrades to none
	// and never fails the snapshot, like the silences below.
	windows := a.activeMaintenanceWindows()

	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}

	hostsWithAlerts := make(map[string]struct{})
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		sections := make(map[string]json.RawMessage, len(evaluatedSections)+1)
		for _, section := range evaluatedSections {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			entry, ok, err := a.store.GetHostSection(host.ID, section)
			if err != nil {
				return Result{}, fmt.Errorf("read %s section for %s: %w", section, host.ID, err)
			}
			if ok {
				sections[section] = entry.DataJSON
			}
		}

		// Telemetry is not a host_section_cache row: read the cached blob and
		// only evaluate it while it is fresh, so a host that stopped reporting
		// does not keep alerting from minutes-old data. Absent or stale rows
		// are skipped silently.
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		entry, ok, err := a.store.GetHostTelemetry(host.ID)
		if err != nil {
			return Result{}, fmt.Errorf("read telemetry for %s: %w", host.ID, err)
		}
		if ok && time.Now().UnixMilli()-entry.UpdatedAt <= int64(telemetryMaxAge/time.Millisecond) && len(bytes.TrimSpace(entry.TelemetryJSON)) > 0 {
			sections[sectionTelemetry] = entry.TelemetryJSON
		}

		alerts, warnings := EvaluateWithThresholds(host, sections, thresholdsFor(host.ID))
		if maintenance.Active(windows, host.ID, now) {
			for i := range alerts {
				alerts[i].Maintained = true
			}
		}
		hostname := hostDisplayName(host)
		for _, warning := range warnings {
			result.Warnings = append(result.Warnings, hostname+": "+warning)
		}
		for _, alert := range alerts {
			hostsWithAlerts[alert.HostID] = struct{}{}
			if alert.Severity == SeverityCritical {
				result.Totals.Critical++
			} else {
				result.Totals.Warning++
			}
		}
		result.Alerts = append(result.Alerts, alerts...)
	}

	// Silences and acknowledgments are loaded once and mark the alerts they
	// mute. A load error or malformed stored value degrades to none and never
	// fails the snapshot, so a broken settings store cannot stop delivery.
	silences := a.activeSilences(now)
	acknowledgments := a.activeAcknowledgments(now)
	for i := range result.Alerts {
		for _, silence := range silences {
			if silence.Matches(result.Alerts[i], now) {
				result.Alerts[i].Silenced = true
				break
			}
		}
		for _, acknowledgment := range acknowledgments {
			if acknowledgment.Matches(result.Alerts[i], now) {
				result.Alerts[i].Acknowledged = true
				break
			}
		}
	}

	sortAlerts(result.Alerts)
	sort.Strings(result.Warnings)
	result.Totals.Hosts = len(hostsWithAlerts)
	result.Drained = maintenance.ActiveHosts(windows, now)
	return result, nil
}

// activeMaintenanceWindows returns the stored maintenance windows for
// evaluation. It never fails: a load error is logged once per reason and
// behaves as none, so a broken settings store cannot stop the snapshot.
func (a *API) activeMaintenanceWindows() []maintenance.Window {
	if a.maintenance == nil {
		return nil
	}
	windows, err := maintenance.LoadWindows(a.maintenance)
	if err != nil {
		a.logSettingsFallback("load maintenance windows failed: " + err.Error())
		return nil
	}
	return windows
}

// alertsResponse is the wire payload. A struct keeps the key order fixed and
// guarantees the lists encode as [] rather than null.
type alertsResponse struct {
	Success  bool     `json:"success"`
	Alerts   []Alert  `json:"alerts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
	Drained  []string `json:"drained"`
}

func (a *API) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	// Resolve the stored per-host overrides and overlay the query overrides on
	// top of them, then validate: a bad query never reaches a snapshot.
	resolveThresholds, err := a.requestThresholdResolver(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	result, err := a.snapshot(ctx, resolveThresholds)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, alertsResponse{
		Success:  true,
		Alerts:   result.Alerts,
		Totals:   result.Totals,
		Warnings: result.Warnings,
		Drained:  result.Drained,
	})
}

// alertHistoryResponse is the GET /api/alerts/history payload. Entries is
// always [] on success, never null.
type alertHistoryResponse struct {
	Success bool           `json:"success"`
	Entries []HistoryEntry `json:"entries"`
}

// handleAlertHistory serves the persisted alert transitions, newest first,
// narrowed by the optional filter parameters.
func (a *API) handleAlertHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	filter, err := requestHistoryFilter(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if a.history == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "history store unavailable"})
		return
	}

	entries, err := a.history.List(filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if entries == nil {
		entries = []HistoryEntry{}
	}
	writeJSON(w, http.StatusOK, alertHistoryResponse{Success: true, Entries: entries})
}

// alertHistoryExportColumns is the CSV header of GET /api/alerts/history/export,
// in the order of the exported entry fields.
var alertHistoryExportColumns = []string{
	"id", "recordedAt", "transition", "hostId", "hostname", "datacenter",
	"severity", "kind", "source", "message",
}

// csvSafeCell neutralizes spreadsheet formula triggers at the start of a CSV
// cell by prefixing a single apostrophe, so spreadsheet apps treat the value
// as text. Non-triggering values are returned unchanged.
func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// handleAlertHistoryExport serves the same filtered history as
// GET /api/alerts/history as a CSV attachment, with the limit bounded by the
// retention window instead of the read endpoint's 500 so offline analysis can
// see everything kept.
func (a *API) handleAlertHistoryExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	filter, err := requestHistoryExportFilter(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if a.history == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "history store unavailable"})
		return
	}

	entries, err := a.history.List(filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="alert-history.csv"`)
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	_ = writer.Write(alertHistoryExportColumns)
	for _, entry := range entries {
		if err := writer.Write([]string{
			strconv.FormatInt(entry.ID, 10),
			csvSafeCell(entry.RecordedAt),
			csvSafeCell(entry.Transition),
			csvSafeCell(entry.HostID),
			csvSafeCell(entry.Hostname),
			csvSafeCell(entry.Datacenter),
			csvSafeCell(entry.Severity),
			csvSafeCell(entry.Kind),
			csvSafeCell(entry.Source),
			csvSafeCell(entry.Message),
		}); err != nil {
			// The status and headers are already on the wire, so a write
			// error can only stop the stream.
			return
		}
	}
	writer.Flush()
}

// requestHistoryFilter parses the read endpoint's optional parameters: the
// limit plus the exact-match host_id, kind, severity and transition strings and
// the inclusive RFC3339 since/until bounds.
func requestHistoryFilter(query url.Values) (HistoryFilter, error) {
	return parseHistoryFilter(query, requestHistoryLimit)
}

// requestHistoryExportFilter parses the export's parameters with the same
// filter fields but the retention-bounded limit.
func requestHistoryExportFilter(query url.Values) (HistoryFilter, error) {
	return parseHistoryFilter(query, requestHistoryExportLimit)
}

// parseHistoryFilter applies one limit parser and the shared filter fields.
func parseHistoryFilter(query url.Values, limit func(url.Values) (int, error)) (HistoryFilter, error) {
	value, err := limit(query)
	if err != nil {
		return HistoryFilter{}, err
	}
	filter := HistoryFilter{
		Limit:      value,
		HostID:     strings.TrimSpace(query.Get("host_id")),
		Kind:       strings.TrimSpace(query.Get("kind")),
		Severity:   strings.TrimSpace(query.Get("severity")),
		Transition: strings.TrimSpace(query.Get("transition")),
	}
	if filter.Since, err = requestHistoryTime(query, "since"); err != nil {
		return HistoryFilter{}, err
	}
	if filter.Until, err = requestHistoryTime(query, "until"); err != nil {
		return HistoryFilter{}, err
	}
	if !filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until) {
		return HistoryFilter{}, fmt.Errorf("since: must not be after until")
	}
	return filter, nil
}

// requestHistoryTime parses one optional RFC3339 timestamp parameter.
func requestHistoryTime(query url.Values, param string) (time.Time, error) {
	raw := strings.TrimSpace(query.Get(param))
	if raw == "" {
		return time.Time{}, nil
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %q is not an RFC3339 timestamp", param, raw)
	}
	return value, nil
}

// requestHistoryLimit parses the read endpoint's optional limit: absent means
// defaultHistoryLimit, values above maxHistoryLimit are clamped, and a
// non-integer or below-one value is rejected.
func requestHistoryLimit(query url.Values) (int, error) {
	return parseHistoryLimit(query, defaultHistoryLimit, maxHistoryLimit)
}

// requestHistoryExportLimit parses the export's optional limit: absent means
// the whole retention window, values above it are clamped, and a non-integer
// or below-one value is rejected.
func requestHistoryExportLimit(query url.Values) (int, error) {
	return parseHistoryLimit(query, historyRetention, historyRetention)
}

// parseHistoryLimit applies the shared limit rules with one default and cap.
func parseHistoryLimit(query url.Values, fallback, maximum int) (int, error) {
	raw := strings.TrimSpace(query.Get("limit"))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("limit: %q is not an integer", raw)
	}
	if value < 1 {
		return 0, fmt.Errorf("limit: must be at least 1")
	}
	if value > maximum {
		return maximum, nil
	}
	return value, nil
}

// thresholdParams maps each accepted query parameter onto the threshold it
// overrides.
var thresholdParams = []struct {
	param string
	field func(*Thresholds) *float64
}{
	{"disk_warn", func(t *Thresholds) *float64 { return &t.DiskWarning }},
	{"disk_crit", func(t *Thresholds) *float64 { return &t.DiskCritical }},
	{"pool_warn", func(t *Thresholds) *float64 { return &t.PoolWarning }},
	{"pool_crit", func(t *Thresholds) *float64 { return &t.PoolCritical }},
	{"cpu_warn", func(t *Thresholds) *float64 { return &t.CPUWarning }},
	{"cpu_crit", func(t *Thresholds) *float64 { return &t.CPUCritical }},
}

// requestThresholds resolves the thresholds for one HTTP request against the
// global set: the stored set (or the defaults without a store) with the query
// overrides applied on top, then validated. A malformed stored set never fails
// the request; a bad query still does.
func (a *API) requestThresholds(query url.Values) (Thresholds, error) {
	return applyThresholdQuery(a.evaluationThresholds(), query)
}

// requestThresholdResolver resolves the effective thresholds for one HTTP
// request per host: stored global, then that host's stored partial overrides,
// then the query parameters (which win over everything). The query is
// validated against the global set before any host is read, so a bad query is
// still a 400. A host whose stored overrides conflict with the query resolves
// to that global+query set instead of an invalid, inverted one.
func (a *API) requestThresholdResolver(query url.Values) (func(hostID string) Thresholds, error) {
	global, hosts := a.evaluationOverrides()
	queryValues, err := parseThresholdQuery(query)
	if err != nil {
		return nil, err
	}
	base := global
	applyThresholdValues(&base, queryValues)
	if err := base.Validate(); err != nil {
		return nil, err
	}
	return func(hostID string) Thresholds {
		thresholds := hosts.forHost(hostID, global)
		applyThresholdValues(&thresholds, queryValues)
		if err := thresholds.Validate(); err != nil {
			// The host's stored overrides conflict with the query (for
			// example stored disk 99/100 with ?disk_crit=50), which would
			// invert the pair. Drop them for this request and use the
			// already validated global+query set instead.
			return base
		}
		return thresholds
	}, nil
}

// parseThresholdQuery reads the optional query parameters without validating
// them. A non-numeric value is an error naming the parameter.
func parseThresholdQuery(query url.Values) (map[string]float64, error) {
	values := map[string]float64{}
	for _, override := range thresholdParams {
		rawValues, ok := query[override.param]
		if !ok {
			continue
		}
		raw := ""
		if len(rawValues) > 0 {
			raw = strings.TrimSpace(rawValues[0])
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a number", override.param, raw)
		}
		values[override.param] = value
	}
	return values, nil
}

// applyThresholdQuery overlays the optional query parameters onto base and
// validates the result.
func applyThresholdQuery(base Thresholds, query url.Values) (Thresholds, error) {
	values, err := parseThresholdQuery(query)
	if err != nil {
		return Thresholds{}, err
	}
	thresholds := base
	applyThresholdValues(&thresholds, values)
	if err := thresholds.Validate(); err != nil {
		return Thresholds{}, err
	}
	return thresholds, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
