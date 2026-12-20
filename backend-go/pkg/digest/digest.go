// Package digest builds a deterministic weekly digest of what changed, what
// is aging and what needs attention across the fleet, renders it as Markdown
// and serves a read-only preview over HTTP.
//
// The builder is pure: it takes plain values (hosts, alert transitions, queue
// tasks) and a fixed clock (Options.Now), performs no I/O and reads no clock,
// so the same inputs in any order always produce a deep-equal Report.
package digest

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultMaxItems is the effective list cap when Options.MaxItems is not
	// positive; MaxItemsCap is the hard ceiling.
	DefaultMaxItems = 20
	MaxItemsCap     = 100

	// staleAfter is the age past which a host is listed as stale.
	staleAfter = 7 * 24 * time.Hour
	// stuckAfter is the age past which an active task is listed as stuck.
	stuckAfter = 24 * time.Hour

	// taskStartLayout is how ansqueue/runner.go writes Task.StartTime: a
	// local wall clock with one-second resolution.
	taskStartLayout = "2006-01-02 15:04:05"
)

// Alert transitions, normalized.
const (
	transitionFired    = "fired"
	transitionResolved = "resolved"
	transitionUnknown  = "unknown"
)

// Severities, normalized. severityOrder is the fixed rendering order.
const (
	severityCritical = "critical"
	severityWarning  = "warning"
	severityInfo     = "info"
	severityUnknown  = "unknown"
)

var severityOrder = []string{severityCritical, severityWarning, severityInfo, severityUnknown}

// Task statuses, normalized.
const (
	taskQueued    = "queued"
	taskPending   = "pending"
	taskRunning   = "running"
	taskCompleted = "completed"
	taskFailed    = "failed"
	taskUnknown   = "unknown"
)

// Attention entry kinds.
const (
	AttentionHost   = "host"
	AttentionAlert  = "alert"
	AttentionStuck  = "stuck"
	AttentionFailed = "failed"
)

// Options configures one digest build. Now is required (the builder reads no
// clock) and Since must not be after Now. MaxItems caps every list: values
// <= 0 mean DefaultMaxItems, values above MaxItemsCap are capped.
type Options struct {
	Since    time.Time
	Now      time.Time
	MaxItems int
}

// Host is the host-cache view the digest needs. UpdatedAt is Unix
// milliseconds, as written by hostcache (nowMS).
type Host struct {
	ID        string
	Name      string
	Status    string
	UpdatedAt int64
}

// AlertEvent is one persisted alert transition (the fields of
// alertsapi.HistoryEntry the digest uses). RecordedAt is RFC3339.
type AlertEvent struct {
	ID         int64
	RecordedAt string
	Transition string
	HostID     string
	Hostname   string
	Severity   string
	Kind       string
	Source     string
	Message    string
}

// Task is the queue-task view the digest needs. StartTime is the local wall
// clock written by the queue runner and UpdatedAt is Unix milliseconds.
type Task struct {
	ID          string
	StartTime   string
	Status      string
	Description string
	NodeTarget  string
	UpdatedAt   int64
}

// Report is one built digest. Every slice is non-nil and every count is
// always present, so the JSON shape is stable for an empty fleet too.
type Report struct {
	GeneratedAt     string      `json:"generatedAt"`
	Since           string      `json:"since"`
	WindowHours     int         `json:"windowHours"`
	MaxItems        int         `json:"maxItems"`
	SkippedAlerts   int         `json:"skippedAlerts"`
	SkippedTasks    int         `json:"skippedTasks"`
	Alerts          Alerts      `json:"alerts"`
	Hosts           Hosts       `json:"hosts"`
	Tasks           Tasks       `json:"tasks"`
	Attention       []Attention `json:"attention"`
	HiddenAttention int         `json:"hiddenAttention"`
}

// Alerts summarizes alert transitions. Fired and Resolved count window
// events; Firing is reconstructed from the whole supplied history; BySeverity
// counts window events and always has the four severity keys.
type Alerts struct {
	Fired      int            `json:"fired"`
	Resolved   int            `json:"resolved"`
	Firing     int            `json:"firing"`
	BySeverity map[string]int `json:"bySeverity"`
	Top        []TopAlert     `json:"top"`
}

