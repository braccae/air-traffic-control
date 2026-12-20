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

// Acknowledgment mutes one alert instance (kind + host + optional source)
// until Until while keeping it visible and active. Unlike a silence it always
// names a host, and an empty Source matches every source of that kind on it.
// ID is deterministic, so an identical acknowledgment is idempotent instead of
// a duplicate.
type Acknowledgment struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	HostID  string    `json:"hostId"`
	Source  string    `json:"source,omitempty"`
	Until   time.Time `json:"until"`
	Created time.Time `json:"created"`
	Reason  string    `json:"reason,omitempty"`
}

// Acknowledgment limits.
const (
	AcknowledgmentDefaultDuration = 4 * time.Hour
	AcknowledgmentMaxDuration     = 7 * 24 * time.Hour
	MaxAcknowledgments            = 100
	MaxAcknowledgmentReason       = 200

	// acknowledgmentSettingsKey is the alerts settings page field holding the array.
	acknowledgmentSettingsKey = "acknowledgments"
)

// Active reports whether the acknowledgment has not expired at at.
func (s Acknowledgment) Active(at time.Time) bool { return s.Until.After(at) }

// Matches reports whether s mutes alert at at: same kind, same host, every
// source or the alert's source, and not expired.
func (s Acknowledgment) Matches(alert Alert, at time.Time) bool {
	if s.Kind != alert.Kind || s.HostID != alert.HostID {
		return false
	}
	if s.Source != "" && s.Source != alert.Source {
		return false
	}
	return s.Active(at)
}

// Validate rejects an acknowledgment an operator could not rely on. Errors
// name the offending field and never echo the payload back.
func (s Acknowledgment) Validate(at time.Time) error {
	if !isAlertKind(s.Kind) {
		return fmt.Errorf("kind: must be one of %s", strings.Join(alertKinds, ", "))
	}
	if strings.TrimSpace(s.HostID) == "" {
		return fmt.Errorf("hostId: required")
	}
	if !s.Until.After(at) {
		return fmt.Errorf("until: must be in the future")
	}
	if s.Until.After(at.Add(AcknowledgmentMaxDuration)) {
		return fmt.Errorf("until: must be at most %d days away", int(AcknowledgmentMaxDuration/(24*time.Hour)))
	}
	if len([]rune(s.Reason)) > MaxAcknowledgmentReason {
		return fmt.Errorf("reason: must be at most %d characters", MaxAcknowledgmentReason)
	}
	return nil
}

// acknowledgmentID is the first 12 hex characters of sha256 over kind, hostId,
// source, until (RFC3339Nano, UTC) and reason. Each field is length-prefixed,
// so the encoding is unambiguous even when a field contains a separator-like
// character, and Until is normalized to UTC so the same instant hashes the same.
func acknowledgmentID(kind, hostID, source string, until time.Time, reason string) string {
	fields := []string{kind, hostID, source, until.UTC().Format(time.RFC3339Nano), reason}
	var b strings.Builder
	for _, field := range fields {
		fmt.Fprintf(&b, "%d:%s", len(field), field)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])[:12]
}

// loadAcknowledgments reads every stored acknowledgment. A nil store is an
// empty list, a store error is returned and a malformed stored value is logged
// once and read as an empty list.
func (a *API) loadAcknowledgments() ([]Acknowledgment, error) {
	if a.settings == nil {
		return []Acknowledgment{}, nil
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		return nil, err
	}
	return a.decodeAcknowledgments(values[acknowledgmentSettingsKey]), nil
}

// saveAcknowledgments rewrites only the acknowledgments field after loading
// the page, so the stored thresholds and silences survive. Callers hold
// settingsMu.
func (a *API) saveAcknowledgments(acknowledgments []Acknowledgment) error {
	if a.settings == nil {
		return fmt.Errorf("settings store unavailable")
	}
	values, err := a.settings.Load(alertSettingsPage)
	if err != nil {
		return err
	}
	values[acknowledgmentSettingsKey] = acknowledgments
	return a.settings.Save(alertSettingsPage, values)
}

