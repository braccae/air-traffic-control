// Package alertnotify pushes alert transitions to a webhook.
//
// It is read-only with respect to hosts: it only takes snapshots of the alert
// state the daemon has already evaluated from its host cache and POSTs the
// difference to one configured webhook. It never probes a host, opens SSH,
// runs a command or writes to SQLite. The only side effect is the outbound
// HTTP POST.
package alertnotify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
)

const (
	// DefaultInterval is the snapshot cadence when Interval is unset.
	DefaultInterval = time.Minute
	// DefaultCooldown is the minimum gap between reminders for an unchanged
	// active alert when Cooldown is unset and Reminders is enabled.
	DefaultCooldown = 6 * time.Hour
	// DefaultTimeout bounds one webhook POST when Timeout is unset.
	DefaultTimeout = 10 * time.Second

	// DefaultMaxAlerts caps the alert entries carried by one payload. Further
	// transitions stay pending and go out on later ticks.
	DefaultMaxAlerts = 20
	// DefaultMaxTextRunes caps the human readable text field.
	DefaultMaxTextRunes = 2000

	// responseReadLimit bounds how much of a webhook response is drained so a
	// chatty endpoint cannot make the notifier read forever.
	responseReadLimit = 4 << 10

	// errorLogEvery rate-limits repeated error logs.
	errorLogEvery = 5 * time.Minute
)

// Source produces evaluated alert snapshots. *alertsapi.API implements it.
type Source interface {
	Snapshot(ctx context.Context) (alertsapi.Result, error)
}

// Payload is the JSON body POSTed to the webhook. Text makes it render in chat
// webhooks (Slack incoming webhooks and friends); Active and Resolved carry
// the same transitions in structured form and Totals is the current snapshot
// aggregate.
type Payload struct {
	Text     string            `json:"text"`
	Active   []alertsapi.Alert `json:"active"`
	Resolved []alertsapi.Alert `json:"resolved"`
	Totals   alertsapi.Totals  `json:"totals"`
}

// Outcome describes one RunOnce tick.
type Outcome struct {
	// Delivered is true when the webhook accepted a payload.
	Delivered bool
	// Active and Resolved count the transitions delivered in this tick.
	Active   int
	Resolved int
	// Pending is the number of transitions still waiting for delivery.
	Pending int
	// Err is the snapshot or delivery error, if any. It is never fatal: the
	// pending transitions stay queued for the next tick.
	Err error
}

// Notifier diffs consecutive alert snapshots and delivers the transitions to
// one webhook URL. Zero-valued optional fields fall back to defaults. A
// notifier without a webhook URL is disabled and does nothing.
type Notifier struct {
	// Source produces snapshots. Required.
	Source Source
	// WebhookURL receives one JSON POST per changed alert set. Empty disables
	// delivery.
	WebhookURL string
	// Interval is the Run tick cadence (default 1m).
	Interval time.Duration
	// Cooldown is the minimum gap between reminders for an unchanged active
	// alert when Reminders is enabled (default 6h).
	Cooldown time.Duration
	// Timeout bounds one webhook POST (default 10s).
	Timeout time.Duration
	// Client is the HTTP client used for delivery; its Timeout is set from
	// Timeout.
	Client *http.Client
	// Logger receives log lines. Nil uses the standard logger.
	Logger *log.Logger
	// Now is the clock, injectable for tests. Nil uses time.Now.
	Now func() time.Time
	// Reminders re-sends an unchanged active alert once per Cooldown. It is
	// off by default: an unchanged alert is never re-sent.
	Reminders bool

	mu         sync.Mutex
	known      map[alertKey]alertsapi.Alert
	pending    map[alertKey]pendingAlert
	lastSent   map[alertKey]time.Time
	lastTotals alertsapi.Totals
	lastErrLog time.Time
}

// alertKey is an alert's identity: one host resource and the rule that fired.
type alertKey struct {
	hostID string
	kind   string
	source string
}

func keyOf(alert alertsapi.Alert) alertKey {
	return alertKey{hostID: alert.HostID, kind: alert.Kind, source: alert.Source}
}

// pendingAlert is one transition waiting for delivery.
type pendingAlert struct {
	key      alertKey
	alert    alertsapi.Alert
	resolved bool
}

func (n *Notifier) interval() time.Duration {
	if n.Interval > 0 {
		return n.Interval
	}
	return DefaultInterval
}

func (n *Notifier) cooldown() time.Duration {
	if n.Cooldown > 0 {
		return n.Cooldown
	}
	return DefaultCooldown
}

