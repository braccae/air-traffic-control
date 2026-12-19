// Package ingressapi exposes the read-only certificate and ingress overview
// over HTTP.
//
// It reads only state already cached in the host cache (the "ingress" section
// written by the network/ingress collector), never probes a host, opens SSH or
// runs a command, and never writes to the cache.
package ingressapi

import (
	"encoding/json"
	"fmt"
	"net/http"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/ingress"
)

// Cache is the subset of the host cache this API reads. *hostcache.Store
// implements it; tests can substitute a fake.
type Cache interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}

// Section is the host-cache section the ingress collector stores its Snapshot
// under (it matches the plugin's CollectionSchema RootKey).
const Section = "ingress"

// Options configures the ingress API.
type Options struct {
	Cache Cache
}

// API serves the read-only certificate and ingress overview.
type API struct {
	cache Cache
}

// NewAPI builds the ingress API. A nil cache yields a nil API so callers can
// wire it defensively; Register on a nil API is a no-op.
func NewAPI(opts Options) *API {
	if opts.Cache == nil {
		return nil
	}
	return &API{cache: opts.Cache}
}

// Register mounts the ingress overview route on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil {
		return
	}
	mux.HandleFunc("/api/ingress", a.handleOverview)
}

// Snapshot aggregates the cached ingress state of every host into one
// Overview. A malformed cached entry becomes a warning instead of failing the
// overview, and certificates reported by several hosts are deduplicated by
// fingerprint with every host kept.
func (a *API) Snapshot() (ingress.Overview, error) {
	if a == nil || a.cache == nil {
		return ingress.Overview{}, fmt.Errorf("ingressapi: cache is required")
	}

	hosts, err := a.cache.GetAllHosts()
	if err != nil {
		return ingress.Overview{}, fmt.Errorf("read hosts: %w", err)
	}

	perHost := make([]ingress.HostOverview, 0, len(hosts))
	for _, h := range hosts {
		entry, ok, err := a.cache.GetHostSection(h.ID, Section)
		if err != nil {
			return ingress.Overview{}, fmt.Errorf("read ingress section for %s: %w", h.ID, err)
		}
		if !ok || len(entry.DataJSON) == 0 {
			continue
		}

		name := hostName(h)
		var snapshot ingress.Snapshot
		if err := json.Unmarshal(entry.DataJSON, &snapshot); err != nil {
			perHost = append(perHost, ingress.HostOverview{
				Host:     name,
				Warnings: []string{"malformed cached ingress entry"},
			})
			continue
		}

		for i := range snapshot.Routes {
			snapshot.Routes[i].Node = name
		}
		perHost = append(perHost, ingress.HostOverview{
			Host:         name,
			Certificates: snapshot.Certificates,
			Routes:       snapshot.Routes,
			Warnings:     snapshot.Warnings,
		})
	}

	return ingress.Aggregate(perHost), nil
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
		"success":      true,
		"hosts":        overview.Hosts,
		"certificates": overview.Certificates,
		"routes":       overview.Routes,
		"warnings":     overview.Warnings,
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
