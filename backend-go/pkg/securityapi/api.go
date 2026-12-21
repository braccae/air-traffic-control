// Package securityapi exposes the read-only cross-host security posture
// overview over HTTP.
//
// It aggregates only state already cached in the host cache: every host's
// "security" section written by the read-only system/security plugin. It never
// probes a host, opens SSH or runs a command, and it never writes to the cache.
// A host without a cached section is skipped silently, a malformed section
// becomes a per-host warning, and unknown fields are ignored.
package securityapi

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

// Section is the host-cache section the system/security collector stores its
// State under (it matches the plugin's CollectionSchema RootKey).
const Section = "security"

// Summary aggregates every finding and check evaluated by one host, before any
// list cap.
type Summary struct {
	Findings int `json:"findings"`
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
	Checks   int `json:"checks"`
}

// Finding is one security observation reported by a host.
type Finding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	Source   string `json:"source,omitempty"`
}

// MACState is the mandatory access control state of one host.
type MACState struct {
	AppArmor      string `json:"appArmor"`
	SELinux       string `json:"selinux"`
	SELinuxPolicy string `json:"selinuxPolicy,omitempty"`
}

// HostOverview is one host's cached security posture.
type HostOverview struct {
	Host        string    `json:"host"`
	Summary     Summary   `json:"summary"`
	Findings    []Finding `json:"findings"` // always [], never null
	MAC         MACState  `json:"mac"`
	Truncated   bool      `json:"truncated"`
	CollectedAt string    `json:"collectedAt,omitempty"`
	Warnings    []string  `json:"warnings,omitempty"`
}

// Totals aggregates every row of the overview. The severity counts sum each
// row's Summary, which covers every finding before the plugin's list caps.
type Totals struct {
	Hosts        int `json:"hosts"`
	WithFindings int `json:"withFindings"`
	Findings     int `json:"findings"`
	Critical     int `json:"critical"`
	Warning      int `json:"warning"`
	Info         int `json:"info"`
}

// Overview is one aggregated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null.
type Overview struct {
	Hosts    []HostOverview `json:"hosts"` // always [], never null
	Totals   Totals         `json:"totals"`
	Warnings []string       `json:"warnings"` // always [], never null
}

// Options configures the security API.
type Options struct {
	Cache Cache
}

// API serves the read-only security posture overview.
type API struct {
	cache Cache
}

// NewAPI builds the security API. A nil cache yields a nil API so callers can
// wire it defensively; Register on a nil API is a no-op.
func NewAPI(opts Options) *API {
	if opts.Cache == nil {
		return nil
	}
	return &API{cache: opts.Cache}
}

// Register mounts the security overview route on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil {
		return
	}
	mux.HandleFunc("/api/security", a.handleOverview)
}

// Snapshot aggregates the cached security posture of every host into one
// Overview. A host without a cached section is skipped and a malformed cached
// entry becomes a per-host warning instead of failing the overview.
func (a *API) Snapshot() (Overview, error) {
	if a == nil || a.cache == nil {
		return Overview{}, fmt.Errorf("securityapi: cache is required")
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
			return Overview{}, fmt.Errorf("read security section for %s: %w", h.ID, err)
		}
		if !ok || len(entry.DataJSON) == 0 {
			continue
		}

		row := HostOverview{Host: hostName(h)}
		var state *cachedState
		if err := json.Unmarshal(entry.DataJSON, &state); err != nil || state == nil {
			row.Warnings = []string{"malformed cached security entry"}
			rows = append(rows, row)
			continue
		}

		row.Summary = state.Summary
		row.Findings = state.Findings
		if row.Findings == nil {
			row.Findings = []Finding{}
		}
		row.MAC = state.MAC
		row.Truncated = state.Truncated
		row.CollectedAt = state.CollectedAt
		row.Warnings = state.Warnings
		rows = append(rows, row)
	}

	totals := Totals{Hosts: len(rows)}
	for _, row := range rows {
		totals.Findings += row.Summary.Findings
		totals.Critical += row.Summary.Critical
		totals.Warning += row.Summary.Warning
		totals.Info += row.Summary.Info
		if row.Summary.Critical+row.Summary.Warning > 0 {
			totals.WithFindings++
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
// Unknown fields (ssh directives, sysctls, files, readOnly, ...) are ignored.
type cachedState struct {
	Summary     Summary   `json:"summary"`
	Findings    []Finding `json:"findings"`
	MAC         MACState  `json:"mac"`
	Truncated   bool      `json:"truncated"`
	Warnings    []string  `json:"warnings"`
	CollectedAt string    `json:"collectedAt"`
}
