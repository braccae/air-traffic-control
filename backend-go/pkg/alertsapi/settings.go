package alertsapi

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Settings persists global setting values. *plugin.SettingsStore satisfies it;
// alertsapi does not import pkg/plugin, so main passes the store in and tests
// pass a fake.
type Settings interface {
	Load(pageID string) (map[string]any, error)
	Save(pageID string, values map[string]any) error
}

// alertSettingsPage is the SettingsStore page holding the global overrides.
const alertSettingsPage = "alerts"

// alertSettingsResponse is the shared GET/PUT payload.
type alertSettingsResponse struct {
	Success    bool           `json:"success"`
	Thresholds map[string]any `json:"thresholds"`
	Defaults   map[string]any `json:"defaults"`
}

// alertSettingsUpdate is the PUT body: pointer fields so an absent field keeps
// the stored value. Unknown fields are ignored by the decoder.
type alertSettingsUpdate struct {
	DiskWarn *float64 `json:"disk_warn"`
	DiskCrit *float64 `json:"disk_crit"`
	PoolWarn *float64 `json:"pool_warn"`
	PoolCrit *float64 `json:"pool_crit"`
	CPUWarn  *float64 `json:"cpu_warn"`
	CPUCrit  *float64 `json:"cpu_crit"`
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
	for _, override := range thresholdParams {
		if value := values[override.param]; value != nil {
			*override.field(thresholds) = *value
		}
	}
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

// evaluationThresholds returns the thresholds the snapshot path evaluates
// with: the persisted set when a settings store is configured, the built-in
// defaults otherwise. It never fails the caller: a store error or a
// malformed/invalid stored set degrades to the defaults and is logged at most
// once per distinct reason, so a broken store cannot spam the log or stop the
// webhook notifier.
func (a *API) evaluationThresholds() Thresholds {
	if a.settings == nil {
		return DefaultThresholds()
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		a.logSettingsFallback("load failed: " + err.Error())
		return DefaultThresholds()
	}
	thresholds, issues := resolveStoredThresholds(values)
	for _, issue := range issues {
		a.logSettingsFallback(issue)
	}
	return thresholds
}

// logSettingsFallback logs one fallback reason once per API instance.
func (a *API) logSettingsFallback(reason string) {
	if a.settingsLog.first(reason) {
		log.Printf("alert thresholds: %s", reason)
	}
}

// loadThresholds reads and merges the persisted thresholds. Only a store error
// is returned; a malformed stored set degrades to the defaults.
func (a *API) loadThresholds() (Thresholds, error) {
	if a.settings == nil {
		return DefaultThresholds(), nil
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		return Thresholds{}, fmt.Errorf("load alert settings: %w", err)
	}
	return storedThresholds(values), nil
}

// writeAlertSettings writes the shared success shape.
func writeAlertSettings(w http.ResponseWriter, status int, thresholds Thresholds) {
	writeJSON(w, status, alertSettingsResponse{
		Success:    true,
		Thresholds: thresholdsMap(thresholds),
		Defaults:   thresholdsMap(DefaultThresholds()),
	})
}

// handleAlertSettings serves the persisted threshold overrides: GET returns
// them merged over the defaults, PUT merges a partial body, validates the
// result and persists the complete set.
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
	thresholds, err := a.loadThresholds()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeAlertSettings(w, http.StatusOK, thresholds)
}

func (a *API) putAlertSettings(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var update alertSettingsUpdate
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	// Merge over what is stored, so a partial body keeps the other values.
	// The lock serializes this read-modify-write with the silence writes.
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	thresholds, err := a.loadThresholds()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	update.apply(&thresholds)
	if err := thresholds.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	// Persist the complete set so a partial update stays consistent.
	if err := a.settings.Save(alertSettingsPage, thresholdsMap(thresholds)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeAlertSettings(w, http.StatusOK, thresholds)
}