// TopAlert is one window event, newest first.
type TopAlert struct {
	RecordedAt string `json:"recordedAt"`
	Hostname   string `json:"hostname"`
	Severity   string `json:"severity"`
	Kind       string `json:"kind"`
	Transition string `json:"transition"`
	Source     string `json:"source"`
	Message    string `json:"message"`
}

// Hosts summarizes the host cache.
type Hosts struct {
	Total     int         `json:"total"`
	Online    int         `json:"online"`
	NotOnline int         `json:"notOnline"`
	Stale     []StaleHost `json:"stale"`
}

// StaleHost is a host whose cache entry is older than staleAfter.
type StaleHost struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	UpdatedAt string `json:"updatedAt"`
}

// Tasks summarizes queue tasks.
type Tasks struct {
	Running        int         `json:"running"`
	Failed         int         `json:"failed"`
	FailedInWindow int         `json:"failedInWindow"`
	Stuck          []StuckTask `json:"stuck"`
}

// StuckTask is an active task started more than stuckAfter ago.
type StuckTask struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	NodeTarget  string `json:"nodeTarget"`
	Status      string `json:"status"`
	StartedAt   string `json:"startedAt"`
}

// Attention is one item a human should look at. Ref is stable across builds:
// a host ID, "<alert kind>:<host ID>:<source>" or a task ID.
type Attention struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Host     string `json:"host"`
	Message  string `json:"message"`
	Ref      string `json:"ref"`
}

// alertEvent is a parsed, normalized AlertEvent.
type alertEvent struct {
	AlertEvent
	at         time.Time
	transition string
	severity   string
}

// staleHost keeps the parsed age for sorting.
type staleHost struct {
	Host
	at time.Time
}

// stuckTask keeps the parsed start for sorting.
type stuckTask struct {
	task Task
	at   time.Time
}

