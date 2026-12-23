// Package logapi exposes the read-only cross-host log search over the cached
// "logs" host sections written by logs/journald. It never probes a host, opens
// SSH or runs a command, and it never fabricates a line.
package logapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

const (
	sectionName = "logs" // host_section_cache section written by logs/journald
	// DefaultLimit is the total cap when limit is absent; MaxLimit is the
	// largest accepted limit; perHostLimit caps one host's matching records.
	DefaultLimit = 200
	MaxLimit     = 1000
	perHostLimit = 200
	// defaultPriority is the syslog "info" level for records without one.
	defaultPriority = 6
	// requestTimeout is checked between store reads: hostcache takes no context.
	requestTimeout = 5 * time.Second

	// staleAfter is the cheap pre-filter for a live read: it mirrors
	// plugin.SectionRefreshInterval. The refresh callback re-checks the
	// operator's real interval and disable list, so a wrong guess only costs
	// one no-op call.
	staleAfter = 5 * time.Minute
	// fanOutLimit caps live reads per request, fanOutParallel how many run at
	// once, and fanOutTimeout bounds the whole fan-out phase.
	fanOutLimit    = 8
	fanOutParallel = 4
	fanOutTimeout  = 3 * time.Second
)

// Options configures the log search API; Store is the shared host cache.
type Options struct {
	Store *hostcache.Store
	// Refresh reads one host's logs section live when it is stale. Nil keeps
	// the cached-only behavior; it must honor ctx and return whether a read
	// was stored.
	Refresh func(ctx context.Context, nodeID string) (bool, error)
}

// API serves the read-only cross-host log search.
type API struct {
	store *hostcache.Store
	// refresh optionally re-reads one host's logs section live; nil keeps the
	// cached-only behavior.
	refresh func(ctx context.Context, nodeID string) (bool, error)
	// fanOutTimeout bounds the whole fan-out phase; a field so tests shrink it.
	fanOutTimeout time.Duration
	// mu guards inFlight only. It is never held across a refresh.
	mu       sync.Mutex
	inFlight map[string]struct{}
}

// NewAPI builds the log search API. A nil store is a configuration error so
// the daemon fails loudly at startup instead of serving an empty search.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("logapi: store is required")
	}
	return &API{
		store:         opts.Store,
		refresh:       opts.Refresh,
		fanOutTimeout: fanOutTimeout,
		inFlight:      make(map[string]struct{}),
	}, nil
}

// Register mounts the log search route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/logs/search", a.handleSearch)
}

// Record is one structured log entry: the message plus the journald fields
// searches filter on.
type Record struct {
	Message   string `json:"message"`
	Unit      string `json:"unit"`
	Priority  int    `json:"priority"`
	Timestamp int64  `json:"timestamp"` // Unix milliseconds; 0 when unknown.
}

// Query is one parsed search request.
type Query struct {
	Text     string // case-insensitive substring on the message; empty keeps every record
	Host     string // node id or name filter; empty keeps every host
	Limit    int    // total record cap across hosts
	Priority int    // -1 = unset; otherwise keeps records with Priority <= Priority (0 is most severe)
	Unit     string // case-insensitive substring on the record unit; empty keeps every unit
	Since    int64  // Unix milliseconds, inclusive; 0 = unset
	Until    int64  // Unix milliseconds, inclusive; 0 = unset
}

// Host is one host with a cached logs section.
type Host struct {
	HostID     string   `json:"hostId"`
	Hostname   string   `json:"hostname"`
	Datacenter string   `json:"datacenter"`
	Unit       string   `json:"unit"`
	UpdatedAt  int64    `json:"updatedAt"` // Unix milliseconds.
	Lines      []string `json:"lines"`
	Records    []Record `json:"records"`
	Matched    int      `json:"matched"`
	Truncated  bool     `json:"truncated"`
	Warnings   []string `json:"warnings"`
	Refreshed  bool     `json:"refreshed"` // a live read stored a new section
}

