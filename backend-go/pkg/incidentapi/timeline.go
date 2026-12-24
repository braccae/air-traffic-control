// Package incidentapi correlates persisted alert transitions, Ansible queue
// executions, API audit entries and maintenance windows into deterministic
// incident timelines and a unified notification feed.
//
// Every builder here is pure: zero I/O, zero network, zero subprocesses, and
// zero system clock reads.
package incidentapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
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
	KindAlert       = "alert"
	KindExecution   = "execution"
	KindAudit       = "audit"
	KindMaintenance = "maintenance"

	SeverityCritical = "critical"
	SeverityWarning  = "warning"
	SeverityInfo     = "info"

	StatusOpen     = "open"
	StatusResolved = "resolved"

	DefaultSince       = 168 * time.Hour
	DefaultLimit       = 50
	MaxLimit           = 200
	correlationPadding = 15 * time.Minute
)

// Options configures one correlation or notification feed build.
type Options struct {
	Now      time.Time
	Since    time.Time
	Limit    int
	HostID   string
	Status   string
	Severity string
	Kind     string
}

// Input holds the already-persisted local records fed to the pure builders.
type Input struct {
	Hosts       []hostcache.NodeRecord
	Alerts      []alertsapi.HistoryEntry
	Executions  []ansqueue.ExecutionRecord
	Audits      []auditapi.Entry
	Maintenance []maintenance.Window
}

