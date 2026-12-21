// Package sensorsapi exposes the read-only cross-host hardware sensor
// overview over HTTP.
//
// It aggregates only state already cached in the host cache: every host's
// "sensors" section written by the read-only system/sensors plugin. It never
// probes a host, opens SSH or runs a command, and it never writes to the cache.
// A host without a cached section is skipped silently, a malformed section
// becomes a per-host warning, and unknown fields are ignored.
package sensorsapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"air-traffic-control/backend/pkg/hostcache"
)

// Cache is the subset of the host cache this API reads. *hostcache.Store
// implements it; tests can substitute a fake.
type Cache interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}

// Section is the host-cache section the system/sensors collector stores its
// State under (it matches the plugin's CollectionSchema RootKey).
const Section = "sensors"

// Summary aggregates every sensor of one host, counted before the plugin's
// 512-row cap.
type Summary struct {
	Chips          int     `json:"chips"`
	Sensors        int     `json:"sensors"`
	Temperatures   int     `json:"temperatures"`
	Fans           int     `json:"fans"`
	Voltages       int     `json:"voltages"`
	Powers         int     `json:"powers"`
	Currents       int     `json:"currents"`
	Critical       int     `json:"critical"`
	Warning        int     `json:"warning"`
	MaxTemperature float64 `json:"maxTemperature"`
	HottestSensor  string  `json:"hottestSensor,omitempty"`
	Truncated      bool    `json:"truncated"`
}

// HostOverview is one host's cached sensor inventory summary.
type HostOverview struct {
	Host     string   `json:"host"`
	Summary  Summary  `json:"summary"`
	Warnings []string `json:"warnings,omitempty"`
}

// Totals aggregates every row of the overview. The per-kind and severity
// counts sum each row's Summary, which covers every sensor before the
// plugin's row cap.
type Totals struct {
	Hosts          int     `json:"hosts"`
	WithAlerts     int     `json:"withAlerts"`
	Sensors        int     `json:"sensors"`
	Temperatures   int     `json:"temperatures"`
	Fans           int     `json:"fans"`
	Voltages       int     `json:"voltages"`
	Powers         int     `json:"powers"`
	Currents       int     `json:"currents"`
	Critical       int     `json:"critical"`
	Warning        int     `json:"warning"`
	MaxTemperature float64 `json:"maxTemperature"`
	HottestHost    string  `json:"hottestHost,omitempty"`
	HottestSensor  string  `json:"hottestSensor,omitempty"`
}

// Overview is one aggregated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null.
type Overview struct {
	Hosts    []HostOverview `json:"hosts"` // always [], never null
	Totals   Totals         `json:"totals"`
	Warnings []string       `json:"warnings"` // always [], never null
}

// Options configures the sensors API.
type Options struct {
	Cache Cache
}

// API serves the read-only sensor overview.
type API struct {
	cache Cache
}

// NewAPI builds the sensors API. A nil cache yields a nil API so callers can
// wire it defensively; Register on a nil API is a no-op.
func NewAPI(opts Options) *API {
	if opts.Cache == nil {
		return nil
	}
	return &API{cache: opts.Cache}
}

// Register mounts the sensors overview route on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil {
		return
	}
	mux.HandleFunc("/api/sensors", a.handleOverview)
}

// Snapshot aggregates the cached sensor inventory of every host into one
// Overview. A host without a cached section is skipped and a malformed cached
// entry becomes a per-host warning instead of failing the overview.
func (a *API) Snapshot() (Overview, error) {
	if a == nil || a.cache == nil {
		return Overview{}, fmt.Errorf("sensorsapi: cache is required")
	}

	hosts, err := a.cache.GetAllHosts()
	if err != nil {
		return Overview{}, fmt.Errorf("read hosts: %w", err)
	}

	// Sort a copy so rows come out by display name, then host id, without
	// mutating the caller's slice.
	ordered := make([]hostcache.NodeRecord, len(hosts))
	copy(ordered, hosts)
	sort.SliceStable(ordered, func(i, j int) bool {
		left, right := hostName(ordered[i]), hostName(ordered[j])
		if left != right {
			return left < right
		}
		return ordered[i].ID < ordered[j].ID
	})

	rows := make([]HostOverview, 0, len(ordered))
	for _, h := range ordered {
		entry, ok, err := a.cache.GetHostSection(h.ID, Section)
		if err != nil {
			return Overview{}, fmt.Errorf("read sensors section for %s: %w", h.ID, err)
		}
		if !ok || len(entry.DataJSON) == 0 {
			continue
		}

		row := HostOverview{Host: hostName(h)}
		var state *cachedState
		if err := json.Unmarshal(entry.DataJSON, &state); err != nil || state == nil {
			row.Warnings = []string{"malformed cached sensors entry"}
			rows = append(rows, row)
			continue
		}

		row.Summary = state.Summary
		row.Warnings = state.Warnings
		rows = append(rows, row)
	}

	totals := Totals{Hosts: len(rows)}
	hottest := -1
	for i, row := range rows {
		s := row.Summary
		totals.Sensors += s.Sensors
		totals.Temperatures += s.Temperatures
		totals.Fans += s.Fans
		totals.Voltages += s.Voltages
		totals.Powers += s.Powers
		totals.Currents += s.Currents
		totals.Critical += s.Critical
		totals.Warning += s.Warning
		if s.Critical+s.Warning > 0 {
			totals.WithAlerts++
		}
		// Only a row that measured a temperature can be the hottest, and a tie
		// keeps the first row in sorted order for a deterministic result.
		if s.Temperatures > 0 && (hottest < 0 || s.MaxTemperature > rows[hottest].Summary.MaxTemperature) {
			hottest = i
		}
	}
	if hottest >= 0 {
		totals.MaxTemperature = rows[hottest].Summary.MaxTemperature
		totals.HottestHost = rows[hottest].Host
		totals.HottestSensor = rows[hottest].Summary.HottestSensor
	}

	return Overview{Hosts: rows, Totals: totals, Warnings: []string{}}, nil
}

func (a *API) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	overview, err := a.Snapshot()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"hosts":    overview.Hosts,
		"totals":   overview.Totals,
		"warnings": overview.Warnings,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// hostName is the display name used for a host in the overview, falling back
// from the human name to the short name and finally the id.
func hostName(h hostcache.NodeRecord) string {
	for _, candidate := range []string{h.Name, h.ShortName, h.ID} {
		if candidate != "" {
			return candidate
		}
	}
	return "unknown"
}

// cachedState is the minimal subset of the plugin's State this API serves.
// Unknown fields (source, chips, ...) are ignored.
type cachedState struct {
	Summary  Summary  `json:"summary"`
	Warnings []string `json:"warnings"`
}
