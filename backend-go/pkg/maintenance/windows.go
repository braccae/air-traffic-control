// Package maintenance persists planned maintenance windows per host and exposes
// them over HTTP. A host inside a window is drained and skipped by later increments.
package maintenance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Window is one planned maintenance period for one host.
type Window struct {
	ID       string    `json:"id"`
	HostID   string    `json:"hostId"`
	StartsAt time.Time `json:"startsAt"`
	EndsAt   time.Time `json:"endsAt"`
	Reason   string    `json:"reason,omitempty"`
	Created  time.Time `json:"created"`
}

// Limits, shared by the POST validation and the stored decode.
const (
	DefaultDuration = time.Hour
	MinDuration     = time.Minute
	MaxDuration     = 30 * 24 * time.Hour
	MaxWindows      = 100
	MaxReason       = 200

	maintenanceSettingsPage = "maintenance" // SettingsStore page
	windowsSettingsKey      = "windows"
	maxBodyBytes            = 4 << 10 // POST body cap
)

// Active reports whether hostID is inside a maintenance window at at.
func Active(windows []Window, hostID string, at time.Time) bool {
	for _, window := range windows {
		if window.HostID == hostID && !window.StartsAt.After(at) && window.EndsAt.After(at) {
			return true
		}
	}
	return false
}

// ActiveHosts returns the distinct host IDs with an active window at at, sorted.
func ActiveHosts(windows []Window, at time.Time) []string {
	hosts := []string{}
	seen := make(map[string]struct{}, len(windows))
	for _, window := range windows {
		if _, ok := seen[window.HostID]; ok {
			continue
		}
		if Active(windows, window.HostID, at) {
			seen[window.HostID] = struct{}{}
			hosts = append(hosts, window.HostID)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// windowID is sha256(hostId|endsAt RFC3339Nano|reason) truncated to 12 hex chars.
func windowID(hostID string, endsAt time.Time, reason string) string {
	sum := sha256.Sum256([]byte(hostID + "|" + endsAt.UTC().Format(time.RFC3339Nano) + "|" + reason))
	return hex.EncodeToString(sum[:])[:12]
}

// windowRequest is the POST body; unknown fields are ignored.
type windowRequest struct {
	HostID          string `json:"hostId"`
	Reason          string `json:"reason"`
	DurationMinutes *int   `json:"durationMinutes"`
	StartsAt        string `json:"startsAt"`
	EndsAt          string `json:"endsAt"`
}

// window turns the request into a validated Window at now.
func (r windowRequest) window(now time.Time) (Window, error) {
	hostID := strings.TrimSpace(r.HostID)
	if hostID == "" {
		return Window{}, fmt.Errorf("hostId: must not be blank")
	}
	reason := strings.TrimSpace(r.Reason)
	if len([]rune(reason)) > MaxReason {
		return Window{}, fmt.Errorf("reason: must be at most %d characters", MaxReason)
	}
	startsAt := now
	if raw := strings.TrimSpace(r.StartsAt); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return Window{}, fmt.Errorf("startsAt: must be an RFC3339 timestamp")
		}
		startsAt = parsed
	}
	endsAt, err := r.resolveEnd(now, startsAt)
	if err != nil {
		return Window{}, err
	}
	if !startsAt.Before(endsAt) {
		return Window{}, fmt.Errorf("startsAt: must be before endsAt")
	}
	return Window{ID: windowID(hostID, endsAt, reason), HostID: hostID, StartsAt: startsAt.UTC(),
		EndsAt: endsAt.UTC(), Reason: reason, Created: now.UTC()}, nil
}

// resolveEnd resolves an explicit end, a duration from startsAt, or the default.
func (r windowRequest) resolveEnd(now, startsAt time.Time) (time.Time, error) {
	raw := strings.TrimSpace(r.EndsAt)
	switch {
	case r.DurationMinutes != nil && raw != "":
		return time.Time{}, fmt.Errorf("durationMinutes and endsAt are mutually exclusive")
	case r.DurationMinutes != nil:
		minutes := *r.DurationMinutes
		if minutes < 1 {
			return time.Time{}, fmt.Errorf("durationMinutes: must be at least %d", int(MinDuration/time.Minute))
		}
		if time.Duration(minutes)*time.Minute > MaxDuration {
			return time.Time{}, fmt.Errorf("durationMinutes: must be at most %d", int(MaxDuration/time.Minute))
		}
		return startsAt.Add(time.Duration(minutes) * time.Minute), nil
	case raw != "":
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("endsAt: must be an RFC3339 timestamp")
		}
		if !parsed.After(now) {
			return time.Time{}, fmt.Errorf("endsAt: must be in the future")
		}
		if parsed.After(now.Add(MaxDuration)) {
			return time.Time{}, fmt.Errorf("endsAt: must be at most %d days away", int(MaxDuration/(24*time.Hour)))
		}
		return parsed, nil
	default:
		return startsAt.Add(DefaultDuration), nil
	}
}

// decodeWindows reads the stored value; invalid entries are dropped.
func decodeWindows(raw any) []Window {
	windows := []Window{}
	if raw == nil {
		return windows
	}
	var entries []json.RawMessage
	if encoded, err := json.Marshal(raw); err != nil {
		return windows
	} else if err := json.Unmarshal(encoded, &entries); err != nil {
		return windows
	}
	for _, entry := range entries {
		var window Window
		if err := json.Unmarshal(entry, &window); err != nil {
			continue
		}
		if normalized, ok := normalizeWindow(window); ok {
			windows = append(windows, normalized)
		}
	}
	return windows
}

// LoadWindows reads every stored window. Nil settings returns an empty list;
// a malformed stored value decodes to no windows (tolerant, like the API's GET).
func LoadWindows(settings Settings) ([]Window, error) {
	if settings == nil {
		return []Window{}, nil
	}
	values, err := settings.Load(maintenanceSettingsPage)
	if err != nil {
		return nil, err
	}
	return decodeWindows(values[windowsSettingsKey]), nil
}

// normalizeWindow trims and re-derives one stored entry, reporting false for an
// unusable one (blank host, missing or inverted times, oversized reason).
func normalizeWindow(window Window) (Window, bool) {
	window.HostID = strings.TrimSpace(window.HostID)
	window.Reason = strings.TrimSpace(window.Reason)
	if window.HostID == "" || window.StartsAt.IsZero() || window.EndsAt.IsZero() ||
		!window.StartsAt.Before(window.EndsAt) || len([]rune(window.Reason)) > MaxReason {
		return Window{}, false
	}
	window.ID = windowID(window.HostID, window.EndsAt, window.Reason)
	return window, true
}

// pruneExpired drops the windows that have already ended at at.
func pruneExpired(windows []Window, at time.Time) []Window {
	return slices.DeleteFunc(slices.Clone(windows), func(window Window) bool {
		return !window.EndsAt.After(at)
	})
}

// sortWindows orders by EndsAt, then HostID, then ID for deterministic output.
func sortWindows(windows []Window) {
	sort.Slice(windows, func(i, j int) bool {
		if !windows[i].EndsAt.Equal(windows[j].EndsAt) {
			return windows[i].EndsAt.Before(windows[j].EndsAt)
		}
		if windows[i].HostID != windows[j].HostID {
			return windows[i].HostID < windows[j].HostID
		}
		return windows[i].ID < windows[j].ID
	})
}
