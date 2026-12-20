package alertsapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Settings persists global setting values. *plugin.SettingsStore satisfies it;
// alertsapi does not import pkg/plugin, so main passes the store in and tests
// pass a fake.
type Settings interface {
	Load(pageID string) (map[string]any, error)
	Save(pageID string, values map[string]any) error
}

// alertSettingsPage is the SettingsStore page holding the global overrides and
// the per-host overrides.
const alertSettingsPage = "alerts"

// hostThresholdsField is the settings-page field holding the per-host partial
// threshold overrides. Its value is an object mapping a host ID onto an object
// of the six threshold parameter names.
const hostThresholdsField = "host_thresholds"

// Limits for the per-host override map, mirrored by the PUT validation and the
// tolerant stored decode.
const (
	maxHostThresholdHosts = 200
	maxHostIDLength       = 128
)

// hostThresholdOverrides is host ID -> partial thresholds. A partial only
// carries the parameter names that differ from the global set.
type hostThresholdOverrides map[string]map[string]float64

// alertSettingsResponse is the shared GET/PUT payload. HostThresholds is always
// a non-nil map so it encodes as {} rather than null.
type alertSettingsResponse struct {
	Success        bool                   `json:"success"`
	Thresholds     map[string]any         `json:"thresholds"`
	Defaults       map[string]any         `json:"defaults"`
	HostThresholds hostThresholdOverrides `json:"hostThresholds"`
}

// alertSettingsUpdate is the PUT body: pointer fields so an absent field keeps
// the stored value. Unknown fields are ignored by the decoder. HostThresholds
// is the wire name of the per-host map; when present it replaces the stored map
// as a whole ({} clears it). It stays raw so an explicit null is rejected
// instead of being mistaken for an absent field.
type alertSettingsUpdate struct {
	DiskWarn       *float64        `json:"disk_warn"`
	DiskCrit       *float64        `json:"disk_crit"`
	PoolWarn       *float64        `json:"pool_warn"`
	PoolCrit       *float64        `json:"pool_crit"`
	CPUWarn        *float64        `json:"cpu_warn"`
	CPUCrit        *float64        `json:"cpu_crit"`
	HostThresholds json.RawMessage `json:"hostThresholds"`
}

// apply overlays the fields present in the body onto thresholds.
func (u alertSettingsUpdate) apply(thresholds *Thresholds) {
	values := map[string]*float64{
		"disk_warn": u.DiskWarn,
		"disk_crit": u.DiskCrit,
		"pool_warn": u.PoolWarn,
		"pool_crit": u.PoolCrit,
		"cpu_warn":  u.CPUWarn,
		"cpu_crit":  u.CPUCrit,
	}
	applyThresholdValues(thresholds, pointerValues(values))
}

// pointerValues drops the nil pointers from a parameter map.
func pointerValues(values map[string]*float64) map[string]float64 {
	out := make(map[string]float64, len(values))
	for param, value := range values {
		if value != nil {
			out[param] = *value
		}
	}
	return out
}

// thresholdsMap renders thresholds as the stored and wire map, every field in
// the fixed query-parameter order.
func thresholdsMap(thresholds Thresholds) map[string]any {
	out := make(map[string]any, len(thresholdParams))
	for _, override := range thresholdParams {
		out[override.param] = *override.field(&thresholds)
	}
	return out
}

// applyThresholdValues overlays one parameter map onto thresholds.
func applyThresholdValues(thresholds *Thresholds, values map[string]float64) {
	for _, override := range thresholdParams {
		if value, ok := values[override.param]; ok {
			*override.field(thresholds) = value
		}
	}
}

// thresholdFieldValue reads one parameter from a set.
func thresholdFieldValue(thresholds Thresholds, param string) (float64, bool) {
	for _, override := range thresholdParams {
		if override.param == param {
			return *override.field(&thresholds), true
		}
	}
	return 0, false
}

// hostIDTooLong reports whether a trimmed host ID exceeds the character limit.
func hostIDTooLong(id string) bool {
	return utf8.RuneCountInString(id) > maxHostIDLength
}

// thresholdRange is the accepted range for one parameter, matching
// Thresholds.Validate.
func thresholdRange(param string) string {
	if strings.HasPrefix(param, "cpu_") {
		return "(0, 150]"
	}
	return "(0, 100]"
}

// thresholdValueInRange reports whether value is finite and inside the global
// range for param.
func thresholdValueInRange(param string, value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return false
	}
	if strings.HasPrefix(param, "cpu_") {
		return value <= 150
	}
	return value <= 100
}

