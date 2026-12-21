package alertsapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Silence mutes one alert rule for one host (or every host when HostID is
// empty) until Until. ID is deterministic, so an identical silence is
// idempotent instead of a duplicate.
type Silence struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	HostID  string    `json:"hostId,omitempty"`
	Until   time.Time `json:"until"`
	Created time.Time `json:"created"`
	Reason  string    `json:"reason,omitempty"`
}

// Silence limits.
const (
	SilenceDefaultDuration = time.Hour
	SilenceMaxDuration     = 7 * 24 * time.Hour
	MaxSilences            = 100
	MaxSilenceReason       = 200

	// silenceSettingsKey is the alerts settings page field holding the array.
	silenceSettingsKey = "silences"
)

// alertKinds lists the rule kinds a silence or acknowledgment can name, in
// validation order. It must carry every kind the rule engine can emit: a kind
// missing here can never be muted. Keep it in step with the Kind* constants in
// rules.go.
var alertKinds = []string{
	KindDiskUsage, KindPoolUsage, KindUPSOnBattery, KindUPSLowBattery,
	KindUPSOverloaded, KindCPUTemperature, KindMemoryUsage, KindSMARTHealth, KindServiceFailed,
	KindMDRAIDDegraded, KindMDRAIDFailed, KindCertificateExpiry,
	KindZFSPoolDegraded, KindZFSPoolFailed, KindSecurityCritical,
	KindSecurityWarning, KindSensorCritical, KindSensorWarning,
	KindClockUnsynchronized, KindRebootRequired, KindKernelUpdatePending,
}

func isAlertKind(kind string) bool {
	for _, known := range alertKinds {
		if kind == known {
			return true
		}
	}
	return false
}

// Active reports whether the silence has not expired at at.
func (s Silence) Active(at time.Time) bool { return s.Until.After(at) }

// Matches reports whether s mutes alert at at: same kind, every host or the
// alert's host, and not expired.
func (s Silence) Matches(alert Alert, at time.Time) bool {
	if s.Kind != alert.Kind {
		return false
	}
	if s.HostID != "" && s.HostID != alert.HostID {
		return false
	}
	return s.Active(at)
}

// Validate rejects a silence an operator could not rely on. Errors name the
// offending field and never echo the payload back.
func (s Silence) Validate(at time.Time) error {
	if !isAlertKind(s.Kind) {
		return fmt.Errorf("kind: must be one of %s", strings.Join(alertKinds, ", "))
	}
	if s.HostID != "" && strings.TrimSpace(s.HostID) == "" {
		return fmt.Errorf("hostId: must not be blank")
	}
	if !s.Until.After(at) {
		return fmt.Errorf("until: must be in the future")
	}
	if s.Until.After(at.Add(SilenceMaxDuration)) {
		return fmt.Errorf("until: must be at most %d days away", int(SilenceMaxDuration/(24*time.Hour)))
	}
	if len([]rune(s.Reason)) > MaxSilenceReason {
		return fmt.Errorf("reason: must be at most %d characters", MaxSilenceReason)
	}
	return nil
}

// silenceID is the first 12 hex characters of
// sha256(kind|hostId|until RFC3339Nano|reason). Until is normalized to UTC so
// the same instant in another zone hashes the same.
func silenceID(kind, hostID string, until time.Time, reason string) string {
	sum := sha256.Sum256([]byte(kind + "|" + hostID + "|" + until.UTC().Format(time.RFC3339Nano) + "|" + reason))
	return hex.EncodeToString(sum[:])[:12]
}

// clock is the API clock: time.Now unless a test injects one.
func (a *API) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// loadSilences reads every stored silence. A nil store is an empty list, a
// store error is returned and a malformed stored value is logged once and
// read as an empty list.
func (a *API) loadSilences() ([]Silence, error) {
	if a.settings == nil {
		return []Silence{}, nil
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		return nil, err
	}
	return a.decodeSilences(values[silenceSettingsKey]), nil
}

// saveSilences rewrites only the silences field after loading the page, so
// the stored thresholds survive. Callers hold settingsMu.
func (a *API) saveSilences(silences []Silence) error {
	if a.settings == nil {
		return fmt.Errorf("settings store unavailable")
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		return err
	}
	values[silenceSettingsKey] = silences
	return a.settings.Save(alertSettingsPage, values)
}

// decodeSilences tolerantly reads the stored value: a missing key is an empty
// list, a malformed or wrongly typed value logs one fallback and is read as an
// empty list, and individual invalid entries are dropped.
func (a *API) decodeSilences(raw any) []Silence {
	entries, ok := silenceEntries(raw)
	if !ok {
		a.logSettingsFallback("stored silences are malformed, ignoring them")
		return []Silence{}
	}
	silences := make([]Silence, 0, len(entries))
	for _, entry := range entries {
		encoded, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		var silence Silence
		if err := json.Unmarshal(encoded, &silence); err != nil {
			continue
		}
		if normalized, ok := normalizeSilence(silence); ok {
			silences = append(silences, normalized)
		}
	}
	return silences
}

