// Package logapi exposes the read-only cross-host log search over the cached
// "logs" host sections written by logs/journald. It never probes a host, opens
// SSH or runs a command, and it never fabricates a line.
package logapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

const (
	sectionName = "logs" // host_section_cache section written by logs/journald
	// DefaultLimit is the total cap when limit is absent; MaxLimit is the
	// largest accepted limit; perHostLimit caps one host's matching lines.
	DefaultLimit = 200
	MaxLimit     = 1000
	perHostLimit = 200
	// requestTimeout is checked between store reads: hostcache takes no context.
	requestTimeout = 5 * time.Second
)

// Options configures the log search API; Store is the shared host cache.
type Options struct{ Store *hostcache.Store }

// API serves the read-only cross-host log search.
type API struct{ store *hostcache.Store }

// NewAPI builds the log search API. A nil store is a configuration error so
// the daemon fails loudly at startup instead of serving an empty search.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("logapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the log search route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/logs/search", a.handleSearch)
}

// Query is one parsed search request.
type Query struct {
	Text  string // case-insensitive substring; empty keeps every line
	Host  string // node id or name filter; empty keeps every host
	Limit int    // total line cap across hosts
}

// Host is one host with a cached logs section.
type Host struct {
	HostID     string   `json:"hostId"`
	Hostname   string   `json:"hostname"`
	Datacenter string   `json:"datacenter"`
	Unit       string   `json:"unit"`
	UpdatedAt  int64    `json:"updatedAt"`
	Lines      []string `json:"lines"`
	Matched    int      `json:"matched"`
	Truncated  bool     `json:"truncated"`
	Warnings   []string `json:"warnings"`
}

// Totals aggregates one search: Matched counts lines before the caps, Lines
// counts lines returned, so Truncated is Matched > Lines.
type Totals struct {
	Hosts         int  `json:"hosts"`
	HostsWithLogs int  `json:"hostsWithLogs"`
	Lines         int  `json:"lines"`
	Matched       int  `json:"matched"`
	Truncated     bool `json:"truncated"`
}

// Result is one search response; lists are non-nil so the wire payload is [].
type Result struct {
	Query  string `json:"query"`
	Hosts  []Host `json:"hosts"`
	Totals Totals `json:"totals"`
}

// Snapshot builds one search; the HTTP handler serves the same code path.
func (a *API) Snapshot(ctx context.Context, q Query) (Result, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	result := Result{Query: q.Text, Hosts: []Host{}}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	nodes, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}
	// Deterministic order: hostname, then host id, the same order the budget uses.
	sort.SliceStable(nodes, func(i, j int) bool {
		if hi, hj := hostname(nodes[i]), hostname(nodes[j]); hi != hj {
			return hi < hj
		}
		return nodes[i].ID < nodes[j].ID
	})

	remaining := limit
	for _, node := range nodes {
		if !matchesHost(node, q.Host) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		entry, ok, err := a.store.GetHostSection(node.ID, sectionName)
		if err != nil {
			return Result{}, fmt.Errorf("read logs section for %s: %w", node.ID, err)
		}
		if !ok {
			continue // no cached journal for this host: skip silently
		}

		payload, warnings := decodePayload(entry.DataJSON)
		if len(payload.Lines) > 0 {
			result.Totals.HostsWithLogs++
		}
		matched := filterLines(payload.Lines, q.Text)
		keep := min(len(matched), perHostLimit, remaining)
		host := Host{
			HostID:     node.ID,
			Hostname:   hostname(node),
			Datacenter: datacenter(node.NodeJSON),
			Unit:       payload.Unit,
			UpdatedAt:  entry.UpdatedAt,
			Lines:      append([]string{}, matched[:keep]...),
			Matched:    len(matched),
			Truncated:  keep < len(matched),
			Warnings:   warnings,
		}
		sort.Strings(host.Warnings)
		remaining -= keep
		result.Totals.Hosts++
		result.Totals.Matched += host.Matched
		result.Totals.Lines += len(host.Lines)
		result.Totals.Truncated = result.Totals.Truncated || host.Truncated
		result.Hosts = append(result.Hosts, host)
	}
	return result, nil
}

// parseQuery reads q, host and limit; unknown parameters are ignored.
func parseQuery(r *http.Request) (Query, error) {
	values := r.URL.Query()
	q := Query{Text: values.Get("q"), Host: strings.TrimSpace(values.Get("host")), Limit: DefaultLimit}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxLimit {
			return Query{}, fmt.Errorf("limit must be an integer between 1 and %d", MaxLimit)
		}
		q.Limit = limit
	}
	return q, nil
}

func (a *API) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed"})
		return
	}
	q, err := parseQuery(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	result, err := a.Snapshot(ctx, q)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// matchesHost accepts an exact node id or a case-insensitive exact name/short
// name; an empty filter keeps all.
func matchesHost(node hostcache.NodeRecord, filter string) bool {
	if filter == "" || node.ID == filter {
		return true
	}
	return strings.EqualFold(node.Name, filter) || strings.EqualFold(node.ShortName, filter)
}

// filterLines keeps lines containing text, case-insensitively; empty keeps all.
func filterLines(lines []string, text string) []string {
	out := make([]string, 0, len(lines))
	needle := strings.ToLower(text)
	for _, line := range lines {
		if needle == "" || strings.Contains(strings.ToLower(line), needle) {
			out = append(out, line)
		}
	}
	return out
}

// payload is the decoded subset of one host's cached logs section.
type payload struct {
	Lines []string
	Unit  string
}

// decodePayload tolerantly decodes the plugin payload {"lines":[...],"unit":..}
// or a bare array of lines: non-string entries are dropped, unit defaults to ""
// and anything undecodable yields a warning, never an error.
func decodePayload(raw json.RawMessage) (payload, []string) {
	out := payload{Lines: []string{}}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out, []string{"logs section is empty"}
	}

	var entries []json.RawMessage
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return out, []string{"logs section is not a JSON object or line list"}
		}
		out.Lines = decodeLines(entries)
		return out, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return out, []string{"logs section is not a JSON object or line list"}
	}
	warnings := []string{}
	if linesRaw, ok := obj["lines"]; !ok {
		warnings = append(warnings, "logs section has no lines list")
	} else if err := json.Unmarshal(linesRaw, &entries); err != nil {
		warnings = append(warnings, "logs lines field is not a list")
	} else {
		out.Lines = decodeLines(entries)
	}
	if unitRaw, ok := obj["unit"]; ok {
		if err := json.Unmarshal(unitRaw, &out.Unit); err != nil {
			warnings = append(warnings, "logs unit field is not a string")
		}
	}
	return out, warnings
}

// decodeLines keeps only string entries.
func decodeLines(entries []json.RawMessage) []string {
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		var value any
		if err := json.Unmarshal(entry, &value); err != nil {
			continue
		}
		if line, ok := value.(string); ok {
			lines = append(lines, line)
		}
	}
	return lines
}

// hostname is the display name: name, then short name, then id.
func hostname(node hostcache.NodeRecord) string {
	for _, value := range []string{node.Name, node.ShortName, node.ID} {
		if s := strings.TrimSpace(value); s != "" {
			return s
		}
	}
	return ""
}

// datacenter extracts the datacenter from node_json; a malformed blob is empty.
func datacenter(nodeJSON json.RawMessage) string {
	var meta struct {
		Datacenter string `json:"datacenter"`
	}
	if len(nodeJSON) > 0 {
		_ = json.Unmarshal(nodeJSON, &meta)
	}
	return strings.TrimSpace(meta.Datacenter)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
