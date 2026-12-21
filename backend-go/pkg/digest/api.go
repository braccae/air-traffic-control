package digest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/hostcache"
)

const (
	// defaultSince is the window used when the request has no since.
	defaultSince = 168 * time.Hour
	// defaultLimit and maxLimit bound the maxItems query parameter.
	defaultLimit = 20
	maxLimit     = 100
	// historyLimit and tasksLimit cap how much persisted state one digest
	// reads; they are the same 500 the history endpoint exposes.
	historyLimit = 500
	tasksLimit   = 500
)

// API serves the read-only digest preview. It only reads the host cache, the
// persisted alert history and the queue tasks: nothing is scheduled, sent or
// mutated.
type API struct {
	store   *hostcache.Store
	history alertsapi.HistoryQuery
	// now is the clock, injectable for tests. Nil is never used: NewAPI sets
	// time.Now.
	now func() time.Time
}

// NewAPI builds the digest API. A nil store is a configuration error; a nil
// history is accepted and simply means no alert events.
func NewAPI(store *hostcache.Store, history alertsapi.HistoryQuery) (*API, error) {
	if store == nil {
		return nil, fmt.Errorf("digest: store is required")
	}
	return &API{store: store, history: history, now: time.Now}, nil
}

// Register mounts the digest route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/digest", a.handleDigest)
}

// handleDigest serves GET /api/digest?since=<RFC3339|duration>&limit=<1..100>.
func (a *API) handleDigest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	now := a.now()
	since, err := requestSince(r.URL.Query(), now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	limit, err := requestLimit(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	hosts, events, tasks, err := readPersisted(a.store, a.history)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	report, err := Build(hosts, events, tasks, Options{
		Since:    since,
		Now:      now,
		MaxItems: limit,
	})
	if err != nil {
		// Only reachable for a bad request window (a future since) or an
		// injected zero clock; the store reads above never cause this.
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"success": true, "digest": report})
}

// readPersisted loads the digest data sources. A nil history means no alert
// events. The two store reads are both attempted and their errors joined.
func readPersisted(store *hostcache.Store, history alertsapi.HistoryQuery) (hosts []Host, events []AlertEvent, tasks []Task, err error) {
	// Both store reads are attempted and their errors joined so the failure
	// path is a single branch: a closed store fails both, and neither error
	// can be masked by the other.
	records, hostsErr := store.GetAllHosts()
	taskRecords, tasksErr := store.GetAllTasks(tasksLimit)
	if err := errors.Join(hostsErr, tasksErr); err != nil {
		return nil, nil, nil, err
	}

	var entries []alertsapi.HistoryEntry
	if history != nil {
		entries, err = history.List(alertsapi.HistoryFilter{Limit: historyLimit})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return toHosts(records), toAlertEvents(entries), toTasks(taskRecords), nil
}

// requestSince parses the optional since parameter. It accepts RFC3339 or a Go
// duration meaning "now minus this much", defaults to defaultSince and rejects
// negative or unparsable values. A future timestamp is rejected by Build.
func requestSince(query url.Values, now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(query.Get("since"))
	if raw == "" {
		return now.Add(-defaultSince), nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed, nil
	}
	duration, err := time.ParseDuration(raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("since: %q is not an RFC3339 timestamp or Go duration", raw)
	}
	if duration < 0 {
		return time.Time{}, fmt.Errorf("since: duration %q must not be negative", raw)
	}
	return now.Add(-duration), nil
}

// requestLimit parses the optional limit parameter: defaultLimit when absent,
// otherwise strictly 1..maxLimit.
func requestLimit(query url.Values) (int, error) {
	raw := strings.TrimSpace(query.Get("limit"))
	if raw == "" {
		return defaultLimit, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("limit: %q is not an integer", raw)
	}
	if value < 1 || value > maxLimit {
		return 0, fmt.Errorf("limit: must be between 1 and %d", maxLimit)
	}
	return value, nil
}

// toHosts projects the host-cache records onto the digest view.
func toHosts(records []hostcache.NodeRecord) []Host {
	hosts := make([]Host, 0, len(records))
	for _, h := range records {
		hosts = append(hosts, Host{ID: h.ID, Name: h.Name, Status: h.Status, UpdatedAt: h.UpdatedAt})
	}
	return hosts
}

// toAlertEvents projects the persisted history onto the digest view.
func toAlertEvents(entries []alertsapi.HistoryEntry) []AlertEvent {
	events := make([]AlertEvent, 0, len(entries))
	for _, e := range entries {
		events = append(events, AlertEvent{
			ID:         e.ID,
			RecordedAt: e.RecordedAt,
			Transition: e.Transition,
			HostID:     e.HostID,
			Hostname:   e.Hostname,
			Severity:   e.Severity,
			Kind:       e.Kind,
			Source:     e.Source,
			Message:    e.Message,
		})
	}
	return events
}

// toTasks projects the queue tasks onto the digest view.
func toTasks(tasks []hostcache.Task) []Task {
	out := make([]Task, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, Task{
			ID:          t.ID,
			StartTime:   t.StartTime,
			Status:      t.Status,
			Description: t.Description,
			NodeTarget:  t.NodeTarget,
			UpdatedAt:   t.UpdatedAt,
		})
	}
	return out
}

// writeJSON mirrors the alerts handlers' envelope writer.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
