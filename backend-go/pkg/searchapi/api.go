// Package searchapi exposes the read-only global search over the host cache.
//
// It answers over state the daemon already cached: the hosts table, the cached
// container lists and the cached "vms" and "interfaces" sections. It never
// probes a host, opens SSH, runs a command or writes to the cache. Cached blobs
// are opaque JSON, so a malformed entry or section is skipped: it never fails
// the request.
package searchapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/hostcache"
)

const (
	// DefaultLimit is the result count when limit is absent.
	DefaultLimit = 50
	// MaxLimit caps the result count.
	MaxLimit = 200
)

// Store is the subset of the host cache this API reads. *hostcache.Store
// implements it; tests can substitute a fake.
type Store interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostContainers(hostID string) (hostcache.ContainersEntry, bool, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}

// Options configures the search API.
type Options struct {
	Store Store
}

// API serves the read-only global search.
type API struct {
	store Store
}

// NewAPI builds the search API.
func NewAPI(opts Options) *API {
	return &API{store: opts.Store}
}

// Register mounts the search route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/search", a.handleSearch)
}

// Result is one search hit across a host's cached data.
type Result struct {
	Kind     string `json:"kind"`
	HostID   string `json:"hostId"`
	HostName string `json:"hostName"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
}

// Response is the GET /api/search payload. Results is always [] and Count is
// its length after the limit; Total counts every match before it.
type Response struct {
	Success bool     `json:"success"`
	Query   string   `json:"query"`
	Total   int      `json:"total"`
	Count   int      `json:"count"`
	Results []Result `json:"results"`
}

// kindRank fixes the result order: host, container, vm, ip.
var kindRank = map[string]int{"host": 0, "container": 1, "vm": 2, "ip": 3}

// handleSearch serves GET /api/search?q=<query>&limit=<n>.
func (a *API) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	limit, err := requestLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid limit"})
		return
	}

	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		// The modal probes on open: an empty query is a valid, empty answer.
		writeJSON(w, http.StatusOK, Response{Success: true, Query: "", Results: []Result{}})
		return
	}
	if a.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "search failed"})
		return
	}

	hosts, err := a.store.GetAllHosts()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "search failed"})
		return
	}

	needle := strings.ToLower(query)
	results := make([]Result, 0)
	for _, host := range hosts {
		results = append(results, a.searchHost(host, needle)...)
	}

	sort.SliceStable(results, func(i, j int) bool {
		if kindRank[results[i].Kind] != kindRank[results[j].Kind] {
			return kindRank[results[i].Kind] < kindRank[results[j].Kind]
		}
		if results[i].HostName != results[j].HostName {
			return results[i].HostName < results[j].HostName
		}
		return results[i].Title < results[j].Title
	})

	total := len(results)
	if len(results) > limit {
		results = results[:limit]
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Query:   query,
		Total:   total,
		Count:   len(results),
		Results: results,
	})
}

// requestLimit parses the optional limit: absent is DefaultLimit, above
// MaxLimit is clamped, and a non-integer or below-one value is rejected.
func requestLimit(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultLimit, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, fmt.Errorf("invalid limit %q", raw)
	}
	if value > MaxLimit {
		return MaxLimit, nil
	}
	return value, nil
}

// hostMeta is the subset of node_json the host search matches on. Decoding is
// tolerant: a missing or malformed blob simply yields empty fields.
type hostMeta struct {
	OSDescription string
	CPU           string
}

func decodeHostMeta(raw json.RawMessage) hostMeta {
	if len(raw) == 0 {
		return hostMeta{}
	}
	var decoded struct {
		OSDescription string `json:"osDescription"`
		Specs         struct {
			CPU string `json:"cpu"`
		} `json:"specs"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return hostMeta{}
	}
	return hostMeta{OSDescription: decoded.OSDescription, CPU: decoded.Specs.CPU}
}

// searchHost matches one host and its cached containers, VMs and interfaces. A
// per-host read error skips only that source: the cache is best effort.
func (a *API) searchHost(host hostcache.NodeRecord, needle string) []Result {
	meta := decodeHostMeta(host.NodeJSON)
	out := make([]Result, 0)

	fields := []string{
		host.Name, host.ShortName, host.Group, host.Folder, host.IP,
		host.TailscaleIP, host.Status, meta.OSDescription, meta.CPU,
	}
	if matchesAny(fields, needle) {
		out = append(out, Result{
			Kind:     "host",
			HostID:   host.ID,
			HostName: host.Name,
			Title:    host.Name,
			Subtitle: joinParts(host.IP, meta.OSDescription),
		})
	}

	if entry, ok, err := a.store.GetHostContainers(host.ID); err == nil && ok {
		out = append(out, searchContainers(host, entry, needle)...)
	}
	if entry, ok, err := a.store.GetHostSection(host.ID, "vms"); err == nil && ok {
		out = append(out, searchVMs(host, entry.DataJSON, needle)...)
	}
	if entry, ok, err := a.store.GetHostSection(host.ID, "interfaces"); err == nil && ok {
		out = append(out, searchInterfaces(host, entry.DataJSON, needle)...)
	}

	return out
}