func (n *Notifier) timeout() time.Duration {
	if n.Timeout > 0 {
		return n.Timeout
	}
	return DefaultTimeout
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) logf(format string, args ...any) {
	if n.Logger != nil {
		n.Logger.Printf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// Validate reports whether the notifier can deliver. It never echoes the
// configured URL, only why it was rejected, so a token in the query string can
// not leak into logs.
func (n *Notifier) Validate() error {
	if n == nil || n.Source == nil {
		return errors.New("no alert source configured")
	}
	raw := strings.TrimSpace(n.WebhookURL)
	if raw == "" {
		return errors.New("no webhook URL configured")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("webhook URL does not parse")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("webhook URL must use http or https")
	}
	if u.Host == "" {
		return errors.New("webhook URL has no host")
	}
	return nil
}

// Run delivers alert transitions until ctx is cancelled. It takes one
// snapshot immediately and then one per Interval. Snapshot and delivery
// errors are logged (rate-limited) and never stop the loop.
func (n *Notifier) Run(ctx context.Context) {
	if n == nil {
		return
	}
	if err := n.Validate(); err != nil {
		n.logf("alert notifier disabled: %v", err)
		return
	}
	if ctx.Err() != nil {
		return
	}

	ticker := time.NewTicker(n.interval())
	defer ticker.Stop()

	for {
		n.runOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce takes one snapshot, diffs it against the previous one and delivers
// any pending transitions. It is Run's tick without the ticker, so tests can
// drive it directly. A malformed source result is ignored entry by entry and
// never panics.
func (n *Notifier) RunOnce(ctx context.Context) Outcome {
	if n == nil {
		return Outcome{Err: errors.New("alert notifier is nil")}
	}
	if err := n.Validate(); err != nil {
		n.logf("alert notifier disabled: %v", err)
		return Outcome{Err: err}
	}
	return n.runOnce(ctx)
}

func (n *Notifier) runOnce(ctx context.Context) Outcome {
	n.mu.Lock()
	defer n.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return Outcome{Pending: len(n.pending), Err: err}
	}

	result, err := n.Source.Snapshot(ctx)
	if err != nil {
		n.logError("alert notifier: snapshot: %v", err)
		return Outcome{Pending: len(n.pending), Err: err}
	}
	n.diffLocked(result)
	n.lastTotals = result.Totals
	return n.deliverLocked(ctx)
}

// diffLocked folds one snapshot into the known state and queues transitions:
// new alerts, severity changes and disappearances. Unchanged alerts are never
// re-queued unless Reminders is enabled and Cooldown has elapsed. Malformed
// entries without any identity are skipped.
func (n *Notifier) diffLocked(result alertsapi.Result) {
	if n.known == nil {
		n.known = make(map[alertKey]alertsapi.Alert)
	}
	if n.pending == nil {
		n.pending = make(map[alertKey]pendingAlert)
	}
	if n.lastSent == nil {
		n.lastSent = make(map[alertKey]time.Time)
	}

	current := make(map[alertKey]alertsapi.Alert, len(result.Alerts))
	for _, alert := range result.Alerts {
		if strings.TrimSpace(alert.HostID) == "" && strings.TrimSpace(alert.Kind) == "" && strings.TrimSpace(alert.Source) == "" {
			continue
		}
		key := keyOf(alert)
		existing, ok := current[key]
		if !ok || severityRank(alert.Severity) < severityRank(existing.Severity) {
			current[key] = alert
		}
	}

	now := n.now()
	for key, alert := range current {
		previous, seen := n.known[key]
		switch {
		case !seen:
			n.pending[key] = pendingAlert{key: key, alert: alert}
		case previous.Severity != alert.Severity:
			n.pending[key] = pendingAlert{key: key, alert: alert}
		default:
			if pending, ok := n.pending[key]; ok && !pending.resolved {
				// Keep the queued transition's data fresh.
				pending.alert = alert
				n.pending[key] = pending
				continue
			}
			if n.Reminders {
				if last, sent := n.lastSent[key]; !sent || now.Sub(last) >= n.cooldown() {
					n.pending[key] = pendingAlert{key: key, alert: alert}
				}
			}
		}
	}

	for key, previous := range n.known {
		if _, ok := current[key]; ok {
			continue
		}
		if pending, ok := n.pending[key]; ok && !pending.resolved {
			// The active transition was never delivered: do not announce a
			// resolution the consumer has not seen the start of.
			if _, sentBefore := n.lastSent[key]; !sentBefore {
				delete(n.pending, key)
				continue
			}
		}
		n.pending[key] = pendingAlert{key: key, alert: previous, resolved: true}
	}

	n.known = current
}

// deliverLocked POSTs at most one payload and clears the transitions it
// carried only when the webhook accepted it.
func (n *Notifier) deliverLocked(ctx context.Context) Outcome {
	out := Outcome{Pending: len(n.pending)}
	if len(n.pending) == 0 {
		return out
	}

	batch := n.batchLocked()
	payload := n.payloadLocked(batch)
	if err := n.post(ctx, payload); err != nil {
		n.logError("alert notifier: delivery: %v", err)
		out.Err = err
		return out
	}

	now := n.now()
	for _, item := range batch {
		delete(n.pending, item.key)
		if item.resolved {
			delete(n.lastSent, item.key)
			out.Resolved++
			continue
		}
		n.lastSent[item.key] = now
		out.Active++
	}
	out.Delivered = true
	out.Pending = len(n.pending)
	return out
}

// batchLocked returns the deterministic, capped slice of pending transitions
// carried by the next payload. Active transitions go first, then resolved.
func (n *Notifier) batchLocked() []pendingAlert {
	items := make([]pendingAlert, 0, len(n.pending))
	for key, pending := range n.pending {
		items = append(items, pendingAlert{
			key:      key,
			alert:    pending.alert,
			resolved: pending.resolved,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.resolved != b.resolved {
			return !a.resolved
		}
		if ra, rb := severityRank(a.alert.Severity), severityRank(b.alert.Severity); ra != rb {
			return ra < rb
		}
		if a.key.hostID != b.key.hostID {
			return a.key.hostID < b.key.hostID
		}
		if a.key.kind != b.key.kind {
			return a.key.kind < b.key.kind
		}
		if a.key.source != b.key.source {
			return a.key.source < b.key.source
		}
		return a.alert.Message < b.alert.Message
	})
	if len(items) > DefaultMaxAlerts {
		items = items[:DefaultMaxAlerts]
	}
	return items
}

func (n *Notifier) payloadLocked(batch []pendingAlert) Payload {
	payload := Payload{
		Active:   []alertsapi.Alert{},
		Resolved: []alertsapi.Alert{},
		Totals:   n.lastTotals,
	}
	for _, item := range batch {
		if item.resolved {
			payload.Resolved = append(payload.Resolved, item.alert)
			continue
		}
		payload.Active = append(payload.Active, item.alert)
	}
	payload.Text = truncateText(renderText(payload), DefaultMaxTextRunes)
	return payload
}

// renderText builds the human readable summary delivered in Payload.Text.
func renderText(payload Payload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ATC alerts: %d active, %d resolved (critical %d, warning %d, hosts %d)",
		len(payload.Active), len(payload.Resolved),
		payload.Totals.Critical, payload.Totals.Warning, payload.Totals.Hosts)
	for _, alert := range payload.Active {
		fmt.Fprintf(&b, "\nACTIVE [%s] %s %s %s: %s",
			severityLabel(alert.Severity), alert.Hostname, alert.Kind, alert.Source, alert.Message)
	}
	for _, alert := range payload.Resolved {
		fmt.Fprintf(&b, "\nRESOLVED [%s] %s %s %s: %s",
			severityLabel(alert.Severity), alert.Hostname, alert.Kind, alert.Source, alert.Message)
	}
	return b.String()
}

func severityLabel(severity string) string {
	if severity == "" {
		return "unknown"
	}
	return severity
}

// truncateText cuts text to at most limit runes, ending with a marker so a
// reader can tell it was shortened.
func truncateText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	const suffix = "… (truncated)"
	keep := limit - len([]rune(suffix))
	if keep <= 0 {
		return string(runes[:limit])
	}
	return string(runes[:keep]) + suffix
}

// post delivers one payload. The response body is always closed and drained
// with a bounded read, on success and on failure alike.
func (n *Notifier) post(ctx context.Context, payload Payload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return sanitizeURLError("webhook request could not be built", err)
	}
	req.Header.Set("Content-Type", "application/json")

	client := n.Client
	if client == nil {
		client = &http.Client{}
	}
	if timeout := n.timeout(); client.Timeout != timeout {
		copied := *client
		copied.Timeout = timeout
		client = &copied
	}

	resp, err := client.Do(req)
	if err != nil {
		return sanitizeURLError("webhook request failed", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, responseReadLimit))
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		return fmt.Errorf("webhook returned %s", resp.Status)
	}
	return nil
}

// sanitizeURLError strips the request URL from net/http errors. *url.Error
// embeds the full URL - path and query string included - so a webhook token
// must never reach the log through it.
func sanitizeURLError(prefix string, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s: %w", prefix, urlErr.Err)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

// logError logs an error at most once per errorLogEvery so a broken webhook or
// source cannot spam the log every tick.
func (n *Notifier) logError(format string, args ...any) {
	now := n.now()
	if !n.lastErrLog.IsZero() && now.Sub(n.lastErrLog) < errorLogEvery {
		return
	}
	n.lastErrLog = now
	n.logf(format, args...)
}

// severityRank orders severities like the alerts API: critical first, then
// warning, then anything unknown.
func severityRank(severity string) int {
	switch severity {
	case alertsapi.SeverityCritical:
		return 0
	case alertsapi.SeverityWarning:
		return 1
	default:
		return 2
	}
}