// decodeAcknowledgments tolerantly reads the stored value: a missing key is an
// empty list, a malformed or wrongly typed value logs one fallback and is read
// as an empty list, and individual invalid entries are dropped.
func (a *API) decodeAcknowledgments(raw any) []Acknowledgment {
	entries, ok := acknowledgmentEntries(raw)
	if !ok {
		a.logSettingsFallback("stored acknowledgments are malformed, ignoring them")
		return []Acknowledgment{}
	}
	acknowledgments := make([]Acknowledgment, 0, len(entries))
	for _, entry := range entries {
		encoded, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		var acknowledgment Acknowledgment
		if err := json.Unmarshal(encoded, &acknowledgment); err != nil {
			continue
		}
		if normalized, ok := normalizeAcknowledgment(acknowledgment); ok {
			acknowledgments = append(acknowledgments, normalized)
		}
	}
	return acknowledgments
}

// acknowledgmentEntries accepts every shape a stored list comes back as: the
// decoded JSON array, the typed slice an in-memory fake keeps, or raw JSON. nil
// is a missing key, and a scalar or string is a wrongly typed value.
func acknowledgmentEntries(raw any) ([]any, bool) {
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

// normalizeAcknowledgment trims and re-derives one stored entry. It reports
// false for an entry that cannot be used: unknown kind, blank host, missing
// until or oversized reason.
func normalizeAcknowledgment(s Acknowledgment) (Acknowledgment, bool) {
	s.Kind = strings.TrimSpace(s.Kind)
	s.HostID = strings.TrimSpace(s.HostID)
	s.Source = strings.TrimSpace(s.Source)
	if !isAlertKind(s.Kind) || s.HostID == "" || s.Until.IsZero() || len([]rune(s.Reason)) > MaxAcknowledgmentReason {
		return Acknowledgment{}, false
	}
	s.ID = acknowledgmentID(s.Kind, s.HostID, s.Source, s.Until, s.Reason)
	return s, true
}

// pruneExpiredAcknowledgments drops the acknowledgments no longer active at at.
func pruneExpiredAcknowledgments(acknowledgments []Acknowledgment, at time.Time) []Acknowledgment {
	active := make([]Acknowledgment, 0, len(acknowledgments))
	for _, acknowledgment := range acknowledgments {
		if acknowledgment.Active(at) {
			active = append(active, acknowledgment)
		}
	}
	return active
}

// sortAcknowledgments orders by Until ascending, then ID.
func sortAcknowledgments(acknowledgments []Acknowledgment) {
	sort.Slice(acknowledgments, func(i, j int) bool {
		if !acknowledgments[i].Until.Equal(acknowledgments[j].Until) {
			return acknowledgments[i].Until.Before(acknowledgments[j].Until)
		}
		return acknowledgments[i].ID < acknowledgments[j].ID
	})
}

// activeAcknowledgments returns the unexpired acknowledgments for evaluation.
// It never fails: a load error is logged once per reason and behaves as none.
func (a *API) activeAcknowledgments(at time.Time) []Acknowledgment {
	acknowledgments, err := a.loadAcknowledgments()
	if err != nil {
		a.logSettingsFallback("load acknowledgments failed: " + err.Error())
		return nil
	}
	return pruneExpiredAcknowledgments(acknowledgments, at)
}

// acknowledgmentRequest is the POST body. DurationMinutes and until are
// mutually exclusive; neither means AcknowledgmentDefaultDuration. Unknown
// fields are ignored.
type acknowledgmentRequest struct {
	Kind            string `json:"kind"`
	HostID          string `json:"hostId"`
	Source          string `json:"source"`
	DurationMinutes *int   `json:"durationMinutes"`
	Until           string `json:"until"`
	Reason          string `json:"reason"`
}

// acknowledgment turns the request into a validated Acknowledgment at now.
func (r acknowledgmentRequest) acknowledgment(now time.Time) (Acknowledgment, error) {
	hostID := strings.TrimSpace(r.HostID)
	if hostID == "" {
		return Acknowledgment{}, fmt.Errorf("hostId: required")
	}
	until, err := r.resolveUntil(now)
	if err != nil {
		return Acknowledgment{}, err
	}
	acknowledgment := Acknowledgment{
		Kind:    strings.TrimSpace(r.Kind),
		HostID:  hostID,
		Source:  strings.TrimSpace(r.Source),
		Until:   until.UTC(),
		Created: now.UTC(),
		Reason:  strings.TrimSpace(r.Reason),
	}
	acknowledgment.ID = acknowledgmentID(acknowledgment.Kind, acknowledgment.HostID, acknowledgment.Source, acknowledgment.Until, acknowledgment.Reason)
	if err := acknowledgment.Validate(now); err != nil {
		return Acknowledgment{}, err
	}
	return acknowledgment, nil
}

// resolveUntil resolves the requested end: an explicit RFC3339 timestamp, a
// minute duration, or the default.
func (r acknowledgmentRequest) resolveUntil(now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(r.Until)
	switch {
	case r.DurationMinutes != nil && raw != "":
		return time.Time{}, fmt.Errorf("durationMinutes and until are mutually exclusive")
	case r.DurationMinutes != nil:
		minutes := *r.DurationMinutes
		if minutes < 1 {
			return time.Time{}, fmt.Errorf("durationMinutes: must be at least 1")
		}
		if time.Duration(minutes)*time.Minute > AcknowledgmentMaxDuration {
			return time.Time{}, fmt.Errorf("durationMinutes: must be at most %d", int(AcknowledgmentMaxDuration/time.Minute))
		}
		return now.Add(time.Duration(minutes) * time.Minute), nil
	case raw != "":
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("until: must be an RFC3339 timestamp")
		}
		return parsed, nil
	default:
		return now.Add(AcknowledgmentDefaultDuration), nil
	}
}