// validateHostThresholdMerges checks every host's partial over the global set.
// The error names the host and, through Thresholds.Validate, the field.
func validateHostThresholdMerges(hosts hostThresholdOverrides, global Thresholds) error {
	ids := make([]string, 0, len(hosts))
	for id := range hosts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		merged := global
		applyThresholdValues(&merged, hosts[id])
		if err := merged.Validate(); err != nil {
			return fmt.Errorf("hostThresholds[%q]: %v", id, err)
		}
	}
	return nil
}

// validateHostThresholdsUpdate validates the PUT host map against the global
// set after this request's global update. It normalizes host IDs (trimmed) and
// stores only the keys that differ from the global set.
func validateHostThresholdsUpdate(raw map[string]map[string]json.RawMessage, global Thresholds) (hostThresholdOverrides, error) {
	if len(raw) > maxHostThresholdHosts {
		return nil, fmt.Errorf("hostThresholds: at most %d hosts are allowed", maxHostThresholdHosts)
	}

	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	hosts := hostThresholdOverrides{}
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		id := strings.TrimSpace(key)
		if id == "" {
			return nil, fmt.Errorf("hostThresholds: host ID must not be blank")
		}
		if hostIDTooLong(id) {
			return nil, fmt.Errorf("hostThresholds: host ID %q is longer than %d characters", id, maxHostIDLength)
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, fmt.Errorf("hostThresholds: duplicate host ID %q", id)
		}
		seen[id] = struct{}{}

		if raw[key] == nil {
			return nil, fmt.Errorf("hostThresholds[%q]: must be an object", id)
		}
		params := make([]string, 0, len(raw[key]))
		for param := range raw[key] {
			params = append(params, param)
		}
		sort.Strings(params)

		partial := map[string]float64{}
		for _, param := range params {
			if _, known := thresholdFieldValue(global, param); !known {
				return nil, fmt.Errorf("hostThresholds[%q]: unknown threshold %q", id, param)
			}
			var decoded any
			if err := json.Unmarshal(raw[key][param], &decoded); err != nil {
				return nil, fmt.Errorf("hostThresholds[%q]: %s is not a number", id, param)
			}
			value, ok := decodeThresholdValue(decoded)
			if !ok {
				return nil, fmt.Errorf("hostThresholds[%q]: %s is not a number", id, param)
			}
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, fmt.Errorf("hostThresholds[%q]: %s must be a finite number", id, param)
			}
			if !thresholdValueInRange(param, value) {
				return nil, fmt.Errorf("hostThresholds[%q]: %s must be in %s", id, param, thresholdRange(param))
			}
			partial[param] = value
		}

		merged := global
		applyThresholdValues(&merged, partial)
		if err := merged.Validate(); err != nil {
			return nil, fmt.Errorf("hostThresholds[%q]: %v", id, err)
		}

		// Only the keys that actually differ from the global set are stored.
		filtered := map[string]float64{}
		for param, value := range partial {
			if globalValue, _ := thresholdFieldValue(global, param); globalValue != value {
				filtered[param] = value
			}
		}
		if len(filtered) > 0 {
			hosts[id] = filtered
		}
	}
	return hosts, nil
}

// forHost overlays one host's stored partial overrides onto the global set.
// Hosts without an entry use the global set unchanged.
func (h hostThresholdOverrides) forHost(hostID string, global Thresholds) Thresholds {
	partial, ok := h[strings.TrimSpace(hostID)]
	if !ok {
		return global
	}
	thresholds := global
	applyThresholdValues(&thresholds, partial)
	return thresholds
}

// hostContainerValues normalizes the stored per-host map. The settings store
// returns the generic JSON shape (map[string]any); tests and embedders may hand
// in the typed maps directly.
func hostContainerValues(raw any) (map[string]any, bool) {
	switch value := raw.(type) {
	case map[string]any:
		return value, true
	case hostThresholdOverrides:
		out := make(map[string]any, len(value))
		for id, partial := range value {
			out[id] = partial
		}
		return out, true
	case map[string]map[string]float64:
		out := make(map[string]any, len(value))
		for id, partial := range value {
			out[id] = partial
		}
		return out, true
	}
	return nil, false
}

// hostEntryValues normalizes one host's partial map to the generic JSON shape.
func hostEntryValues(raw any) (map[string]any, bool) {
	switch value := raw.(type) {
	case map[string]any:
		return value, true
	case map[string]float64:
		out := make(map[string]any, len(value))
		for param, threshold := range value {
			out[param] = threshold
		}
		return out, true
	}
	return nil, false
}