// containerFields is the subset of a cached container entry that is searched.
type containerFields struct {
	Name   string `json:"name"`
	Image  string `json:"image"`
	Status string `json:"status"`
}

// containerResult turns one decoded container into a hit, if it matches.
func containerResult(host hostcache.NodeRecord, c containerFields, needle string) (Result, bool) {
	if !matchesAny([]string{c.Name, c.Image}, needle) {
		return Result{}, false
	}
	return Result{
		Kind:     "container",
		HostID:   host.ID,
		HostName: host.Name,
		Title:    c.Name,
		Subtitle: joinParts(c.Image, c.Status),
	}, true
}

// searchContainers matches root containers, containers nested inside root pods
// and docker containers. Malformed blobs and entries are skipped.
func searchContainers(host hostcache.NodeRecord, entry hostcache.ContainersEntry, needle string) []Result {
	out := make([]Result, 0)

	collect := func(raw json.RawMessage) {
		for _, item := range decodeList(raw) {
			var c containerFields
			if json.Unmarshal(item, &c) != nil {
				continue
			}
			if result, ok := containerResult(host, c, needle); ok {
				out = append(out, result)
			}
		}
	}
	collect(entry.RootContainersJSON)
	collect(entry.DockerContainersJSON)

	for _, item := range decodeList(entry.RootPodsJSON) {
		var pod struct {
			Containers []json.RawMessage `json:"containers"`
		}
		if json.Unmarshal(item, &pod) != nil {
			continue
		}
		for _, nested := range pod.Containers {
			var c containerFields
			if json.Unmarshal(nested, &c) != nil {
				continue
			}
			if result, ok := containerResult(host, c, needle); ok {
				out = append(out, result)
			}
		}
	}

	return out
}

// searchVMs matches the cached "vms" section on each VM's name and subtext.
func searchVMs(host hostcache.NodeRecord, raw json.RawMessage, needle string) []Result {
	var section struct {
		VMs []json.RawMessage `json:"vms"`
	}
	if json.Unmarshal(raw, &section) != nil {
		return nil
	}

	out := make([]Result, 0)
	for _, item := range section.VMs {
		var vm struct {
			Name    string `json:"name"`
			Subtext string `json:"subtext"`
			Status  string `json:"status"`
			Type    string `json:"type"`
		}
		if json.Unmarshal(item, &vm) != nil {
			continue
		}
		if !matchesAny([]string{vm.Name, vm.Subtext}, needle) {
			continue
		}
		out = append(out, Result{
			Kind:     "vm",
			HostID:   host.ID,
			HostName: host.Name,
			Title:    vm.Name,
			Subtitle: joinParts(vm.Status, vm.Type),
		})
	}
	return out
}

// searchInterfaces matches the cached "interfaces" section on each interface's
// IP and name.
func searchInterfaces(host hostcache.NodeRecord, raw json.RawMessage, needle string) []Result {
	var section struct {
		Interfaces []json.RawMessage `json:"interfaces"`
	}
	if json.Unmarshal(raw, &section) != nil {
		return nil
	}

	out := make([]Result, 0)
	for _, item := range section.Interfaces {
		var iface struct {
			Name string `json:"name"`
			IP   string `json:"ip"`
		}
		if json.Unmarshal(item, &iface) != nil {
			continue
		}
		if !matchesAny([]string{iface.IP, iface.Name}, needle) {
			continue
		}
		title := iface.IP
		if title == "" {
			title = iface.Name
		}
		out = append(out, Result{
			Kind:     "ip",
			HostID:   host.ID,
			HostName: host.Name,
			Title:    title,
			Subtitle: iface.Name,
		})
	}
	return out
}

// decodeList splits a cached blob into its array elements. An empty or
// non-array blob yields nothing instead of an error.
func decodeList(raw json.RawMessage) []json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	return items
}

// matchesAny reports whether any field contains needle (already lowercased),
// case-insensitively.
func matchesAny(fields []string, needle string) bool {
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), needle) {
			return true
		}
	}
	return false
}

// joinParts joins the non-empty parts with " · ".
func joinParts(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, " · ")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