// acknowledgmentsResponse is the GET payload; Acknowledgments is always a list.
type acknowledgmentsResponse struct {
	Success         bool             `json:"success"`
	Acknowledgments []Acknowledgment `json:"acknowledgments"`
	Count           int              `json:"count"`
}

// acknowledgmentResponse is the POST payload.
type acknowledgmentResponse struct {
	Success        bool           `json:"success"`
	Acknowledgment Acknowledgment `json:"acknowledgment"`
}

// handleAcknowledgments serves the persisted per-alert acknowledgments.
func (a *API) handleAcknowledgments(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.getAcknowledgments(w, r)
	case http.MethodPost:
		a.postAcknowledgment(w, r)
	case http.MethodDelete:
		a.deleteAcknowledgment(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
	}
}

// getAcknowledgments lists the active acknowledgments, pruning expired ones
// from the store.
func (a *API) getAcknowledgments(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusOK, acknowledgmentsResponse{Success: true, Acknowledgments: []Acknowledgment{}})
		return
	}

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()

	acknowledgments, err := a.loadAcknowledgments()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpiredAcknowledgments(acknowledgments, a.clock())
	if len(active) != len(acknowledgments) {
		if err := a.saveAcknowledgments(active); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
			return
		}
	}
	sortAcknowledgments(active)
	writeJSON(w, http.StatusOK, acknowledgmentsResponse{Success: true, Acknowledgments: active, Count: len(active)})
}

// postAcknowledgment validates and stores one acknowledgment. An identical one
// already stored is returned as is, so retries do not duplicate it.
func (a *API) postAcknowledgment(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var request acknowledgmentRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	now := a.clock()
	acknowledgment, err := request.acknowledgment(now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()

	stored, err := a.loadAcknowledgments()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpiredAcknowledgments(stored, now)
	for _, existing := range active {
		if existing.ID == acknowledgment.ID {
			writeJSON(w, http.StatusOK, acknowledgmentResponse{Success: true, Acknowledgment: existing})
			return
		}
	}
	if len(active) >= MaxAcknowledgments {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("acknowledgments: at most %d active acknowledgments are allowed", MaxAcknowledgments),
		})
		return
	}
	active = append(active, acknowledgment)
	if err := a.saveAcknowledgments(active); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, acknowledgmentResponse{Success: true, Acknowledgment: acknowledgment})
}

// deleteAcknowledgment removes one active acknowledgment by id.
func (a *API) deleteAcknowledgment(w http.ResponseWriter, r *http.Request) {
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

	stored, err := a.loadAcknowledgments()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpiredAcknowledgments(stored, a.clock())
	kept := make([]Acknowledgment, 0, len(active))
	found := false
	for _, acknowledgment := range active {
		if acknowledgment.ID == id {
			found = true
			continue
		}
		kept = append(kept, acknowledgment)
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "acknowledgment not found"})
		return
	}
	if err := a.saveAcknowledgments(kept); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}