// Totals aggregates one search: Matched counts lines before the caps, Lines
// counts lines returned, so Truncated is Matched > Lines.
type Totals struct {
	Hosts         int  `json:"hosts"`
	HostsWithLogs int  `json:"hostsWithLogs"`
	Lines         int  `json:"lines"`
	Matched       int  `json:"matched"`
	Truncated     bool `json:"truncated"`
	Refreshed     int  `json:"refreshed"`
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

	// Refresh stale (or explicitly requested) hosts before searching so the
	// loop below reads the fresh payload. A nil hook keeps the cached-only path.
	candidates, err := a.refreshCandidates(nodes, q)
	if err != nil {
		return Result{}, err
	}
	outcomes := a.fanOut(ctx, candidates)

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
		if len(payload.Records) > 0 {
			result.Totals.HostsWithLogs++
		}
		matched := filterRecords(payload.Records, q)
		keep := min(len(matched), perHostLimit, remaining)
		kept := matched[:keep]
		lines := make([]string, len(kept))
		for i, record := range kept {
			lines[i] = record.Message
		}
		host := Host{
			HostID:     node.ID,
			Hostname:   hostname(node),
			Datacenter: datacenter(node.NodeJSON),
			Unit:       payload.Unit,
			UpdatedAt:  entry.UpdatedAt,
			Lines:      lines,
			Records:    append([]Record{}, kept...),
			Matched:    len(matched),
			Truncated:  keep < len(matched),
			Warnings:   warnings,
		}
		if outcome, attempted := outcomes[node.ID]; attempted {
			if outcome.refreshed {
				host.Refreshed = true
				result.Totals.Refreshed++
			}
			// A failed or timed-out live read never fails the search: the
			// cached section is still searched, with the failure as a warning.
			if outcome.err != nil {
				host.Warnings = append(host.Warnings, "live refresh failed: "+outcome.err.Error())
			}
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

// refreshOutcome is one host's live read result: whether a read was stored and
// the error that stopped it, if any.
type refreshOutcome struct {
	refreshed bool
	err       error
}

// refreshCandidates decides which matching hosts get a live read: a cached
// section at least staleAfter old, or - only when the request names a host - a
// host with no cached section at all (a never-cached, unnamed host is left to
// the background sweep so a host without journald is not dialed on every
// search). Hosts another request is already refreshing are skipped, not
// waited for, and the list is capped at fanOutLimit in the sorted node order.
// A section read error is returned as the search's store error.
func (a *API) refreshCandidates(nodes []hostcache.NodeRecord, q Query) ([]string, error) {
	if a.refresh == nil {
		return nil, nil
	}
	candidates := make([]string, 0, fanOutLimit)
	for _, node := range nodes {
		if !matchesHost(node, q.Host) {
			continue
		}
		entry, ok, err := a.store.GetHostSection(node.ID, sectionName)
		if err != nil {
			// Release the claims made so far: the error aborts the search
			// before fanOut would have settled them, and a leaked claim would
			// stop every later request from refreshing that host.
			for _, claimed := range candidates {
				a.releaseInFlight(claimed)
			}
			return nil, fmt.Errorf("read logs section for %s: %w", node.ID, err)
		}
		switch {
		case ok && time.Since(time.UnixMilli(entry.UpdatedAt)) < staleAfter:
			continue // fresh enough for the cheap pre-filter
		case !ok && q.Host == "":
			continue // never cached and not named: leave it to the sweep
		}
		if !a.claimInFlight(node.ID) {
			continue // another request is already refreshing it
		}
		candidates = append(candidates, node.ID)
		if len(candidates) == fanOutLimit {
			break
		}
	}
	return candidates, nil
}

// claimInFlight reserves nodeID for one live read, reporting false when another
// request already holds it.
func (a *API) claimInFlight(nodeID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, busy := a.inFlight[nodeID]; busy {
		return false
	}
	a.inFlight[nodeID] = struct{}{}
	return true
}

// releaseInFlight clears nodeID's reservation.
func (a *API) releaseInFlight(nodeID string) {
	a.mu.Lock()
	delete(a.inFlight, nodeID)
	a.mu.Unlock()
}

// fanOut runs the live reads, at most fanOutParallel at a time, and waits for
// all of them. The phase is bounded by fanOutTimeout: once the deadline passes
// no further refresh starts and a waiting one is settled as timed out. The
// per-node outcome is returned; a refresh error is never the search's error.
func (a *API) fanOut(ctx context.Context, nodeIDs []string) map[string]refreshOutcome {
	outcomes := make(map[string]refreshOutcome, len(nodeIDs))
	if a.refresh == nil || len(nodeIDs) == 0 {
		return outcomes
	}

	fanOutCtx, cancel := context.WithTimeout(ctx, a.fanOutTimeout)
	defer cancel()

	var (
		outcomesMu sync.Mutex
		sem        = make(chan struct{}, fanOutParallel)
		wg         sync.WaitGroup
	)
	settle := func(nodeID string, outcome refreshOutcome) {
		a.releaseInFlight(nodeID)
		outcomesMu.Lock()
		outcomes[nodeID] = outcome
		outcomesMu.Unlock()
	}

	for _, nodeID := range nodeIDs {
		wg.Add(1)
		go func(nodeID string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-fanOutCtx.Done():
				settle(nodeID, refreshOutcome{err: fanOutCtx.Err()})
				return
			}
			// The deadline may have passed while waiting for a slot: do not
			// start another live read then.
			if err := fanOutCtx.Err(); err != nil {
				settle(nodeID, refreshOutcome{err: err})
				return
			}
			refreshed, err := a.refresh(fanOutCtx, nodeID)
			settle(nodeID, refreshOutcome{refreshed: refreshed, err: err})
		}(nodeID)
	}
	wg.Wait()
	return outcomes
}

// parseQuery reads q, host, limit, priority, unit, since and until; unknown
// parameters are ignored.
func parseQuery(r *http.Request) (Query, error) {
	values := r.URL.Query()
	q := Query{
		Text:     values.Get("q"),
		Host:     strings.TrimSpace(values.Get("host")),
		Limit:    DefaultLimit,
		Priority: -1,
		Unit:     strings.TrimSpace(values.Get("unit")),
	}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxLimit {
			return Query{}, fmt.Errorf("limit must be an integer between 1 and %d", MaxLimit)
		}
		q.Limit = limit
	}
	if raw := strings.TrimSpace(values.Get("priority")); raw != "" {
		priority, err := strconv.Atoi(raw)
		if err != nil || priority < 0 || priority > 7 {
			return Query{}, fmt.Errorf("priority must be an integer between 0 and 7")
		}
		q.Priority = priority
	}
	since, err := parseTimeParam("since", values.Get("since"))
	if err != nil {
		return Query{}, err
	}
	until, err := parseTimeParam("until", values.Get("until"))
	if err != nil {
		return Query{}, err
	}
	if since != 0 && until != 0 && since > until {
		return Query{}, fmt.Errorf("since must not be after until")
	}
	q.Since, q.Until = since, until
	return q, nil
}