// resolveStoredHostThresholds tolerantly decodes the stored host_thresholds
// value over the resolved global set. It never fails: every bad entry is
// dropped (keeping the good ones) and each distinct reason is returned so the
// caller can log it once.
func resolveStoredHostThresholds(raw any, global Thresholds) (hostThresholdOverrides, []string) {
	hosts := hostThresholdOverrides{}
	if raw == nil {
		return hosts, nil
	}
	values, ok := hostContainerValues(raw)
	if !ok {
		return hosts, []string{"stored host_thresholds is not an object, ignoring it"}
	}

	issues := []string{}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > maxHostThresholdHosts {
		issues = append(issues, fmt.Sprintf("stored host_thresholds has %d hosts (max %d), keeping the first %d", len(keys), maxHostThresholdHosts, maxHostThresholdHosts))
		keys = keys[:maxHostThresholdHosts]
	}

	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		id := strings.TrimSpace(key)
		switch {
		case id == "":
			issues = append(issues, "stored host_thresholds has a blank host ID, ignoring it")
			continue
		case hostIDTooLong(id):
			issues = append(issues, fmt.Sprintf("stored host_thresholds host ID %q is longer than %d characters, ignoring it", id, maxHostIDLength))
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			issues = append(issues, fmt.Sprintf("stored host_thresholds has a duplicate host ID %q, ignoring it", id))
			continue
		}
		seen[id] = struct{}{}

		entry, ok := hostEntryValues(values[key])
		if !ok {
			issues = append(issues, fmt.Sprintf("stored host_thresholds entry for %q is not an object, ignoring it", id))
			continue
		}
		partial, entryIssues := decodeStoredHostPartial(id, entry, global)
		issues = append(issues, entryIssues...)
		if len(partial) > 0 {
			hosts[id] = partial
		}
	}
	return hosts, issues
}

// decodeStoredHostPartial decodes one host's stored partial. Unknown keys,
// non-numeric values and out-of-range values drop only that key; a merged set
// that fails Validate drops the whole host entry.
func decodeStoredHostPartial(id string, entry map[string]any, global Thresholds) (map[string]float64, []string) {
	issues := []string{}
	params := make([]string, 0, len(entry))
	for param := range entry {
		params = append(params, param)
	}
	sort.Strings(params)

	partial := map[string]float64{}
	for _, param := range params {
		if _, known := thresholdFieldValue(global, param); !known {
			issues = append(issues, fmt.Sprintf("stored host_thresholds for %q has unknown threshold %q, ignoring it", id, param))
			continue
		}
		value, ok := decodeThresholdValue(entry[param])
		if !ok {
			issues = append(issues, fmt.Sprintf("stored host_thresholds for %q: %s is not a number, ignoring it", id, param))
			continue
		}
		if !thresholdValueInRange(param, value) {
			issues = append(issues, fmt.Sprintf("stored host_thresholds for %q: %s must be in %s, ignoring it", id, param, thresholdRange(param)))
			continue
		}
		partial[param] = value
	}

	merged := global
	applyThresholdValues(&merged, partial)
	if err := merged.Validate(); err != nil {
		return nil, append(issues, fmt.Sprintf("stored host_thresholds for %q is invalid (%v), ignoring it", id, err))
	}
	return partial, issues
}

