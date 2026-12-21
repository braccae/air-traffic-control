// Package listenersapi exposes the read-only cross-host listening-socket
// overview over HTTP.
//
// It aggregates only state already cached in the host cache: every host's
// "listeners" section written by the read-only network/listeners plugin. It
// never probes a host, opens SSH or runs a command, and it never writes to the
// cache. A host without a cached section is skipped silently, a malformed
// section becomes a per-host warning, and unknown fields are ignored.
package listenersapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"air-traffic-control/backend/pkg/hostcache"
)

// Cache is the subset of the host cache this API reads. *hostcache.Store
// implements it; tests can substitute a fake.
type Cache interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}

// Section is the host-cache section the network/listeners collector stores its
// State under (it matches the plugin's CollectionSchema RootKey).
const Section = "listeners"

// Listener is one listening socket reported by a host.
type Listener struct {
	Protocol string `json:"protocol"`
	State    string `json:"state"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	Process  string `json:"process,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Exposed  bool   `json:"exposed"`
}

// Summary is the plugin's per-host count of the kept listener rows, before its
// list cap.
type Summary struct {
	Total    int `json:"total"`
	TCP      int `json:"tcp"`
	UDP      int `json:"udp"`
	Exposed  int `json:"exposed"`
	Loopback int `json:"loopback"`
}

// HostOverview is one host's cached listening-socket inventory.
type HostOverview struct {
	Host      string     `json:"host"`
	Source    string     `json:"source,omitempty"`
	Summary   Summary    `json:"summary"`
	Listeners []Listener `json:"listeners"` // always [], never null
	Warnings  []string   `json:"warnings,omitempty"`
}

// Totals aggregates every row of the overview. The listener counts are derived
// from the served rows, so they always agree with the payload.
type Totals struct {
	Hosts     int `json:"hosts"`
	Listeners int `json:"listeners"`
	TCP       int `json:"tcp"`
	UDP       int `json:"udp"`
	Exposed   int `json:"exposed"`
}

// Overview is one aggregated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null.
type Overview struct {
	Hosts    []HostOverview `json:"hosts"` // always [], never null
	Totals   Totals         `json:"totals"`
	Warnings []string       `json:"warnings"` // always [], never null
}

// Options configures the listeners API.
type Options struct {
	Cache Cache
}

// API serves the read-only listening-socket overview.
type API struct {
	cache Cache
}

// NewAPI builds the listeners API. A nil cache yields a nil API so callers can
// wire it defensively; Register on a nil API is a no-op.
func NewAPI(opts Options) *API {
	if opts.Cache == nil {
		return nil
	}
	return &API{cache: opts.Cache}
}

// Register mounts the listeners overview route on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil {
		return
	}
	mux.HandleFunc("/api/listeners", a.handleOverview)
}

// Snapshot aggregates the cached listening sockets of every host into one
// Overview. A host without a cached section is skipped and a malformed cached
// entry becomes a per-host warning instead of failing the overview.
func (a *API) Snapshot() (Overview, error) {
	if a == nil || a.cache == nil {
		return Overview{}, fmt.Errorf("listenersapi: cache is required")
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
			return Overview{}, fmt.Errorf("read listeners section for %s: %w", h.ID, err)
		}
		if !ok || len(entry.DataJSON) == 0 {
			continue
		}

		row := HostOverview{Host: hostName(h), Listeners: []Listener{}}
		var state *cachedState
		if err := json.Unmarshal(entry.DataJSON, &state); err != nil || state == nil {
			row.Warnings = []string{"malformed cached listeners entry"}
			rows = append(rows, row)
			continue
		}

		row.Source = state.Source
		row.Summary = state.Summary
		row.Listeners = state.Listeners
		if row.Listeners == nil {
			row.Listeners = []Listener{}
		}
		row.Warnings = state.Warnings
		rows = append(rows, row)
	}

	// Count from the served rows, never the cached summary, so the totals
	// always agree with the payload. A truncated host keeps the plugin's
	// truncation warning on its row, so the overview never claims completeness.
	totals := Totals{Hosts: len(rows)}
	for _, row := range rows {
		for _, listener := range row.Listeners {
			totals.Listeners++
			switch {
			case strings.HasPrefix(listener.Protocol, "tcp"):
				totals.TCP++
			case strings.HasPrefix(listener.Protocol, "udp"):
				totals.UDP++
			}
			if listener.Exposed {
				totals.Exposed++
			}
		}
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
// Unknown fields (summary internals, ...) are ignored.
type cachedState struct {
	Source    string     `json:"source"`
	Listeners []Listener `json:"listeners"`
	Summary   Summary    `json:"summary"`
	Warnings  []string   `json:"warnings"`
}