// parseTimeParam accepts Unix seconds (integer) or RFC 3339 and returns Unix
// milliseconds; an empty value is 0 (unset).
func parseTimeParam(name, raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds > math.MaxInt64/1000 || seconds < math.MinInt64/1000 {
			return 0, fmt.Errorf("%s is out of range", name)
		}
		return seconds * 1000, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be Unix seconds or an RFC 3339 timestamp", name)
	}
	return parsed.UnixMilli(), nil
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

// filterRecords keeps the records matching every set filter: the text
// substring, the priority ceiling, the unit substring and the time range.
func filterRecords(records []Record, q Query) []Record {
	out := make([]Record, 0, len(records))
	needle := strings.ToLower(q.Text)
	unit := strings.ToLower(q.Unit)
	timeFilter := q.Since != 0 || q.Until != 0
	for _, record := range records {
		if needle != "" && !strings.Contains(strings.ToLower(record.Message), needle) {
			continue
		}
		if q.Priority >= 0 && record.Priority > q.Priority {
			continue
		}
		if unit != "" && (record.Unit == "" || !strings.Contains(strings.ToLower(record.Unit), unit)) {
			continue
		}
		if timeFilter {
			// An unknown timestamp cannot be proven in range.
			if record.Timestamp == 0 {
				continue
			}
			if q.Since != 0 && record.Timestamp < q.Since {
				continue
			}
			if q.Until != 0 && record.Timestamp > q.Until {
				continue
			}
		}
		out = append(out, record)
	}
	return out
}