// Build assembles the digest. It is pure and deterministic: lists are fully
// ordered (see the per-list comments below) and map iteration is always
// followed by a total sort.
func Build(hosts []Host, alerts []AlertEvent, tasks []Task, opts Options) (Report, error) {
	if opts.Now.IsZero() {
		return Report{}, fmt.Errorf("digest: Now must be set, got %q", opts.Now.Format(time.RFC3339))
	}
	if opts.Since.After(opts.Now) {
		return Report{}, fmt.Errorf("digest: Since %q must not be after Now %q",
			opts.Since.Format(time.RFC3339), opts.Now.Format(time.RFC3339))
	}

	limit := effectiveMaxItems(opts.MaxItems)
	report := Report{
		GeneratedAt: opts.Now.UTC().Format(time.RFC3339),
		Since:       opts.Since.UTC().Format(time.RFC3339),
		// Whole hours of the window, truncated.
		WindowHours: int(opts.Now.Sub(opts.Since) / time.Hour),
		MaxItems:    limit,
		Alerts: Alerts{
			BySeverity: map[string]int{
				severityCritical: 0, severityWarning: 0, severityInfo: 0, severityUnknown: 0,
			},
			Top: []TopAlert{},
		},
		Hosts:     Hosts{Stale: []StaleHost{}},
		Tasks:     Tasks{Stuck: []StuckTask{}},
		Attention: []Attention{},
	}

	// --- Alerts -----------------------------------------------------------
	parsed := make([]alertEvent, 0, len(alerts))
	for _, a := range alerts {
		at, err := time.Parse(time.RFC3339, a.RecordedAt)
		if err != nil {
			// A malformed timestamp is counted and otherwise ignored; it
			// never participates in the window or the firing state.
			report.SkippedAlerts++
			continue
		}
		parsed = append(parsed, alertEvent{
			AlertEvent: a,
			at:         at,
			transition: normalizeTransition(a.Transition),
			severity:   normalizeSeverity(a.Severity),
		})
	}

	window := make([]alertEvent, 0, len(parsed))
	for _, e := range parsed {
		// Window is [Since, Now], inclusive.
		if e.at.Before(opts.Since) || e.at.After(opts.Now) {
			continue
		}
		window = append(window, e)
		switch e.transition {
		case transitionFired:
			report.Alerts.Fired++
		case transitionResolved:
			report.Alerts.Resolved++
		}
		report.Alerts.BySeverity[e.severity]++
	}

	// Top: newest first, tie by higher ID (history IDs are unique).
	sort.Slice(window, func(i, j int) bool {
		if !window[i].at.Equal(window[j].at) {
			return window[i].at.After(window[j].at)
		}
		return window[i].ID > window[j].ID
	})
	for _, e := range window {
		if len(report.Alerts.Top) >= limit {
			break
		}
		report.Alerts.Top = append(report.Alerts.Top, TopAlert{
			RecordedAt: e.at.UTC().Format(time.RFC3339),
			Hostname:   e.Hostname,
			Severity:   e.severity,
			Kind:       e.Kind,
			Transition: e.transition,
			Source:     e.Source,
			Message:    e.Message,
		})
	}

	// Currently firing: group the whole supplied history by
	// (HostID, Kind, Source), keep the latest event per group (tie: higher
	// ID) and count groups whose latest transition is "fired". This is only
	// as complete as the caller's history window: List(limit) may have
	// dropped older transitions, so an unresolved alert older than the
	// fetched history cannot be reconstructed here.
	type groupKey struct{ hostID, kind, source string }
	groups := make(map[groupKey]alertEvent)
	for _, e := range parsed {
		key := groupKey{e.HostID, e.Kind, e.Source}
		current, ok := groups[key]
		if !ok || e.at.After(current.at) || (e.at.Equal(current.at) && e.ID > current.ID) {
			groups[key] = e
		}
	}
	firing := make([]alertEvent, 0, len(groups))
	for _, e := range groups {
		if e.transition == transitionFired {
			firing = append(firing, e)
		}
	}
	report.Alerts.Firing = len(firing)
	// Fixed order: severity rank (critical then warning then the rest),
	// hostname, kind, source, host ID.
	sort.Slice(firing, func(i, j int) bool {
		a, b := firing[i], firing[j]
		if ra, rb := severityRank(a.severity), severityRank(b.severity); ra != rb {
			return ra < rb
		}
		if a.Hostname != b.Hostname {
			return a.Hostname < b.Hostname
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.HostID < b.HostID
	})

	// --- Hosts ------------------------------------------------------------
	report.Hosts.Total = len(hosts)
	staleCutoff := opts.Now.Add(-staleAfter)
	stale := make([]staleHost, 0)
	for _, h := range hosts {
		if h.Status == "online" {
			report.Hosts.Online++
		} else {
			report.Hosts.NotOnline++
		}
		at := time.UnixMilli(h.UpdatedAt)
		// Strictly older than the cutoff: exactly 7 days is not stale.
		if at.Before(staleCutoff) {
			stale = append(stale, staleHost{Host: h, at: at})
		}
	}
	// Oldest first, tie by ID.
	sort.Slice(stale, func(i, j int) bool {
		if !stale[i].at.Equal(stale[j].at) {
			return stale[i].at.Before(stale[j].at)
		}
		return stale[i].ID < stale[j].ID
	})
	for _, h := range stale {
		if len(report.Hosts.Stale) >= limit {
			break
		}
		report.Hosts.Stale = append(report.Hosts.Stale, StaleHost{
			ID:        h.ID,
			Name:      h.Name,
			Status:    h.Status,
			UpdatedAt: h.at.UTC().Format(time.RFC3339),
		})
	}

	// --- Tasks ------------------------------------------------------------
	stuck := make([]stuckTask, 0)
	failedInWindow := make([]Task, 0)
	stuckCutoff := opts.Now.Add(-stuckAfter)
	for _, t := range tasks {
		switch status := normalizeTaskStatus(t.Status); status {
		case taskRunning:
			report.Tasks.Running++
		case taskFailed:
			report.Tasks.Failed++
			updated := time.UnixMilli(t.UpdatedAt)
			// Window is [Since, Now], inclusive, compared as instants.
			if !updated.Before(opts.Since) && !updated.After(opts.Now) {
				report.Tasks.FailedInWindow++
				failedInWindow = append(failedInWindow, t)
			}
		}
		status := normalizeTaskStatus(t.Status)
		if status != taskQueued && status != taskPending && status != taskRunning {
			continue
		}
		started, err := time.ParseInLocation(taskStartLayout, t.StartTime, time.Local)
		if err != nil {
			// An active task with an unreadable start is not stuck; it is
			// counted so the gap is visible instead of silently dropped.
			report.SkippedTasks++
			continue
		}
		// Strictly older than the cutoff: exactly 24 hours is not stuck.
		if started.Before(stuckCutoff) {
			stuck = append(stuck, stuckTask{task: t, at: started})
		}
	}
	// Oldest first, tie by ID.
	sort.Slice(stuck, func(i, j int) bool {
		if !stuck[i].at.Equal(stuck[j].at) {
			return stuck[i].at.Before(stuck[j].at)
		}
		return stuck[i].task.ID < stuck[j].task.ID
	})
	for _, s := range stuck {
		if len(report.Tasks.Stuck) >= limit {
			break
		}
		report.Tasks.Stuck = append(report.Tasks.Stuck, StuckTask{
			ID:          s.task.ID,
			Description: s.task.Description,
			NodeTarget:  s.task.NodeTarget,
			Status:      normalizeTaskStatus(s.task.Status),
			StartedAt:   s.at.UTC().Format(time.RFC3339),
		})
	}

	// --- Attention --------------------------------------------------------
	// Fixed order: non-online hosts, firing critical alerts, firing warning
	// alerts, stuck tasks, failed tasks in the window.
	attention := make([]Attention, 0)
	notOnline := make([]Host, 0)
	for _, h := range hosts {
		if h.Status != "online" {
			notOnline = append(notOnline, h)
		}
	}
	// By name, tie by ID.
	sort.Slice(notOnline, func(i, j int) bool {
		if notOnline[i].Name != notOnline[j].Name {
			return notOnline[i].Name < notOnline[j].Name
		}
		return notOnline[i].ID < notOnline[j].ID
	})
	for _, h := range notOnline {
		status := h.Status
		if status == "" {
			status = "unknown"
		}
		attention = append(attention, Attention{
			Kind:     AttentionHost,
			Severity: severityWarning,
			Host:     h.Name,
			Message:  fmt.Sprintf("Host is %s", status),
			Ref:      h.ID,
		})
	}
	for _, e := range firing {
		if e.severity != severityCritical && e.severity != severityWarning {
			continue
		}
		attention = append(attention, Attention{
			Kind:     AttentionAlert,
			Severity: e.severity,
			Host:     e.Hostname,
			Message:  e.Message,
			Ref:      e.Kind + ":" + e.HostID + ":" + e.Source,
		})
	}
	for _, s := range stuck {
		// Every stuck task feeds attention, including the ones past the
		// MaxItems display cap, so hiddenAttention counts them.
		attention = append(attention, Attention{
			Kind:     AttentionStuck,
			Severity: severityWarning,
			Host:     s.task.NodeTarget,
			Message:  s.task.Description,
			Ref:      s.task.ID,
		})
	}
	// Newest first, tie by ID.
	sort.Slice(failedInWindow, func(i, j int) bool {
		if failedInWindow[i].UpdatedAt != failedInWindow[j].UpdatedAt {
			return failedInWindow[i].UpdatedAt > failedInWindow[j].UpdatedAt
		}
		return failedInWindow[i].ID < failedInWindow[j].ID
	})
	for _, t := range failedInWindow {
		attention = append(attention, Attention{
			Kind:     AttentionFailed,
			Severity: severityWarning,
			Host:     t.NodeTarget,
			Message:  t.Description,
			Ref:      t.ID,
		})
	}
	if len(attention) > limit {
		report.HiddenAttention = len(attention) - limit
		attention = attention[:limit]
	}
	report.Attention = attention

	return report, nil
}

// effectiveMaxItems applies the default and the cap.
func effectiveMaxItems(max int) int {
	if max <= 0 {
		return DefaultMaxItems
	}
	if max > MaxItemsCap {
		return MaxItemsCap
	}
	return max
}

func normalizeTransition(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case transitionFired:
		return transitionFired
	case transitionResolved:
		return transitionResolved
	default:
		return transitionUnknown
	}
}

func normalizeSeverity(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case severityCritical:
		return severityCritical
	case severityWarning:
		return severityWarning
	case severityInfo:
		return severityInfo
	default:
		return severityUnknown
	}
}

func normalizeTaskStatus(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case taskQueued:
		return taskQueued
	case taskPending:
		return taskPending
	case taskRunning:
		return taskRunning
	case taskCompleted:
		return taskCompleted
	case taskFailed:
		return taskFailed
	default:
		return taskUnknown
	}
}

// severityRank is the fixed severity order used by every sorted output.
func severityRank(severity string) int {
	switch severity {
	case severityCritical:
		return 0
	case severityWarning:
		return 1
	case severityInfo:
		return 2
	default:
		return 3
	}
}