// decodeThresholdValue tolerantly decodes one stored value: a JSON number
// (float64 or json.Number), an int/int64 or a numeric string. It reports false
// for anything else, including a parse error.
func decodeThresholdValue(raw any) (float64, bool) {
	switch value := raw.(type) {
	case float64:
		return value, true
	case json.Number:
		if parsed, err := value.Float64(); err == nil {
			return parsed, true
		}
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

// resolveStoredThresholds merges stored values over the defaults, validates
// the result and reports every reason a stored value could not be used as is.
// A malformed field falls back to its default; an invalid merged set falls
// back to all defaults rather than failing a read.
func resolveStoredThresholds(values map[string]any) (Thresholds, []string) {
	thresholds := DefaultThresholds()
	issues := []string{}
	for _, override := range thresholdParams {
		raw, ok := values[override.param]
		if !ok {
			continue
		}
		value, ok := decodeThresholdValue(raw)
		if !ok {
			issues = append(issues, fmt.Sprintf("stored %s is not a number, using the default", override.param))
			continue
		}
		*override.field(&thresholds) = value
	}
	if err := thresholds.Validate(); err != nil {
		return DefaultThresholds(), append(issues, fmt.Sprintf("stored thresholds are invalid (%v), using the defaults", err))
	}
	return thresholds, issues
}

// storedThresholds is resolveStoredThresholds without the reported issues.
func storedThresholds(values map[string]any) Thresholds {
	thresholds, _ := resolveStoredThresholds(values)
	return thresholds
}

// settingsFallbackLog remembers the fallback reasons already logged, so a
// persistently broken stored set logs once per distinct reason instead of on
// every snapshot.
type settingsFallbackLog struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// first records reason and reports whether it had not been seen before.
func (l *settingsFallbackLog) first(reason string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.seen[reason]; ok {
		return false
	}
	if l.seen == nil {
		l.seen = make(map[string]struct{})
	}
	l.seen[reason] = struct{}{}
	return true
}

// resolveSettings decodes a loaded settings page into the global set and the
// per-host partials, logging every fallback reason at most once.
func (a *API) resolveSettings(values map[string]any) (Thresholds, hostThresholdOverrides) {
	global, issues := resolveStoredThresholds(values)
	for _, issue := range issues {
		a.logSettingsFallback(issue)
	}
	hosts, hostIssues := resolveStoredHostThresholds(values[hostThresholdsField], global)
	for _, issue := range hostIssues {
		a.logSettingsFallback(issue)
	}
	return global, hosts
}

// evaluationOverrides returns the thresholds the snapshot path evaluates with:
// the persisted global set and per-host partials when a settings store is
// configured, the built-in defaults otherwise. It never fails the caller: a
// store error or a malformed/invalid stored set degrades to the defaults and is
// logged at most once per distinct reason, so a broken store cannot spam the
// log or stop the webhook notifier.
func (a *API) evaluationOverrides() (Thresholds, hostThresholdOverrides) {
	if a.settings == nil {
		return DefaultThresholds(), hostThresholdOverrides{}
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		a.logSettingsFallback("load failed: " + err.Error())
		return DefaultThresholds(), hostThresholdOverrides{}
	}
	return a.resolveSettings(values)
}

// evaluationThresholds is the global set only, kept for callers that do not
// evaluate individual hosts.
func (a *API) evaluationThresholds() Thresholds {
	global, _ := a.evaluationOverrides()
	return global
}

// logSettingsFallback logs one fallback reason once per API instance.
func (a *API) logSettingsFallback(reason string) {
	if a.settingsLog.first(reason) {
		log.Printf("alert thresholds: %s", reason)
	}
}

// loadAlertSettings reads the persisted global set and per-host partials. Only
// a store error is returned; a malformed stored value degrades and is logged.
func (a *API) loadAlertSettings() (Thresholds, hostThresholdOverrides, error) {
	if a.settings == nil {
		return DefaultThresholds(), hostThresholdOverrides{}, nil
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		return Thresholds{}, nil, fmt.Errorf("load alert settings: %w", err)
	}
	global, hosts := a.resolveSettings(values)
	return global, hosts, nil
}

// writeAlertSettings writes the shared success shape. hosts is normalized to an
// empty map so hostThresholds is never null on the wire.
func writeAlertSettings(w http.ResponseWriter, status int, thresholds Thresholds, hosts hostThresholdOverrides) {
	if hosts == nil {
		hosts = hostThresholdOverrides{}
	}
	writeJSON(w, status, alertSettingsResponse{
		Success:        true,
		Thresholds:     thresholdsMap(thresholds),
		Defaults:       thresholdsMap(DefaultThresholds()),
		HostThresholds: hosts,
	})
}

// handleAlertSettings serves the persisted threshold overrides: GET returns
// them merged over the defaults (plus the stored per-host partials), PUT merges
// a partial body, validates the result and persists the complete set.
func (a *API) handleAlertSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.getAlertSettings(w, r)
	case http.MethodPut:
		a.putAlertSettings(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
	}
}

func (a *API) getAlertSettings(w http.ResponseWriter, r *http.Request) {
	thresholds, hosts, err := a.loadAlertSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeAlertSettings(w, http.StatusOK, thresholds, hosts)
}

func (a *API) putAlertSettings(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}

	// The per-host map can hold 200 hosts with six parameters each, so the
	// body cap is larger than the six global fields alone would need.
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var update alertSettingsUpdate
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	// Merge over what is stored, so a partial body keeps the other values.
	// The lock serializes this read-modify-write with the silence writes.
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	thresholds, hosts, err := a.loadAlertSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	update.apply(&thresholds)
	if err := thresholds.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	// An absent hostThresholds keeps the stored map; a present one replaces it
	// as a whole, so {} clears every override.
	newHosts := hosts
	if len(update.HostThresholds) > 0 {
		if bytes.Equal(bytes.TrimSpace(update.HostThresholds), []byte("null")) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "hostThresholds must be an object"})
			return
		}
		var rawHosts map[string]map[string]json.RawMessage
		if err := json.Unmarshal(update.HostThresholds, &rawHosts); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "hostThresholds: " + err.Error()})
			return
		}
		newHosts, err = validateHostThresholdsUpdate(rawHosts, thresholds)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
			return
		}
	}
	// Even a global-only update must leave every stored host's merged set valid.
	if err := validateHostThresholdMerges(newHosts, thresholds); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	// Persist the complete set so a partial update stays consistent. The
	// settings store upserts field by field and leaves other page fields (the
	// silences) untouched.
	values := thresholdsMap(thresholds)
	values[hostThresholdsField] = newHosts
	if err := a.settings.Save(alertSettingsPage, values); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeAlertSettings(w, http.StatusOK, thresholds, newHosts)
}
