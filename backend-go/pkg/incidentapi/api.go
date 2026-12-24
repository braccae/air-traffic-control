package incidentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/auditapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/maintenance"
)

const (
	requestTimeout  = 5 * time.Second
	sourceReadLimit = 500
)

// HostReader lists cached host records. *hostcache.Store satisfies it.
type HostReader interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
}

// AlertHistoryReader lists persisted alert transitions.
type AlertHistoryReader interface {
	List(alertsapi.HistoryFilter) ([]alertsapi.HistoryEntry, error)
}

// ExecutionReader lists persisted Ansible queue execution history.
type ExecutionReader interface {
	ListExecutions(limit int) ([]ansqueue.ExecutionRecord, error)
}

// AuditReader lists persisted API mutation audit entries.
type AuditReader interface {
	List(auditapi.Query) ([]auditapi.Entry, error)
}

// APIOptions wires optional persisted stores into API. A nil source contributes
// no events of that kind.
type APIOptions struct {
	Hosts       HostReader
	Alerts      AlertHistoryReader
	Executions  ExecutionReader
	Audits      AuditReader
	Maintenance maintenance.Settings
	Now         func() time.Time
}

// API serves the read-only incident timeline and notification feed routes.
type API struct {
	hosts       HostReader
	alerts      AlertHistoryReader
	executions  ExecutionReader
	audits      AuditReader
	maintenance maintenance.Settings
	now         func() time.Time
}

// NewAPI constructs a read-only incident and notification API.
func NewAPI(opts APIOptions) *API {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &API{
		hosts:       opts.Hosts,
		alerts:      opts.Alerts,
		executions:  opts.Executions,
		audits:      opts.Audits,
		maintenance: opts.Maintenance,
		now:         nowFn,
	}
}

// Register mounts the read-only incident and notification routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/incidents", a.handleIncidents)
	mux.HandleFunc("/api/incidents/", a.handleIncidentByID)
	mux.HandleFunc("/api/notifications", a.handleNotifications)
}

func (a *API) handleIncidents(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	now, q := a.now().UTC(), r.URL.Query()
	since, err := parseSince(q, now)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := parseLimit(q)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	status, err := parseEnum(q, "status", StatusOpen, StatusResolved)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	severity, err := parseEnum(q, "severity", SeverityCritical, SeverityWarning, SeverityInfo)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	input, warnings, err := a.loadInput(ctx)
	if err != nil {
		writeErr(w, http.StatusGatewayTimeout, "request timed out")
		return
	}
	report, err := BuildIncidents(input, Options{
		Now: now, Since: since, Limit: limit, HostID: strings.TrimSpace(q.Get("hostId")),
		Status: status, Severity: severity,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "generatedAt": report.GeneratedAt, "since": report.Since,
		"incidents": report.Incidents, "totals": report.Totals, "warnings": warnings,
	})
}

func (a *API) handleIncidentByID(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/incidents/")
	if id == "" || strings.Contains(id, "/") {
		writeErr(w, http.StatusNotFound, "incident not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	now := a.now().UTC()
	since, err := parseSince(r.URL.Query(), now)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	input, warnings, err := a.loadInput(ctx)
	if err != nil {
		writeErr(w, http.StatusGatewayTimeout, "request timed out")
		return
	}
	incident, found, err := FindIncident(input, Options{Now: now, Since: since}, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, "incident not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "incident": incident, "warnings": warnings})
}

func (a *API) handleNotifications(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	now, q := a.now().UTC(), r.URL.Query()
	since, err := parseSince(q, now)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := parseLimit(q)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kind, err := parseEnum(q, "kind", KindAlert, KindExecution, KindAudit, KindMaintenance)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	severity, err := parseEnum(q, "severity", SeverityCritical, SeverityWarning, SeverityInfo)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	input, warnings, err := a.loadInput(ctx)
	if err != nil {
		writeErr(w, http.StatusGatewayTimeout, "request timed out")
		return
	}
	report, err := BuildNotifications(input, Options{
		Now: now, Since: since, Limit: limit, HostID: strings.TrimSpace(q.Get("hostId")),
		Kind: kind, Severity: severity,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "generatedAt": report.GeneratedAt, "since": report.Since,
		"notifications": report.Notifications, "totals": report.Totals, "warnings": warnings,
	})
}

func (a *API) loadInput(ctx context.Context) (Input, []string, error) {
	var input Input
	warnings := []string{}
	sources := []struct {
		name   string
		active bool
		load   func() error
	}{
		{"hosts", a.hosts != nil, func() error {
			v, err := a.hosts.GetAllHosts()
			if err == nil {
				input.Hosts = v
			}
			return err
		}},
		{"alerts", a.alerts != nil, func() error {
			v, err := a.alerts.List(alertsapi.HistoryFilter{Limit: sourceReadLimit})
			if err == nil {
				input.Alerts = v
			}
			return err
		}},
		{"executions", a.executions != nil, func() error {
			v, err := a.executions.ListExecutions(sourceReadLimit)
			if err == nil {
				input.Executions = v
			}
			return err
		}},
		{"audits", a.audits != nil, func() error {
			v, err := a.audits.List(auditapi.Query{Limit: sourceReadLimit})
			if err == nil {
				input.Audits = v
			}
			return err
		}},
		{"maintenance", a.maintenance != nil, func() error {
			v, err := maintenance.LoadWindows(a.maintenance)
			if err == nil {
				input.Maintenance = v
			}
			return err
		}},
	}

	for _, src := range sources {
		if err := ctx.Err(); err != nil {
			return Input{}, warnings, err
		}
		if !src.active {
			continue
		}
		if err := src.load(); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return Input{}, warnings, err
			}
			warnings = append(warnings, fmt.Sprintf("%s: %v", src.name, err))
		}
	}
	if err := ctx.Err(); err != nil {
		return Input{}, warnings, err
	}
	return input, warnings, nil
}

func requireGET(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", http.MethodGet)
	writeErr(w, http.StatusMethodNotAllowed, "Method not allowed")
	return false
}

func parseSince(query url.Values, now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(query.Get("since"))
	if raw == "" {
		return now.Add(-DefaultSince), nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		if parsed.After(now) {
			return time.Time{}, errors.New("since: must not be in the future")
		}
		return parsed.UTC(), nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return time.Time{}, errors.New("since: must be an RFC3339 timestamp or non-negative Go duration")
	}
	if d < 0 {
		return time.Time{}, errors.New("since: duration must not be negative")
	}
	return now.Add(-d), nil
}

func parseLimit(query url.Values) (int, error) {
	raw := strings.TrimSpace(query.Get("limit"))
	if raw == "" {
		return DefaultLimit, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errors.New("limit: must be an integer")
	}
	if v < 1 || v > MaxLimit {
		return 0, fmt.Errorf("limit: must be between 1 and %d", MaxLimit)
	}
	return v, nil
}

func parseEnum(query url.Values, name string, allowed ...string) (string, error) {
	raw := normalizeToken(query.Get(name))
	if raw == "" {
		return "", nil
	}
	for _, option := range allowed {
		if raw == option {
			return raw, nil
		}
	}
	return "", fmt.Errorf("%s: must be one of %s", name, strings.Join(allowed, ", "))
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"success": false, "error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