// TimelineEvent is one normalized event across alerts, executions, audits and maintenance.
type TimelineEvent struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Kind      string `json:"kind"`
	Severity  string `json:"severity"`
	HostID    string `json:"hostId,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
	Title     string `json:"title"`
	Detail    string `json:"detail,omitempty"`
	Actor     string `json:"actor,omitempty"`
	Source    string `json:"source,omitempty"`
	Status    string `json:"status,omitempty"`
}

// Incident is one alert episode correlated with surrounding host activity.
type Incident struct {
	ID              string          `json:"id"`
	Status          string          `json:"status"`
	Severity        string          `json:"severity"`
	HostID          string          `json:"hostId"`
	Hostname        string          `json:"hostname"`
	Datacenter      string          `json:"datacenter,omitempty"`
	AlertKind       string          `json:"alertKind"`
	Source          string          `json:"source,omitempty"`
	Summary         string          `json:"summary"`
	OpenedAt        string          `json:"openedAt"`
	ResolvedAt      string          `json:"resolvedAt,omitempty"`
	LastEventAt     string          `json:"lastEventAt"`
	DurationSeconds int64           `json:"durationSeconds"`
	EventCount      int             `json:"eventCount"`
	Timeline        []TimelineEvent `json:"timeline"`
}

// IncidentTotals summarizes every matched incident before Limit truncation.
type IncidentTotals struct {
	Total    int `json:"total"`
	Open     int `json:"open"`
	Resolved int `json:"resolved"`
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
}

// IncidentReport is returned by BuildIncidents.
type IncidentReport struct {
	GeneratedAt   string         `json:"generatedAt"`
	Since         string         `json:"since"`
	Incidents     []Incident     `json:"incidents"`
	Totals        IncidentTotals `json:"totals"`
	SkippedAlerts int            `json:"skippedAlerts"`
}

// NotificationTotals summarizes matched notifications in window before Limit truncation.
type NotificationTotals struct {
	Total         int `json:"total"`
	Critical      int `json:"critical"`
	Warning       int `json:"warning"`
	Info          int `json:"info"`
	OpenIncidents int `json:"openIncidents"`
}

// NotificationReport is returned by BuildNotifications.
type NotificationReport struct {
	GeneratedAt   string             `json:"generatedAt"`
	Since         string             `json:"since"`
	Notifications []TimelineEvent    `json:"notifications"`
	Totals        NotificationTotals `json:"totals"`
	SkippedAlerts int                `json:"skippedAlerts"`
}

type parsedAlert struct {
	entry      alertsapi.HistoryEntry
	at         time.Time
	transition string
	severity   string
}

type parsedExecution struct {
	at       time.Time
	nodeNorm string
	hostNorm string
	event    TimelineEvent
}

type parsedAudit struct {
	path  string
	at    time.Time
	event TimelineEvent
}

type parsedMaintenance struct {
	hostID string
	at     time.Time
	event  TimelineEvent
}

type episodeKey struct{ hostID, kind, source string }

type episode struct {
	hostID, hostname, datacenter, alertKind, source, status, summary string
	openedAt, resolvedAt, lastAlertAt                                time.Time
	alerts                                                           []parsedAlert
}

// BuildIncidents groups alert transitions into episodes and correlates
// surrounding executions, maintenance windows and audit entries.
func BuildIncidents(input Input, opts Options) (IncidentReport, error) {
	if err := validateOptions(opts); err != nil {
		return IncidentReport{}, err
	}
	now, since := opts.Now.UTC(), opts.Since.UTC()
	incidents, skipped := buildAllIncidents(input, now, since, opts.HostID, opts.Status, opts.Severity)
	totals := computeIncidentTotals(incidents)
	if limit := effectiveLimit(opts.Limit); len(incidents) > limit {
		incidents = incidents[:limit]
	}
	return IncidentReport{
		GeneratedAt:   now.Format(time.RFC3339),
		Since:         since.Format(time.RFC3339),
		Incidents:     incidents,
		Totals:        totals,
		SkippedAlerts: skipped,
	}, nil
}

// FindIncident resolves one incident by deterministic ID across all matched episodes.
func FindIncident(input Input, opts Options, id string) (Incident, bool, error) {
	if err := validateOptions(opts); err != nil {
		return Incident{}, false, err
	}
	if strings.TrimSpace(id) == "" {
		return Incident{}, false, nil
	}
	incidents, _ := buildAllIncidents(input, opts.Now.UTC(), opts.Since.UTC(), "", "", "")
	for _, inc := range incidents {
		if inc.ID == id {
			return inc, true, nil
		}
	}
	return Incident{}, false, nil
}

// BuildNotifications merges all four persisted sources into a newest-first
// feed inside [Since, Now], paired with open incident totals.
func BuildNotifications(input Input, opts Options) (NotificationReport, error) {
	if err := validateOptions(opts); err != nil {
		return NotificationReport{}, err
	}
	now, since := opts.Now.UTC(), opts.Since.UTC()
	hostsByID, sortedHosts := indexHosts(input.Hosts)
	alerts, skipped := parseAlerts(input.Alerts, now)

	byID := make(map[string]TimelineEvent)
	addInWindow := func(at time.Time, ev TimelineEvent) {
		if !at.Before(since) && !at.After(now) {
			if _, ok := byID[ev.ID]; !ok {
				byID[ev.ID] = ev
			}
		}
	}
	for _, a := range alerts {
		addInWindow(a.at, alertToEvent(a, hostsByID))
	}
	for _, e := range parseExecutions(input.Executions, now, sortedHosts) {
		addInWindow(e.at, e.event)
	}
	for _, m := range parseMaintenance(input.Maintenance, now, hostsByID) {
		addInWindow(m.at, m.event)
	}
	for _, a := range parseAudits(input.Audits, now, hostsByID) {
		addInWindow(a.at, a.event)
	}

	hostFilter := strings.TrimSpace(opts.HostID)
	kindFilter := normalizeToken(opts.Kind)
	sevFilter := normalizeToken(opts.Severity)
	events := make([]TimelineEvent, 0, len(byID))
	for _, ev := range byID {
		if (hostFilter != "" && ev.HostID != hostFilter) ||
			(kindFilter != "" && ev.Kind != kindFilter) ||
			(sevFilter != "" && ev.Severity != sevFilter) {
			continue
		}
		events = append(events, ev)
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].Timestamp != events[j].Timestamp {
			return events[i].Timestamp > events[j].Timestamp
		}
		return events[i].ID > events[j].ID
	})

	totals := NotificationTotals{Total: len(events)}
	for _, ev := range events {
		switch ev.Severity {
		case SeverityCritical:
			totals.Critical++
		case SeverityWarning:
			totals.Warning++
		default:
			totals.Info++
		}
	}
	openIncidents, _ := buildAllIncidents(input, now, since, hostFilter, StatusOpen, "")
	totals.OpenIncidents = len(openIncidents)

	if limit := effectiveLimit(opts.Limit); len(events) > limit {
		events = events[:limit]
	}
	return NotificationReport{
		GeneratedAt:   now.Format(time.RFC3339),
		Since:         since.Format(time.RFC3339),
		Notifications: events,
		Totals:        totals,
		SkippedAlerts: skipped,
	}, nil
}

func buildAllIncidents(input Input, now, since time.Time, hostFilter, statusFilter, severityFilter string) ([]Incident, int) {
	hostsByID, sortedHosts := indexHosts(input.Hosts)
	alerts, skipped := parseAlerts(input.Alerts, now)
	executions := parseExecutions(input.Executions, now, sortedHosts)
	audits := parseAudits(input.Audits, now, hostsByID)
	maintEvents := parseMaintenance(input.Maintenance, now, hostsByID)
	episodes := groupEpisodes(alerts, hostsByID)

	hostFilter = strings.TrimSpace(hostFilter)
	statusFilter = normalizeToken(statusFilter)
	severityFilter = normalizeToken(severityFilter)

	incidents := make([]Incident, 0, len(episodes))
	for _, ep := range episodes {
		if ep.status != StatusOpen && ep.lastAlertAt.Before(since) {
			continue
		}
		endAt := now
		if ep.status == StatusResolved {
			endAt = ep.resolvedAt
		}
		winStart := ep.openedAt.Add(-correlationPadding)
		winEnd := endAt.Add(correlationPadding)
		if winEnd.After(now) {
			winEnd = now
		}

		byID := make(map[string]TimelineEvent, len(ep.alerts))
		add := func(ev TimelineEvent) {
			if _, ok := byID[ev.ID]; !ok {
				byID[ev.ID] = ev
			}
		}
		for _, a := range ep.alerts {
			add(alertToEvent(a, hostsByID))
		}
		nodeTokens, hostTokens := buildHostTokens(ep, hostsByID)
		for _, ex := range executions {
			if !ex.at.Before(winStart) && !ex.at.After(winEnd) && executionMatchesTokens(ex, nodeTokens, hostTokens) {
				ev := ex.event
				if ev.HostID == "" {
					ev.HostID = ep.hostID
				}
				if ev.Hostname == "" {
					ev.Hostname = ep.hostname
				}
				add(ev)
			}
		}
		for _, m := range maintEvents {
			if m.hostID == ep.hostID && !m.at.Before(winStart) && !m.at.After(winEnd) {
				add(m.event)
			}
		}
		for _, au := range audits {
			if !au.at.Before(winStart) && !au.at.After(winEnd) && auditMatchesHost(au.path, ep.hostID) {
				add(au.event)
			}
		}

		timeline := make([]TimelineEvent, 0, len(byID))
		for _, ev := range byID {
			timeline = append(timeline, ev)
		}
		sort.Slice(timeline, func(i, j int) bool {
			if timeline[i].Timestamp != timeline[j].Timestamp {
				return timeline[i].Timestamp < timeline[j].Timestamp
			}
			return timeline[i].ID < timeline[j].ID
		})

		openedStr := ep.openedAt.UTC().Format(time.RFC3339)
		lastEventAt := ep.lastAlertAt.UTC().Format(time.RFC3339)
		sev := SeverityInfo
		for _, ev := range timeline {
			if severityRank(ev.Severity) < severityRank(sev) {
				sev = ev.Severity
			}
		}
		if len(timeline) > 0 {
			lastEventAt = timeline[len(timeline)-1].Timestamp
		}
		duration := max(int64(endAt.Sub(ep.openedAt)/time.Second), 0)

		inc := Incident{
			ID:              shortHash(ep.hostID, ep.alertKind, ep.source, openedStr),
			Status:          ep.status,
			Severity:        sev,
			HostID:          ep.hostID,
			Hostname:        ep.hostname,
			Datacenter:      ep.datacenter,
			AlertKind:       ep.alertKind,
			Source:          ep.source,
			Summary:         ep.summary,
			OpenedAt:        openedStr,
			LastEventAt:     lastEventAt,
			DurationSeconds: duration,
			EventCount:      len(timeline),
			Timeline:        timeline,
		}
		if ep.status == StatusResolved {
			inc.ResolvedAt = ep.resolvedAt.UTC().Format(time.RFC3339)
		}
		if (hostFilter != "" && inc.HostID != hostFilter) ||
			(statusFilter != "" && inc.Status != statusFilter) ||
			(severityFilter != "" && inc.Severity != severityFilter) {
			continue
		}
		incidents = append(incidents, inc)
	}

	sort.Slice(incidents, func(i, j int) bool {
		if incidents[i].LastEventAt != incidents[j].LastEventAt {
			return incidents[i].LastEventAt > incidents[j].LastEventAt
		}
		if incidents[i].OpenedAt != incidents[j].OpenedAt {
			return incidents[i].OpenedAt > incidents[j].OpenedAt
		}
		return incidents[i].ID < incidents[j].ID
	})
	return incidents, skipped
}

func groupEpisodes(alerts []parsedAlert, hostsByID map[string]hostcache.NodeRecord) []*episode {
	openByKey := make(map[episodeKey]*episode)
	episodes := make([]*episode, 0)

	for _, a := range alerts {
		key := episodeKey{a.entry.HostID, a.entry.Kind, a.entry.Source}
		switch a.transition {
		case alertsapi.TransitionFired:
			ep, ok := openByKey[key]
			if !ok {
				ep = &episode{
					hostID: a.entry.HostID, hostname: a.entry.Hostname, datacenter: a.entry.Datacenter,
					alertKind: a.entry.Kind, source: a.entry.Source, status: StatusOpen, openedAt: a.at,
				}
				episodes = append(episodes, ep)
				openByKey[key] = ep
			}
			appendAlert(ep, a, hostsByID)
		case alertsapi.TransitionResolved:
			ep, ok := openByKey[key]
			if !ok {
				ep = &episode{
					hostID: a.entry.HostID, hostname: a.entry.Hostname, datacenter: a.entry.Datacenter,
					alertKind: a.entry.Kind, source: a.entry.Source, status: StatusResolved, openedAt: a.at, resolvedAt: a.at,
				}
				episodes = append(episodes, ep)
			} else {
				ep.status, ep.resolvedAt = StatusResolved, a.at
				delete(openByKey, key)
			}
			appendAlert(ep, a, hostsByID)
		}
	}
	for _, ep := range episodes {
		if h, ok := hostsByID[ep.hostID]; ok {
			ep.hostname = firstNonEmpty(ep.hostname, h.Name, h.ShortName, h.ID)
			ep.datacenter = firstNonEmpty(ep.datacenter, h.Group)
		}
		ep.hostname = firstNonEmpty(ep.hostname, ep.hostID)
	}
	return episodes
}

func appendAlert(ep *episode, a parsedAlert, hostsByID map[string]hostcache.NodeRecord) {
	ep.alerts = append(ep.alerts, a)
	ep.lastAlertAt = a.at
	ep.hostname = firstNonEmpty(a.entry.Hostname, ep.hostname)
	ep.datacenter = firstNonEmpty(a.entry.Datacenter, ep.datacenter)
	ep.summary = alertToEvent(a, hostsByID).Title
}

func parseAlerts(entries []alertsapi.HistoryEntry, now time.Time) ([]parsedAlert, int) {
	out := make([]parsedAlert, 0, len(entries))
	skipped := 0
	for _, e := range entries {
		at, err := time.Parse(time.RFC3339, e.RecordedAt)
		if err != nil {
			skipped++
			continue
		}
		at = at.UTC()
		if at.After(now) {
			continue
		}
		out = append(out, parsedAlert{
			entry: e, at: at, transition: normalizeToken(e.Transition), severity: normalizeSeverity(e.Severity),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].at.Equal(out[j].at) {
			return out[i].at.Before(out[j].at)
		}
		if out[i].entry.ID != out[j].entry.ID {
			return out[i].entry.ID < out[j].entry.ID
		}
		return out[i].entry.HostID+out[i].entry.Kind+out[i].entry.Source < out[j].entry.HostID+out[j].entry.Kind+out[j].entry.Source
	})
	return out, skipped
}

func alertToEvent(a parsedAlert, hostsByID map[string]hostcache.NodeRecord) TimelineEvent {
	id := fmt.Sprintf("alert:%d", a.entry.ID)
	if a.entry.ID <= 0 {
		id = "alert:h:" + shortHash(a.at.Format(time.RFC3339), a.transition, a.entry.HostID, a.entry.Kind, a.entry.Source, a.entry.Message)
	}
	hostname := a.entry.Hostname
	if hostname == "" {
		if h, ok := hostsByID[a.entry.HostID]; ok {
			hostname = firstNonEmpty(h.Name, h.ShortName)
		}
	}
	title := firstNonEmpty(strings.TrimSpace(a.entry.Message), strings.TrimSpace(a.entry.Kind+" "+a.transition), "Alert transition")
	return TimelineEvent{
		ID: id, Timestamp: a.at.Format(time.RFC3339), Kind: KindAlert, Severity: a.severity,
		HostID: a.entry.HostID, Hostname: hostname, Title: title, Detail: a.entry.Kind, Source: a.entry.Source, Status: a.transition,
	}
}

func parseExecutions(records []ansqueue.ExecutionRecord, now time.Time, sortedHosts []hostcache.NodeRecord) []parsedExecution {
	out := make([]parsedExecution, 0, len(records))
	for _, rec := range records {
		tsMs := rec.FinishedAt
		if tsMs <= 0 {
			tsMs = rec.StartedAt
		}
		if tsMs <= 0 {
			continue
		}
		at := time.UnixMilli(tsMs).UTC()
		if at.After(now) {
			continue
		}
		nodeNorm, hostNorm := normalizeToken(rec.TargetNode), normalizeToken(rec.TargetHost)
		sev, status := SeverityInfo, string(ansqueue.StatusCompleted)
		if rec.Failed || !rec.Success {
			sev, status = SeverityWarning, string(ansqueue.StatusFailed)
		}
		id := fmt.Sprintf("exec:%d", rec.ID)
		if rec.ID <= 0 {
			id = "exec:h:" + shortHash(rec.TaskID, rec.TargetNode, rec.TargetHost, strconv.FormatInt(tsMs, 10), rec.Title)
		}
		hostID, hostname := "", firstNonEmpty(strings.TrimSpace(rec.TargetNode), strings.TrimSpace(rec.TargetHost))
		if h, ok := matchHostForExecution(nodeNorm, hostNorm, sortedHosts); ok {
			hostID, hostname = h.ID, firstNonEmpty(h.Name, h.ShortName, hostname)
		}
		out = append(out, parsedExecution{
			at: at, nodeNorm: nodeNorm, hostNorm: hostNorm,
			event: TimelineEvent{
				ID: id, Timestamp: at.Format(time.RFC3339), Kind: KindExecution, Severity: sev,
				HostID: hostID, Hostname: hostname,
				Title:  firstNonEmpty(strings.TrimSpace(rec.Title), strings.TrimSpace(rec.TaskID), "Queue execution"),
				Detail: firstNonEmpty(strings.TrimSpace(rec.Error), strings.TrimSpace(rec.Category)),
				Actor:  strings.TrimSpace(rec.Actor), Source: strings.TrimSpace(rec.Category), Status: status,
			},
		})
	}
	return out
}

func parseMaintenance(windows []maintenance.Window, now time.Time, hostsByID map[string]hostcache.NodeRecord) []parsedMaintenance {
	out := make([]parsedMaintenance, 0, len(windows)*2)
	for _, w := range windows {
		hostID := strings.TrimSpace(w.HostID)
		if hostID == "" {
			continue
		}
		wid := firstNonEmpty(strings.TrimSpace(w.ID), shortHash(hostID, w.StartsAt.UTC().Format(time.RFC3339), w.EndsAt.UTC().Format(time.RFC3339), w.Reason))
		hostname := ""
		if h, ok := hostsByID[hostID]; ok {
			hostname = firstNonEmpty(h.Name, h.ShortName)
		}
		reason := strings.TrimSpace(w.Reason)
		for _, ep := range []struct {
			at                  time.Time
			suffix, title, stat string
		}{
			{w.StartsAt, "start", "Maintenance window started", "started"},
			{w.EndsAt, "end", "Maintenance window ended", "ended"},
		} {
			if ep.at.IsZero() || ep.at.UTC().After(now) {
				continue
			}
			at := ep.at.UTC()
			out = append(out, parsedMaintenance{
				hostID: hostID, at: at,
				event: TimelineEvent{
					ID: "maint:" + wid + ":" + ep.suffix, Timestamp: at.Format(time.RFC3339),
					Kind: KindMaintenance, Severity: SeverityInfo, HostID: hostID, Hostname: hostname,
					Title: ep.title, Detail: reason, Source: "maintenance", Status: ep.stat,
				},
			})
		}
	}
	return out
}

func parseAudits(entries []auditapi.Entry, now time.Time, hostsByID map[string]hostcache.NodeRecord) []parsedAudit {
	out := make([]parsedAudit, 0, len(entries))
	for _, e := range entries {
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			continue
		}
		at = at.UTC()
		if at.After(now) {
			continue
		}
		sev := SeverityInfo
		if e.Status >= 400 {
			sev = SeverityWarning
		}
		id := fmt.Sprintf("audit:%d", e.ID)
		if e.ID <= 0 {
			id = "audit:h:" + shortHash(at.Format(time.RFC3339), e.Actor, e.Method, e.Path, strconv.Itoa(e.Status))
		}
		hostID, hostname := extractAuditHostID(e.Path), ""
		if h, ok := hostsByID[hostID]; hostID != "" && ok {
			hostname = firstNonEmpty(h.Name, h.ShortName)
		}
		title := firstNonEmpty(strings.TrimSpace(strings.ToUpper(strings.TrimSpace(e.Method))+" "+e.Path), "API audit event")
		out = append(out, parsedAudit{
			path: e.Path, at: at,
			event: TimelineEvent{
				ID: id, Timestamp: at.Format(time.RFC3339), Kind: KindAudit, Severity: sev,
				HostID: hostID, Hostname: hostname, Title: title,
				Detail: fmt.Sprintf("HTTP %d", e.Status), Actor: strings.TrimSpace(e.Actor),
				Source: "audit", Status: strconv.Itoa(e.Status),
			},
		})
	}
	return out
}

func indexHosts(hosts []hostcache.NodeRecord) (map[string]hostcache.NodeRecord, []hostcache.NodeRecord) {
	sorted := append([]hostcache.NodeRecord(nil), hosts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	byID := make(map[string]hostcache.NodeRecord, len(sorted))
	for _, h := range sorted {
		if h.ID != "" {
			byID[h.ID] = h
		}
	}
	return byID, sorted
}

func buildHostTokens(ep *episode, hostsByID map[string]hostcache.NodeRecord) (nodeTokens, hostTokens map[string]struct{}) {
	nodeTokens, hostTokens = make(map[string]struct{}, 4), make(map[string]struct{}, 5)
	addToken(nodeTokens, ep.hostID)
	addToken(nodeTokens, ep.hostname)
	if h, ok := hostsByID[ep.hostID]; ok {
		for _, v := range []string{h.ID, h.Name, h.ShortName} {
			addToken(nodeTokens, v)
		}
		for _, v := range []string{h.IP, h.TailscaleIP, h.TailscaleHost, h.Name} {
			addToken(hostTokens, v)
		}
	} else {
		addToken(hostTokens, ep.hostname)
	}
	return nodeTokens, hostTokens
}

func matchHostForExecution(nodeNorm, hostNorm string, sortedHosts []hostcache.NodeRecord) (hostcache.NodeRecord, bool) {
	for _, h := range sortedHosts {
		if nodeNorm != "" && (nodeNorm == normalizeToken(h.ID) || nodeNorm == normalizeToken(h.Name) || nodeNorm == normalizeToken(h.ShortName)) {
			return h, true
		}
		if hostNorm != "" && (hostNorm == normalizeToken(h.IP) || hostNorm == normalizeToken(h.TailscaleIP) || hostNorm == normalizeToken(h.TailscaleHost) || hostNorm == normalizeToken(h.Name)) {
			return h, true
		}
	}
	return hostcache.NodeRecord{}, false
}

func executionMatchesTokens(ex parsedExecution, nodeTokens, hostTokens map[string]struct{}) bool {
	if _, ok := nodeTokens[ex.nodeNorm]; ex.nodeNorm != "" && ok {
		return true
	}
	_, ok := hostTokens[ex.hostNorm]
	return ex.hostNorm != "" && ok
}

var globalAuditPrefixes = []string{
	"/api/alerts/silences",
	"/api/alerts/acknowledgments",
	"/api/maintenance",
	"/api/queue/execute",
}

func auditMatchesHost(path, hostID string) bool {
	if hostID != "" && extractAuditHostID(path) == hostID {
		return true
	}
	for _, prefix := range globalAuditPrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func extractAuditHostID(path string) string {
	segs := strings.Split(path, "/")
	for i := 0; i < len(segs)-1; i++ {
		if segs[i] == "nodes" && segs[i+1] != "" {
			return segs[i+1]
		}
	}
	return ""
}

func computeIncidentTotals(incidents []Incident) IncidentTotals {
	totals := IncidentTotals{Total: len(incidents)}
	for _, inc := range incidents {
		if inc.Status == StatusOpen {
			totals.Open++
		} else {
			totals.Resolved++
		}
		switch inc.Severity {
		case SeverityCritical:
			totals.Critical++
		case SeverityWarning:
			totals.Warning++
		}
	}
	return totals
}

func shortHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func validateOptions(opts Options) error {
	if opts.Now.IsZero() {
		return fmt.Errorf("incidentapi: Now must be set")
	}
	if opts.Since.After(opts.Now) {
		return fmt.Errorf("incidentapi: Since must not be after Now")
	}
	return nil
}

func effectiveLimit(limit int) int {
	if limit <= 0 {
		return DefaultLimit
	}
	if limit > MaxLimit {
		return MaxLimit
	}
	return limit
}

func normalizeSeverity(v string) string {
	switch normalizeToken(v) {
	case SeverityCritical:
		return SeverityCritical
	case SeverityWarning:
		return SeverityWarning
	default:
		return SeverityInfo
	}
}

func severityRank(severity string) int {
	switch severity {
	case SeverityCritical:
		return 0
	case SeverityWarning:
		return 1
	default:
		return 2
	}
}

func normalizeToken(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

func addToken(dst map[string]struct{}, v string) {
	if t := normalizeToken(v); t != "" {
		dst[t] = struct{}{}
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
