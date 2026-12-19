// Package alertsapi evaluates cached host inventory into read-only alerts and
// exposes them over HTTP.
//
// It reads only state the daemon already has: the cached "storage" section
// (written by the read-only storage handler and the storage plugins) and the
// cached "ups" section (written by the system/ups plugin). It never probes a
// host, opens SSH, runs a command or mutates anything. A host without cached
// sections is skipped silently, a malformed section becomes a per-host
// warning, and no alert is ever fabricated.
package alertsapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// requestTimeout bounds one snapshot request. hostcache does not accept a
// context, so the deadline is checked before every store call instead.
const requestTimeout = 5 * time.Second

// evaluatedSections are the cached sections read for every host, in order.
var evaluatedSections = []string{sectionStorage, sectionUPS}

// Totals aggregates one snapshot. Critical and Warning count alerts; Hosts
// counts the distinct hosts with at least one alert.
type Totals struct {
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Hosts    int `json:"hosts"`
}

// Result is one evaluated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null, and every list is sorted for deterministic
// output.
type Result struct {
	Alerts   []Alert  `json:"alerts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
}

// Options configures the alerts API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only alerts endpoint.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the alerts API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty alert list.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("alertsapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the alerts route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/alerts", a.handleAlerts)
}

// Snapshot evaluates every host's cached sections. It is the same code path
// the HTTP handler serves, exported so tests and future consumers can reuse it
// without going through the wire.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	result := Result{Alerts: []Alert{}, Warnings: []string{}}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}

	hostsWithAlerts := make(map[string]struct{})
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		sections := make(map[string]json.RawMessage, len(evaluatedSections))
		for _, section := range evaluatedSections {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			entry, ok, err := a.store.GetHostSection(host.ID, section)
			if err != nil {
				return Result{}, fmt.Errorf("read %s section for %s: %w", section, host.ID, err)
			}
			if ok {
				sections[section] = entry.DataJSON
			}
		}

		alerts, warnings := Evaluate(host, sections)
		hostname := hostDisplayName(host)
		for _, warning := range warnings {
			result.Warnings = append(result.Warnings, hostname+": "+warning)
		}
		for _, alert := range alerts {
			hostsWithAlerts[alert.HostID] = struct{}{}
			if alert.Severity == SeverityCritical {
				result.Totals.Critical++
			} else {
				result.Totals.Warning++
			}
		}
		result.Alerts = append(result.Alerts, alerts...)
	}

	sortAlerts(result.Alerts)
	sort.Strings(result.Warnings)
	result.Totals.Hosts = len(hostsWithAlerts)
	return result, nil
}

// alertsResponse is the wire payload. A struct keeps the key order fixed and
// guarantees the lists encode as [] rather than null.
type alertsResponse struct {
	Success  bool     `json:"success"`
	Alerts   []Alert  `json:"alerts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
}

func (a *API) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	result, err := a.Snapshot(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, alertsResponse{
		Success:  true,
		Alerts:   result.Alerts,
		Totals:   result.Totals,
		Warnings: result.Warnings,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