// silenceEntries accepts every shape a stored list comes back as: the decoded
// JSON array, the typed slice an in-memory fake keeps, or raw JSON. nil is a
// missing key, and a scalar or string is a wrongly typed value.
func silenceEntries(raw any) ([]any, bool) {
	if raw == nil {
		return nil, true
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	var entries []any
	if err := json.Unmarshal(encoded, &entries); err != nil {
		return nil, false
	}
	return entries, true
}

// normalizeSilence trims and re-derives one stored entry. It reports false for
// an entry that cannot be used: unknown kind, missing until or oversized reason.
func normalizeSilence(s Silence) (Silence, bool) {
	s.Kind = strings.TrimSpace(s.Kind)
	s.HostID = strings.TrimSpace(s.HostID)
	if !isAlertKind(s.Kind) || s.Until.IsZero() || len([]rune(s.Reason)) > MaxSilenceReason {
		return Silence{}, false
	}
	s.ID = silenceID(s.Kind, s.HostID, s.Until, s.Reason)
	return s, true
}

// pruneExpired drops the silences that are no longer active at at.
func pruneExpired(silences []Silence, at time.Time) []Silence {
	active := make([]Silence, 0, len(silences))
	for _, silence := range silences {
		if silence.Active(at) {
			active = append(active, silence)
		}
	}
	return active
}

// sortSilences orders by Until ascending, then ID.
func sortSilences(silences []Silence) {
	sort.Slice(silences, func(i, j int) bool {
		if !silences[i].Until.Equal(silences[j].Until) {
			return silences[i].Until.Before(silences[j].Until)
		}
		return silences[i].ID < silences[j].ID
	})
}

// activeSilences returns the unexpired silences for evaluation. It never
// fails: a load error is logged once per reason and behaves as none.
func (a *API) activeSilences(at time.Time) []Silence {
	silences, err := a.loadSilences()
	if err != nil {
		a.logSettingsFallback("load silences failed: " + err.Error())
		return nil
	}
	return pruneExpired(silences, at)
}

// silenceRequest is the POST body. DurationMinutes and until are mutually
// exclusive; neither means SilenceDefaultDuration. Unknown fields are ignored.
type silenceRequest struct {
	Kind            string `json:"kind"`
	HostID          string `json:"hostId"`
	DurationMinutes *int   `json:"durationMinutes"`
	Until           string `json:"until"`
	Reason          string `json:"reason"`
}

// silence turns the request into a validated Silence at now.
func (r silenceRequest) silence(now time.Time) (Silence, error) {
	hostID := strings.TrimSpace(r.HostID)
	if r.HostID != "" && hostID == "" {
		return Silence{}, fmt.Errorf("hostId: must not be blank")
	}
	until, err := r.resolveUntil(now)
	if err != nil {
		return Silence{}, err
	}
	silence := Silence{
		Kind:    strings.TrimSpace(r.Kind),
		HostID:  hostID,
		Until:   until.UTC(),
		Created: now.UTC(),
		Reason:  strings.TrimSpace(r.Reason),
	}
	silence.ID = silenceID(silence.Kind, silence.HostID, silence.Until, silence.Reason)
	if err := silence.Validate(now); err != nil {
		return Silence{}, err
	}
	return silence, nil
}

// resolveUntil resolves the requested end: an explicit RFC3339 timestamp, a
// minute duration, or the default.
func (r silenceRequest) resolveUntil(now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(r.Until)
	switch {
	case r.DurationMinutes != nil && raw != "":
		return time.Time{}, fmt.Errorf("durationMinutes and until are mutually exclusive")
	case r.DurationMinutes != nil:
		minutes := *r.DurationMinutes
		if minutes < 1 {
			return time.Time{}, fmt.Errorf("durationMinutes: must be at least 1")
		}
		if time.Duration(minutes)*time.Minute > SilenceMaxDuration {
			return time.Time{}, fmt.Errorf("durationMinutes: must be at most %d", int(SilenceMaxDuration/time.Minute))
		}
		return now.Add(time.Duration(minutes) * time.Minute), nil
	case raw != "":
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("until: must be an RFC3339 timestamp")
		}
		return parsed, nil
	default:
		return now.Add(SilenceDefaultDuration), nil
	}
}

// silencesResponse is the GET payload; Silences is always a list.
type silencesResponse struct {
	Success  bool      `json:"success"`
	Silences []Silence `json:"silences"`
	Count    int       `json:"count"`
}

// silenceResponse is the POST payload.
type silenceResponse struct {
	Success bool    `json:"success"`
	Silence Silence `json:"silence"`
}

// handleSilences serves the persisted time-bounded silences.
func (a *API) handleSilences(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.getSilences(w, r)
	case http.MethodPost:
		a.postSilence(w, r)
	case http.MethodDelete:
		a.deleteSilence(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
	}
}

// getSilences lists the active silences, pruning expired ones from the store.
func (a *API) getSilences(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusOK, silencesResponse{Success: true, Silences: []Silence{}})
		return
	}

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()

	silences, err := a.loadSilences()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpired(silences, a.clock())
	if len(active) != len(silences) {
		if err := a.saveSilences(active); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
			return
		}
	}
	sortSilences(active)
	writeJSON(w, http.StatusOK, silencesResponse{Success: true, Silences: active, Count: len(active)})
}

// postSilence validates and stores one silence. An identical one already
// stored is returned as is, so retries do not duplicate it.
func (a *API) postSilence(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var request silenceRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	now := a.clock()
	silence, err := request.silence(now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()

	stored, err := a.loadSilences()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpired(stored, now)
	for _, existing := range active {
		if existing.ID == silence.ID {
			writeJSON(w, http.StatusOK, silenceResponse{Success: true, Silence: existing})
			return
		}
	}
	if len(active) >= MaxSilences {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("silences: at most %d active silences are allowed", MaxSilences),
		})
		return
	}
	active = append(active, silence)
	if err := a.saveSilences(active); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, silenceResponse{Success: true, Silence: silence})
}

// deleteSilence removes one active silence by id.
func (a *API) deleteSilence(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id: required"})
		return
	}

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()

	stored, err := a.loadSilences()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpired(stored, a.clock())
	kept := make([]Silence, 0, len(active))
	found := false
	for _, silence := range active {
		if silence.ID == id {
			found = true
			continue
		}
		kept = append(kept, silence)
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "silence not found"})
		return
	}
	if err := a.saveSilences(kept); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}