// payload is the decoded subset of one host's cached logs section.
type payload struct {
	Records []Record
	Unit    string
}

// decodePayload tolerantly decodes the plugin payload {"records":[...],"unit":..},
// a legacy {"lines":[...],"unit":..} object or a bare array of lines: malformed
// entries are dropped, unit defaults to "" and anything undecodable yields a
// warning, never an error.
func decodePayload(raw json.RawMessage) (payload, []string) {
	out := payload{Records: []Record{}}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out, []string{"logs section is empty"}
	}

	var entries []json.RawMessage
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return out, []string{"logs section is not a JSON object or line list"}
		}
		out.Records = recordsFromLines(entries, "")
		return out, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return out, []string{"logs section is not a JSON object or line list"}
	}
	warnings := []string{}
	if unitRaw, ok := obj["unit"]; ok {
		if err := json.Unmarshal(unitRaw, &out.Unit); err != nil {
			warnings = append(warnings, "logs unit field is not a string")
		}
	}
	if recordsRaw, ok := obj["records"]; ok {
		if err := json.Unmarshal(recordsRaw, &entries); err != nil {
			warnings = append(warnings, "logs records field is not a list")
		} else {
			out.Records = decodeRecords(entries)
		}
	} else if linesRaw, ok := obj["lines"]; ok {
		if err := json.Unmarshal(linesRaw, &entries); err != nil {
			warnings = append(warnings, "logs lines field is not a list")
		} else {
			out.Records = recordsFromLines(entries, out.Unit)
		}
	} else {
		warnings = append(warnings, "logs section has no lines list")
	}
	return out, warnings
}

// decodeRecords keeps entries with a non-empty message and defaults the filter
// fields: priority 6 (clamped to 0..7), unit "" and timestamp 0.
func decodeRecords(entries []json.RawMessage) []Record {
	records := make([]Record, 0, len(entries))
	for _, entry := range entries {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(entry, &obj); err != nil {
			continue
		}
		message, ok := rawString(obj["message"])
		if !ok || message == "" {
			continue
		}
		unit, _ := rawString(obj["unit"])
		records = append(records, Record{
			Message:   message,
			Unit:      unit,
			Priority:  rawPriority(obj["priority"]),
			Timestamp: rawInt64(obj["timestamp"]),
		})
	}
	return records
}

// recordsFromLines wraps legacy plain lines as info-priority records carrying
// the section's unit; they have no timestamp.
func recordsFromLines(entries []json.RawMessage, unit string) []Record {
	records := make([]Record, 0, len(entries))
	for _, entry := range entries {
		line, ok := rawString(entry)
		if !ok {
			continue
		}
		records = append(records, Record{Message: line, Unit: unit, Priority: defaultPriority})
	}
	return records
}

// rawString returns raw's string value and whether it decoded as one; null and
// non-string values are rejected.
func rawString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	s, ok := value.(string)
	return s, ok
}

// rawPriority decodes an integer priority clamped to 0..7, defaulting to 6.
func rawPriority(raw json.RawMessage) int {
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return clampPriority(n)
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil && f == math.Trunc(f) {
		return clampPriority(int(f))
	}
	return defaultPriority
}

func clampPriority(n int) int {
	if n < 0 {
		return 0
	}
	if n > 7 {
		return 7
	}
	return n
}

// rawInt64 decodes an int64, defaulting to 0.
func rawInt64(raw json.RawMessage) int64 {
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0
	}
	return n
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
