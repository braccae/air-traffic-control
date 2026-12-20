package alertsapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
}

// apply overlays the fields present in the body onto thresholds.
func (u alertSettingsUpdate) apply(thresholds *Thresholds) {
	values := map[string]*float64{
		"disk_warn": u.DiskWarn,
		"disk_crit": u.DiskCrit,
		"pool_warn": u.PoolWarn,
		"pool_crit": u.PoolCrit,
	}
	for _, override := range thresholdParams {
		if value := values[override.param]; value != nil {
			*override.field(thresholds) = *value
		}
	}
}

// thresholdsMap renders thresholds as the stored and wire map, all four fields
// in the fixed query-parameter order.
func thresholdsMap(thresholds Thresholds) map[string]any {
	out := make(map[string]any, len(thresholdParams))
	for _, override := range thresholdParams {
		out[override.param] = *override.field(&thresholds)
	}
	return out
}

// thresholdValue tolerantly decodes one stored value: a JSON number (float64
// or json.Number), an int/int64 or a numeric string. Anything else, including a
// parse error, uses fallback.
func thresholdValue(raw any, fallback float64) float64 {
	switch value := raw.(type) {
	case float64:
		return value
	case json.Number:
		if parsed, err := value.Float64(); err == nil {
			return parsed
		}
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
			return parsed
		}
	}
	return fallback
}

// storedThresholds merges stored values over the defaults and validates the
// result. A malformed field falls back to its default; an invalid merged set
// falls back to all defaults rather than failing a read.
func storedThresholds(values map[string]any) Thresholds {
	thresholds := DefaultThresholds()
	for _, override := range thresholdParams {
		if raw, ok := values[override.param]; ok {
			field := override.field(&thresholds)
			*field = thresholdValue(raw, *field)
		}
	}
	if err := thresholds.Validate(); err != nil {
		return DefaultThresholds()
	}
	return thresholds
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
// result and persists all four values.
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
