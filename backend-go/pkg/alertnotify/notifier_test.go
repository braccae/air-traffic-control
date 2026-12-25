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
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

type sourceFunc func(context.Context) (alertsapi.Result, error)

func (f sourceFunc) Snapshot(ctx context.Context) (alertsapi.Result, error) {
	return f(ctx)
}

// fakeSource is a controllable Source: Snapshot returns the current result or
// error and counts calls.
type fakeSource struct {
	mu     sync.Mutex
	calls  int
	result alertsapi.Result
	err    error
}

func (f *fakeSource) Snapshot(context.Context) (alertsapi.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.result, f.err
}

func (f *fakeSource) set(result alertsapi.Result, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.result = result
	f.err = err
}

func (f *fakeSource) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// webhook records the requests a notifier delivers and can fail the first N
// of them.
type webhook struct {
	srv      *httptest.Server
	mu       sync.Mutex
	bodies   [][]byte
	payloads []Payload
	headers  []http.Header
	failures int
	status   int
}

func newWebhook(t *testing.T) *webhook {
	t.Helper()
	w := &webhook{status: http.StatusOK}
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		w.mu.Lock()
		w.bodies = append(w.bodies, body)
		w.headers = append(w.headers, r.Header.Clone())
		var payload Payload
		if err := json.Unmarshal(body, &payload); err == nil {
			w.payloads = append(w.payloads, payload)
		}
		status := w.status
		if w.failures > 0 {
			w.failures--
			status = http.StatusInternalServerError
		}
		w.mu.Unlock()
		rw.WriteHeader(status)
	}))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *webhook) url() string { return w.srv.URL }

func (w *webhook) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.bodies)
}

func (w *webhook) failNext(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failures = n
}

func (w *webhook) setStatus(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status = status
}

func (w *webhook) lastPayload(t *testing.T) Payload {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.payloads) == 0 {
		t.Fatal("no payload delivered")
	}
	return w.payloads[len(w.payloads)-1]
}

func (w *webhook) lastBody(t *testing.T) []byte {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.bodies) == 0 {
		t.Fatal("no request body delivered")
	}
	return w.bodies[len(w.bodies)-1]
}

func alert(hostID, hostname, severity, kind, source, message string) alertsapi.Alert {
	return alertsapi.Alert{
		HostID:   hostID,
		Hostname: hostname,
		Severity: severity,
		Kind:     kind,
		Source:   source,
		Message:  message,
	}
}

// resultOf builds a snapshot with the totals the alerts API would compute.
func resultOf(alerts ...alertsapi.Alert) alertsapi.Result {
	totals := alertsapi.Totals{}
	hosts := map[string]struct{}{}
	for _, a := range alerts {
		if a.Severity == alertsapi.SeverityCritical {
			totals.Critical++
		} else {
			totals.Warning++
		}
		hosts[a.HostID] = struct{}{}
	}
	totals.Hosts = len(hosts)
	return alertsapi.Result{Alerts: alerts, Totals: totals, Warnings: []string{}}
}

// newNotifier wires a notifier to a source and URL with a captured logger.
func newNotifier(src Source, url string, buf *bytes.Buffer) *Notifier {
	return &Notifier{
		Source:     src,
		WebhookURL: url,
		Interval:   time.Hour,
		Logger:     log.New(buf, "", 0),
	}
}

// clock is a manually advanced clock for cooldown tests.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock {
	return &clock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// ---------------------------------------------------------------------------
// configuration
// ---------------------------------------------------------------------------

func TestDisabledWithoutWebhookURL(t *testing.T) {
	src := &fakeSource{}
	var logs bytes.Buffer
	n := newNotifier(src, "", &logs)

	out := n.RunOnce(context.Background())
	if out.Err == nil {
		t.Fatal("expected an error outcome when no URL is configured")
	}
	if src.callCount() != 0 {
		t.Fatalf("source called %d times, want 0", src.callCount())
	}
	if !strings.Contains(logs.String(), "disabled") {
		t.Fatalf("expected a disabled log line, got %q", logs.String())
	}

	done := make(chan struct{})
	go func() {
		n.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return for a disabled notifier")
	}
}

func TestInvalidWebhookURLIsDisabled(t *testing.T) {
	cases := []string{
		"not a url",
		"://missing-scheme",
		"ftp://example.com/hook",
		"http://",
		"https:///no-host",
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			hook := newWebhook(t)
			src := &fakeSource{result: resultOf(alert("h1", "host-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
			var logs bytes.Buffer
			n := newNotifier(src, raw, &logs)

			out := n.RunOnce(context.Background())
			if out.Err == nil {
				t.Fatal("expected an error outcome for an invalid URL")
			}
			if src.callCount() != 0 {
				t.Fatalf("source called %d times, want 0", src.callCount())
			}
			if hook.count() != 0 {
				t.Fatalf("webhook received %d requests, want 0", hook.count())
			}
			if !strings.Contains(logs.String(), "disabled") {
				t.Fatalf("expected a disabled log line, got %q", logs.String())
			}
			if strings.Contains(logs.String(), raw) && strings.Contains(raw, "://") {
				t.Fatalf("log leaked the configured URL: %q", logs.String())
			}
		})
	}
}

func TestNilNotifier(t *testing.T) {
	var n *Notifier
	if err := n.Validate(); err == nil {
		t.Fatal("expected Validate to fail on a nil notifier")
	}
	n.Run(context.Background())
	if out := n.RunOnce(context.Background()); out.Err == nil {
		t.Fatal("expected RunOnce to fail on a nil notifier")
	}
}

// TestDefaultLogger exercises the nil Logger fallback without polluting the
// test output.
func TestDefaultLogger(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })

	n := &Notifier{Source: &fakeSource{}}
	if out := n.RunOnce(context.Background()); out.Err == nil {
		t.Fatal("expected an error outcome when no URL is configured")
	}
	if !strings.Contains(buf.String(), "disabled") {
		t.Fatalf("expected a disabled log line, got %q", buf.String())
	}
}

// ---------------------------------------------------------------------------
// diffing and delivery
// ---------------------------------------------------------------------------

func TestFirstSnapshotDeliversActiveAlerts(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(
		alert("h1", "pve-1", alertsapi.SeverityCritical, "pool_usage", "tank", "pool tank is 96.0% full"),
		alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "mount / is 91.0% full"),
	)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	out := n.RunOnce(context.Background())
	if out.Err != nil {
		t.Fatalf("RunOnce: %v", out.Err)
	}
	if !out.Delivered || out.Active != 2 || out.Resolved != 0 || out.Pending != 0 {
		t.Fatalf("outcome = %+v, want 2 active delivered", out)
	}

	payload := hook.lastPayload(t)
	if len(payload.Active) != 2 || len(payload.Resolved) != 0 {
		t.Fatalf("payload active=%d resolved=%d, want 2/0", len(payload.Active), len(payload.Resolved))
	}
	if payload.Totals.Critical != 1 || payload.Totals.Warning != 1 || payload.Totals.Hosts != 1 {
		t.Fatalf("totals = %+v", payload.Totals)
	}
	if payload.Text == "" || !strings.Contains(payload.Text, "ACTIVE") {
		t.Fatalf("text = %q, want a human readable active section", payload.Text)
	}
}

func TestUnchangedSnapshotSendsNothing(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err != nil || !out.Delivered {
		t.Fatalf("first tick = %+v", out)
	}
	before := hook.count()

	out := n.RunOnce(context.Background())
	if out.Err != nil {
		t.Fatalf("second tick: %v", out.Err)
	}
	if out.Delivered || out.Active != 0 || out.Resolved != 0 {
		t.Fatalf("second tick = %+v, want nothing delivered", out)
	}
	if hook.count() != before {
		t.Fatalf("webhook received %d requests after an unchanged snapshot, want %d", hook.count(), before)
	}
}

func TestEmptyFirstSnapshotSendsNothing(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf()}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered {
		t.Fatalf("outcome = %+v, want a silent tick", out)
	}
	if hook.count() != 0 {
		t.Fatalf("webhook received %d requests, want 0", hook.count())
	}
}

func TestNewAndResolvedAlertsDelivered(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(
		alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"),
		alert("h2", "pve-2", alertsapi.SeverityCritical, "pool_usage", "tank", "full"),
	)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 2 {
		t.Fatalf("first tick = %+v", out)
	}

	// h1 disappears, h3 appears, h2 is unchanged.
	src.set(resultOf(
		alert("h2", "pve-2", alertsapi.SeverityCritical, "pool_usage", "tank", "full"),
		alert("h3", "pve-3", alertsapi.SeverityWarning, "ups_on_battery", "ups0", "on battery"),
	), nil)

	out := n.RunOnce(context.Background())
	if out.Err != nil {
		t.Fatalf("second tick: %v", out.Err)
	}
	if !out.Delivered || out.Active != 1 || out.Resolved != 1 {
		t.Fatalf("second tick = %+v, want 1 active and 1 resolved", out)
	}

	payload := hook.lastPayload(t)
	if len(payload.Active) != 1 || payload.Active[0].HostID != "h3" {
		t.Fatalf("active = %+v, want only h3", payload.Active)
	}
	if len(payload.Resolved) != 1 || payload.Resolved[0].HostID != "h1" {
		t.Fatalf("resolved = %+v, want only h1", payload.Resolved)
	}
	if !strings.Contains(payload.Text, "RESOLVED") {
		t.Fatalf("text = %q, want a resolved section", payload.Text)
	}
}

func TestSeverityChangeIsTransition(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "91%"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}

	src.set(resultOf(alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", "96%")), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 {
		t.Fatalf("severity change tick = %+v, want one active delivery", out)
	}
	payload := hook.lastPayload(t)
	if len(payload.Active) != 1 || payload.Active[0].Severity != alertsapi.SeverityCritical {
		t.Fatalf("active = %+v, want the critical severity", payload.Active)
	}
}

func TestCooldownSuppressesReminders(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	clk := newClock()
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now
	n.Cooldown = time.Hour
	n.Reminders = true

	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}

	clk.advance(30 * time.Minute)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("reminder delivered before cooldown: %+v", out)
	}

	clk.advance(31 * time.Minute) // 61m since the first delivery
	if out := n.RunOnce(context.Background()); !out.Delivered || out.Active != 1 {
		t.Fatalf("reminder not delivered after cooldown: %+v", out)
	}

	clk.advance(time.Minute)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("second reminder delivered inside cooldown: %+v", out)
	}
}

func TestRemindersOffByDefault(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	clk := newClock()
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now

	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}
	clk.advance(48 * time.Hour)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("unchanged alert re-sent without Reminders: %+v", out)
	}
}

func TestReminderDefaultCooldown(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	clk := newClock()
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now
	n.Reminders = true // Cooldown unset: 6h default

	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}
	clk.advance(5 * time.Hour)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("reminder delivered before the default 6h cooldown: %+v", out)
	}
	clk.advance(2 * time.Hour)
	if out := n.RunOnce(context.Background()); !out.Delivered {
		t.Fatalf("reminder not delivered after the default cooldown: %+v", out)
	}
}

func TestNon2xxKeepsPendingAndRetries(t *testing.T) {
	hook := newWebhook(t)
	hook.failNext(1)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	out := n.RunOnce(context.Background())
	if out.Err == nil {
		t.Fatal("expected the 500 response to be reported")
	}
	if out.Delivered || out.Pending != 1 {
		t.Fatalf("failed tick = %+v, want one pending", out)
	}

	// The same unchanged snapshot must retry the pending transition.
	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 || out.Pending != 0 {
		t.Fatalf("retry tick = %+v, want the pending active alert delivered", out)
	}
	if hook.count() != 2 {
		t.Fatalf("webhook received %d requests, want 2", hook.count())
	}
}

func TestPersistentNon2xxDoesNotStopLoop(t *testing.T) {
	hook := newWebhook(t)
	hook.setStatus(http.StatusBadGateway)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	for i := 0; i < 3; i++ {
		if out := n.RunOnce(context.Background()); out.Err == nil || out.Pending != 1 {
			t.Fatalf("tick %d = %+v, want a pending error", i, out)
		}
	}
	if src.callCount() != 3 {
		t.Fatalf("source called %d times, want 3", src.callCount())
	}
}

func TestNetworkErrorKeepsPendingAndRetries(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	// A transport that always fails simulates an unreachable webhook.
	n.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})}

	out := n.RunOnce(context.Background())
	if out.Err == nil || out.Pending != 1 {
		t.Fatalf("network error tick = %+v, want one pending", out)
	}
	if hook.count() != 0 {
		t.Fatalf("webhook received %d requests, want 0", hook.count())
	}

	// Once the network recovers the pending transition goes out.
	n.Client = hook.srv.Client()
	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 {
		t.Fatalf("recovered tick = %+v", out)
	}
}

func TestRequestTimeout(t *testing.T) {
	var slow atomic.Bool
	slow.Store(true)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			<-release // hold the response until the test releases the handler
		}
		rw.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, srv.URL, &logs)
	n.Timeout = 20 * time.Millisecond
	n.Client = &http.Client{Timeout: n.Timeout}

	out := n.RunOnce(context.Background())
	if out.Err == nil || out.Pending != 1 {
		t.Fatalf("timeout tick = %+v, want a pending error", out)
	}

	slow.Store(false)
	close(release)
	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered {
		t.Fatalf("after recovery = %+v", out)
	}
}

func TestPayloadCap(t *testing.T) {
	hook := newWebhook(t)
	alerts := make([]alertsapi.Alert, 0, DefaultMaxAlerts+5)
	for i := 0; i < DefaultMaxAlerts+5; i++ {
		alerts = append(alerts, alert(fmt.Sprintf("h%02d", i), "host", alertsapi.SeverityWarning, "disk_usage", fmt.Sprintf("/mnt/%02d", i), "full"))
	}
	src := &fakeSource{result: resultOf(alerts...)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	first := n.RunOnce(context.Background())
	if first.Err != nil || !first.Delivered || first.Active != DefaultMaxAlerts || first.Pending != 5 {
		t.Fatalf("first tick = %+v", first)
	}
	if got := len(hook.lastPayload(t).Active); got != DefaultMaxAlerts {
		t.Fatalf("first payload carried %d alerts, want %d", got, DefaultMaxAlerts)
	}

	second := n.RunOnce(context.Background())
	if second.Err != nil || !second.Delivered || second.Active != 5 || second.Pending != 0 {
		t.Fatalf("second tick = %+v", second)
	}

	seen := map[string]int{}
	for _, payload := range hook.payloads {
		for _, a := range payload.Active {
			seen[a.Source]++
		}
	}
	if len(seen) != DefaultMaxAlerts+5 {
		t.Fatalf("delivered %d distinct alerts, want %d", len(seen), DefaultMaxAlerts+5)
	}
	for source, count := range seen {
		if count != 1 {
			t.Fatalf("alert %s delivered %d times, want once", source, count)
		}
	}
}

func TestTextTruncation(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(
		alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", strings.Repeat("x", 5000)),
	)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err != nil || !out.Delivered {
		t.Fatalf("tick = %+v", out)
	}
	text := hook.lastPayload(t).Text
	if got := len([]rune(text)); got > DefaultMaxTextRunes {
		t.Fatalf("text has %d runes, want at most %d", got, DefaultMaxTextRunes)
	}
	if !strings.HasSuffix(text, "… (truncated)") {
		t.Fatalf("text does not end with the truncation marker: %q", text[len(text)-40:])
	}
}

func TestTruncateText(t *testing.T) {
	if got := truncateText("hello", 0); got != "" {
		t.Fatalf("truncateText(_, 0) = %q, want empty", got)
	}
	if got := truncateText("hello", 5); got != "hello" {
		t.Fatalf("short text changed: %q", got)
	}
	// limit smaller than the marker: hard cut to the limit.
	if got := truncateText(strings.Repeat("a", 50), 5); got != "aaaaa" {
		t.Fatalf("hard cut = %q", got)
	}
	// normal truncation keeps the marker inside the limit.
	got := truncateText(strings.Repeat("a", 100), 20)
	if len([]rune(got)) != 20 || !strings.HasSuffix(got, "… (truncated)") {
		t.Fatalf("truncated = %q (%d runes)", got, len([]rune(got)))
	}
}

func TestSourceErrorDoesNotStopLoop(t *testing.T) {
	hook := newWebhook(t)
	calls := 0
	src := sourceFunc(func(context.Context) (alertsapi.Result, error) {
		calls++
		if calls == 1 {
			return alertsapi.Result{}, errors.New("store exploded")
		}
		return resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")), nil
	})
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	out := n.RunOnce(context.Background())
	if out.Err == nil {
		t.Fatal("expected the source error")
	}
	if hook.count() != 0 {
		t.Fatalf("webhook received %d requests after a failed snapshot, want 0", hook.count())
	}

	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 {
		t.Fatalf("tick after recovery = %+v", out)
	}
}

func TestMalformedSourceResultDoesNotPanic(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: alertsapi.Result{
		// nil slices and entries with no identity, duplicates and an empty
		// severity must all be tolerated.
		Alerts: []alertsapi.Alert{
			{},
			alert("", "", alertsapi.SeverityCritical, "", "", "no identity"),
			alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "warning"),
			alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", "critical"),
			{HostID: "h2", Kind: "ups_on_battery", Source: "ups0", Message: "no severity"},
		},
	}}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 2 {
		t.Fatalf("tick = %+v, want the two identifiable alerts delivered", out)
	}
	payload := hook.lastPayload(t)
	if len(payload.Active) != 2 {
		t.Fatalf("active = %+v, want 2", payload.Active)
	}
	for _, a := range payload.Active {
		if a.HostID == "h1" && a.Severity != alertsapi.SeverityCritical {
			t.Fatalf("duplicate identity kept %q, want the critical severity", a.Severity)
		}
	}
	if !strings.Contains(payload.Text, "[unknown]") {
		t.Fatalf("text = %q, want the empty severity labelled", payload.Text)
	}
	if payload.Totals.Hosts != 0 {
		// Totals come from the source verbatim; this result carries none.
		t.Fatalf("totals = %+v, want the source's zero totals", payload.Totals)
	}
}

func TestPendingActiveDroppedWhenNeverDelivered(t *testing.T) {
	hook := newWebhook(t)
	hook.failNext(1)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err == nil || out.Pending != 1 {
		t.Fatalf("failed tick = %+v", out)
	}

	src.set(resultOf(), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Pending != 0 {
		t.Fatalf("tick after disappearance = %+v, want no resolution delivery", out)
	}
	if hook.count() != 1 {
		t.Fatalf("webhook received %d requests, want only the failed one", hook.count())
	}
}

// ---------------------------------------------------------------------------
// request shape and lifecycle
// ---------------------------------------------------------------------------

func TestRequestBodyIsJSONWithContentType(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err != nil || !out.Delivered {
		t.Fatalf("tick = %+v", out)
	}

	body := hook.lastBody(t)
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
	for _, field := range []string{"text", "active", "resolved", "totals"} {
		if _, ok := decoded[field]; !ok {
			t.Fatalf("body misses %q: %s", field, body)
		}
	}
	hook.mu.Lock()
	header := hook.headers[0].Get("Content-Type")
	hook.mu.Unlock()
	if header != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", header)
	}
}

// trackingBody records how much of a response body was read and whether it was
// closed.
type trackingBody struct {
	reader io.Reader
	read   int
	closed bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read += n
	return n, err
}

func (b *trackingBody) Close() error {
	b.closed = true
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResponseBodyClosedAndDrained(t *testing.T) {
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}

	t.Run("success", func(t *testing.T) {
		body := &trackingBody{reader: strings.NewReader(strings.Repeat("y", responseReadLimit*3))}
		var logs bytes.Buffer
		n := newNotifier(src, "http://webhook.invalid/hook", &logs)
		n.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: body, Header: http.Header{}}, nil
		})}

		if out := n.RunOnce(context.Background()); out.Err != nil || !out.Delivered {
			t.Fatalf("tick = %+v", out)
		}
		if !body.closed {
			t.Fatal("response body was not closed")
		}
		if body.read != responseReadLimit {
			t.Fatalf("drained %d bytes, want the bounded %d", body.read, responseReadLimit)
		}
	})

	t.Run("error status", func(t *testing.T) {
		body := &trackingBody{reader: strings.NewReader("boom")}
		var logs bytes.Buffer
		n := newNotifier(src, "http://webhook.invalid/hook", &logs)
		n.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error", Body: body, Header: http.Header{}}, nil
		})}

		if out := n.RunOnce(context.Background()); out.Err == nil {
			t.Fatal("expected the 500 to be reported")
		}
		if !body.closed {
			t.Fatal("response body was not closed on error")
		}
	})
}

func TestRunStopsOnContextCancel(t *testing.T) {
	hook := newWebhook(t)
	ticked := make(chan struct{}, 1)
	src := sourceFunc(func(ctx context.Context) (alertsapi.Result, error) {
		select {
		case ticked <- struct{}{}:
		default:
		}
		return resultOf(), nil
	})
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Interval = 0 // exercise the 1m default; cancellation must still be prompt

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()

	select {
	case <-ticked:
	case <-time.After(2 * time.Second):
		t.Fatal("Run never took a snapshot")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
}

func TestRunWithCancelledContextReturns(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n.Run(ctx)
	if src.callCount() != 0 {
		t.Fatalf("source called %d times with a cancelled context, want 0", src.callCount())
	}
}

func TestOneDeliveryInFlight(t *testing.T) {
	var inFlight, maxInFlight int32
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&inFlight, 1)
		for {
			max := atomic.LoadInt32(&maxInFlight)
			if current <= max || atomic.CompareAndSwapInt32(&maxInFlight, max, current) {
				break
			}
		}
		started <- struct{}{}
		<-release
		atomic.AddInt32(&inFlight, -1)
		rw.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var mu sync.Mutex
	sequence := 0
	src := sourceFunc(func(context.Context) (alertsapi.Result, error) {
		mu.Lock()
		sequence++
		seq := sequence
		mu.Unlock()
		return resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", fmt.Sprintf("/mnt/%d", seq), "full")), nil
	})
	var logs bytes.Buffer
	n := newNotifier(src, srv.URL, &logs)

	done := make(chan struct{}, 2)
	go func() { _ = n.RunOnce(context.Background()); done <- struct{}{} }()
	<-started
	go func() { _ = n.RunOnce(context.Background()); done <- struct{}{} }()

	select {
	case <-started:
		t.Fatal("a second delivery reached the webhook while one was in flight")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	<-done
	<-done
	if got := atomic.LoadInt32(&maxInFlight); got != 1 {
		t.Fatalf("max in-flight deliveries = %d, want 1", got)
	}
}

func TestDeliveryErrorDoesNotLeakWebhookURL(t *testing.T) {
	const secret = "SECRET"
	hook := "https://hooks.example.invalid/services/" + secret + "?token=" + secret
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook, &logs)
	n.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})}

	out := n.RunOnce(context.Background())
	if out.Err == nil {
		t.Fatal("expected a delivery error")
	}
	if strings.Contains(out.Err.Error(), secret) {
		t.Fatalf("returned error leaked the webhook secret: %v", out.Err)
	}
	if strings.Contains(logs.String(), secret) {
		t.Fatalf("log leaked the webhook secret: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "webhook request failed") {
		t.Fatalf("expected a sanitized delivery log line, got %q", logs.String())
	}
	if out.Pending != 1 {
		t.Fatalf("pending = %d, want 1", out.Pending)
	}
}

func TestRequestBuildErrorDoesNotLeakWebhookURL(t *testing.T) {
	const secret = "SECRET"
	var logs bytes.Buffer
	n := newNotifier(&fakeSource{}, "http://example.invalid/%zz?token="+secret, &logs)

	err := n.post(context.Background(), Payload{})
	if err == nil {
		t.Fatal("expected the malformed URL to fail request construction")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("request build error leaked the webhook secret: %v", err)
	}
}

// ---------------------------------------------------------------------------
// logging
// ---------------------------------------------------------------------------

func TestErrorLogsAreRateLimited(t *testing.T) {
	hook := newWebhook(t)
	hook.setStatus(http.StatusInternalServerError)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	clk := newClock()
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now

	for i := 0; i < 3; i++ {
		_ = n.RunOnce(context.Background())
	}
	if got := strings.Count(logs.String(), "delivery:"); got != 1 {
		t.Fatalf("logged %d delivery errors within the window, want 1: %q", got, logs.String())
	}

	clk.advance(errorLogEvery + time.Minute)
	_ = n.RunOnce(context.Background())
	if got := strings.Count(logs.String(), "delivery:"); got != 2 {
		t.Fatalf("logged %d delivery errors after the window, want 2: %q", got, logs.String())
	}
}

// ---------------------------------------------------------------------------
// history
// ---------------------------------------------------------------------------

// fakeRecorder captures the transitions the notifier persists.
type fakeRecorder struct {
	mu      sync.Mutex
	entries []alertsapi.HistoryEntry
	err     error
	calls   int
}

func (f *fakeRecorder) Record(entries []alertsapi.HistoryEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return f.err
	}
	f.entries = append(f.entries, entries...)
	return nil
}

func (f *fakeRecorder) recorded() []alertsapi.HistoryEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]alertsapi.HistoryEntry(nil), f.entries...)
}

func (f *fakeRecorder) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestHistoryRecordsFiredSeverityChangeAndResolution(t *testing.T) {
	hook := newWebhook(t)
	clk := newClock()
	rec := &fakeRecorder{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "91%"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now
	n.History = rec

	if out := n.RunOnce(context.Background()); out.Err != nil {
		t.Fatalf("first tick: %v", out.Err)
	}
	got := rec.recorded()
	if len(got) != 1 {
		t.Fatalf("after the first tick = %+v, want one entry", got)
	}
	want := alertsapi.HistoryEntry{
		ID:         0,
		RecordedAt: "2026-01-02T03:04:05Z",
		Transition: alertsapi.TransitionFired,
		HostID:     "h1",
		Hostname:   "pve-1",
		Severity:   alertsapi.SeverityWarning,
		Kind:       "disk_usage",
		Source:     "/",
		Message:    "91%",
	}
	if got[0] != want {
		t.Fatalf("first entry = %+v, want %+v", got[0], want)
	}

	// Severity change: warning -> critical records one more fired entry with
	// the current severity.
	src.set(resultOf(alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", "96%")), nil)
	if out := n.RunOnce(context.Background()); out.Err != nil {
		t.Fatalf("severity tick: %v", out.Err)
	}
	got = rec.recorded()
	if len(got) != 2 || got[1].Transition != alertsapi.TransitionFired || got[1].Severity != alertsapi.SeverityCritical {
		t.Fatalf("after the severity change = %+v, want a critical fired entry", got)
	}

	// Disappearance: resolved with the last known severity and message.
	src.set(resultOf(), nil)
	if out := n.RunOnce(context.Background()); out.Err != nil {
		t.Fatalf("resolution tick: %v", out.Err)
	}
	got = rec.recorded()
	if len(got) != 3 {
		t.Fatalf("after the resolution = %+v, want three entries", got)
	}
	if last := got[2]; last.Transition != alertsapi.TransitionResolved ||
		last.Severity != alertsapi.SeverityCritical || last.Message != "96%" {
		t.Fatalf("resolved entry = %+v, want the last known severity and message", last)
	}
}

func TestHistoryIgnoresReminders(t *testing.T) {
	hook := newWebhook(t)
	clk := newClock()
	rec := &fakeRecorder{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now
	n.History = rec
	n.Reminders = true
	n.Cooldown = time.Minute

	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}
	clk.advance(2 * time.Minute)
	if out := n.RunOnce(context.Background()); out.Err != nil || out.Active != 1 {
		t.Fatalf("reminder tick = %+v, want the reminder delivered", out)
	}
	if got := rec.recorded(); len(got) != 1 {
		t.Fatalf("recorded %d entries after a reminder, want only the original fired entry", len(got))
	}
}

func TestHistoryRecordsOnceAcrossDeliveryRetries(t *testing.T) {
	hook := newWebhook(t)
	hook.failNext(1)
	rec := &fakeRecorder{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.History = rec

	if out := n.RunOnce(context.Background()); out.Err == nil {
		t.Fatal("expected the failed delivery")
	}
	if out := n.RunOnce(context.Background()); out.Err != nil || !out.Delivered {
		t.Fatalf("retry tick = %+v", out)
	}
	if got := rec.recorded(); len(got) != 1 {
		t.Fatalf("recorded %d entries across the retry, want exactly one", len(got))
	}
}

func TestHistoryOnlyModeRecordsAndClearsPending(t *testing.T) {
	clk := newClock()
	rec := &fakeRecorder{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := &Notifier{Source: src, History: rec, Logger: log.New(&logs, "", 0), Now: clk.Now}

	if err := n.Validate(); err != nil {
		t.Fatalf("Validate history-only = %v, want nil", err)
	}
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Pending != 0 {
		t.Fatalf("history-only tick = %+v, want no delivery error and no pending", out)
	}
	if got := rec.recorded(); len(got) != 1 || got[0].Transition != alertsapi.TransitionFired {
		t.Fatalf("history-only entries = %+v, want one fired entry", got)
	}

	// Unchanged: nothing new is recorded or left pending.
	if out := n.RunOnce(context.Background()); out.Err != nil || out.Pending != 0 {
		t.Fatalf("unchanged history-only tick = %+v", out)
	}
	if got := rec.recorded(); len(got) != 1 {
		t.Fatalf("unchanged history-only tick recorded %d entries, want 1", len(got))
	}

	// Resolution is recorded and cleared too.
	src.set(resultOf(), nil)
	if out := n.RunOnce(context.Background()); out.Err != nil || out.Pending != 0 {
		t.Fatalf("resolution history-only tick = %+v", out)
	}
	got := rec.recorded()
	if len(got) != 2 || got[1].Transition != alertsapi.TransitionResolved {
		t.Fatalf("history-only entries = %+v, want a resolved entry", got)
	}
}

func TestValidateRequiresWebhookOrHistory(t *testing.T) {
	rec := &fakeRecorder{}
	cases := []struct {
		name    string
		url     string
		history Recorder
		wantErr bool
	}{
		{name: "neither", wantErr: true},
		{name: "history only", history: rec},
		{name: "webhook only", url: "http://example.com/hook"},
		{name: "webhook and history", url: "http://example.com/hook", history: rec},
		{name: "blank webhook with history", url: "   ", history: rec},
		{name: "invalid webhook even with history", url: "ftp://example.com/hook", history: rec, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := &Notifier{Source: &fakeSource{}, WebhookURL: tc.url, History: tc.history}
			err := n.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate = nil, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
		})
	}
}

func TestHistoryErrorDoesNotStopDelivery(t *testing.T) {
	hook := newWebhook(t)
	rec := &fakeRecorder{err: errors.New("history is down")}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.History = rec

	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered {
		t.Fatalf("tick = %+v, want delivery despite the history error", out)
	}
	if hook.count() != 1 {
		t.Fatalf("webhook received %d requests, want 1", hook.count())
	}
	if rec.callCount() != 1 {
		t.Fatalf("history recorded %d times, want 1", rec.callCount())
	}
	if !strings.Contains(logs.String(), "history: history is down") {
		t.Fatalf("logs = %q, want the history error", logs.String())
	}
}

func TestHistoryRecordsResolutionWhenFiredNeverDelivered(t *testing.T) {
	hook := newWebhook(t)
	hook.failNext(1)
	rec := &fakeRecorder{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.History = rec

	if out := n.RunOnce(context.Background()); out.Err == nil || out.Pending != 1 {
		t.Fatalf("failed tick = %+v", out)
	}
	src.set(resultOf(), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Pending != 0 {
		t.Fatalf("tick after the disappearance = %+v, want no pending", out)
	}
	got := rec.recorded()
	if len(got) != 2 || got[1].Transition != alertsapi.TransitionResolved {
		t.Fatalf("entries = %+v, want the fired entry and its resolution", got)
	}
}

func TestHistoryEntriesAreDeterministic(t *testing.T) {
	hook := newWebhook(t)
	rec := &fakeRecorder{}
	src := &fakeSource{result: resultOf(
		alert("h2", "pve-2", alertsapi.SeverityWarning, "disk_usage", "/data", "full"),
		alert("h1", "pve-1", alertsapi.SeverityCritical, "pool_usage", "tank", "full"),
	)}
	var logs bytes.Buffer

	// Map iteration is unordered, so repeat on a fresh notifier and require
	// the recorded order to be stable.
	for i := 0; i < 5; i++ {
		rec.entries = nil
		n := newNotifier(src, hook.url(), &logs)
		n.History = rec
		if out := n.RunOnce(context.Background()); out.Err != nil {
			t.Fatalf("tick %d: %v", i, out.Err)
		}
		got := rec.recorded()
		if len(got) != 2 || got[0].HostID != "h1" || got[1].HostID != "h2" {
			t.Fatalf("tick %d entries = %+v, want h1 before h2", i, got)
		}
	}
}

// ---------------------------------------------------------------------------
// silences
// ---------------------------------------------------------------------------

// mute marks an alert silenced, as the alerts API does for a matching silence.
func mute(a alertsapi.Alert) alertsapi.Alert {
	a.Silenced = true
	return a
}

func TestSilencedAlertIsMuted(t *testing.T) {
	hook := newWebhook(t)
	clk := newClock()
	rec := &fakeRecorder{}
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(mute(base))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now
	n.History = rec

	// First silenced tick: no payload, no pending transition, no history.
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Active != 0 || out.Resolved != 0 || out.Pending != 0 {
		t.Fatalf("first silenced tick = %+v, want nothing", out)
	}
	if hook.count() != 0 || len(rec.recorded()) != 0 {
		t.Fatalf("delivered %d payloads and %d entries, want none", hook.count(), len(rec.recorded()))
	}

	// Second silenced tick: same alert, still no payload and no resolution.
	clk.advance(time.Minute)
	out = n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Resolved != 0 {
		t.Fatalf("second silenced tick = %+v, want nothing", out)
	}
	if hook.count() != 0 || len(rec.recorded()) != 0 {
		t.Fatalf("second tick delivered %d payloads and %d entries, want none", hook.count(), len(rec.recorded()))
	}

	// The silence expires with the alert unchanged: no duplicate active.
	src.set(resultOf(base), nil)
	clk.advance(time.Minute)
	out = n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Active != 0 {
		t.Fatalf("tick after expiry = %+v, want no re-send", out)
	}

	// A change after the expiry is delivered.
	changed := base
	changed.Severity = alertsapi.SeverityCritical
	src.set(resultOf(changed), nil)
	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 {
		t.Fatalf("changed tick = %+v, want one active delivery", out)
	}
}

func TestSilencedAlertDropsPending(t *testing.T) {
	hook := newWebhook(t)
	hook.failNext(1)
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(base)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err == nil || out.Pending != 1 {
		t.Fatalf("failed tick = %+v, want one pending", out)
	}

	// The alert is muted before its active transition went out: the pending
	// entry is dropped, not delivered.
	src.set(resultOf(mute(base)), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Pending != 0 {
		t.Fatalf("silenced tick = %+v, want the pending dropped", out)
	}
	if hook.count() != 1 {
		t.Fatalf("webhook received %d requests, want only the failed one", hook.count())
	}

	// It stays mute: the unchanged alert is not sent after the expiry either.
	src.set(resultOf(base), nil)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("tick after expiry = %+v, want no send", out)
	}
}

func TestSilencedAlertNeverResolved(t *testing.T) {
	hook := newWebhook(t)
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(mute(base))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("silenced tick = %+v, want nothing", out)
	}

	// It disappears without ever being delivered: no resolution payload.
	src.set(resultOf(), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Resolved != 0 {
		t.Fatalf("disappearance tick = %+v, want no resolution", out)
	}
	if hook.count() != 0 {
		t.Fatalf("webhook received %d requests, want 0", hook.count())
	}
}

func TestDeliveredThenSilencedAlertResolves(t *testing.T) {
	hook := newWebhook(t)
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(base)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); !out.Delivered || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}
	src.set(resultOf(mute(base)), nil)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("silenced tick = %+v, want nothing", out)
	}

	// The consumer saw the active before the mute, so the disappearance is
	// still reported as resolved.
	src.set(resultOf(), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Resolved != 1 {
		t.Fatalf("disappearance tick = %+v, want one resolution", out)
	}
}

// ---------------------------------------------------------------------------
// acknowledgments
// ---------------------------------------------------------------------------

// acknowledge marks an alert acknowledged, as the alerts API does for a match.
func acknowledge(a alertsapi.Alert) alertsapi.Alert {
	a.Acknowledged = true
	return a
}

func TestAcknowledgedAlertIsMuted(t *testing.T) {
	hook := newWebhook(t)
	clk := newClock()
	rec := &fakeRecorder{}
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(acknowledge(base))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Now = clk.Now
	n.History = rec

	// First acknowledged tick: no payload, no pending transition, no history.
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Active != 0 || out.Resolved != 0 || out.Pending != 0 {
		t.Fatalf("first acknowledged tick = %+v, want nothing", out)
	}
	if hook.count() != 0 || len(rec.recorded()) != 0 {
		t.Fatalf("delivered %d payloads and %d entries, want none", hook.count(), len(rec.recorded()))
	}

	// Second acknowledged tick: same alert, still no payload and no resolution.
	clk.advance(time.Minute)
	out = n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Resolved != 0 {
		t.Fatalf("second acknowledged tick = %+v, want nothing", out)
	}
	if hook.count() != 0 || len(rec.recorded()) != 0 {
		t.Fatalf("second tick delivered %d payloads and %d entries, want none", hook.count(), len(rec.recorded()))
	}

	// The acknowledgment expires with the alert unchanged: no duplicate active.
	src.set(resultOf(base), nil)
	clk.advance(time.Minute)
	out = n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Active != 0 {
		t.Fatalf("tick after expiry = %+v, want no re-send", out)
	}

	// A change after the expiry is delivered.
	changed := base
	changed.Severity = alertsapi.SeverityCritical
	src.set(resultOf(changed), nil)
	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 {
		t.Fatalf("changed tick = %+v, want one active delivery", out)
	}
}

func TestAcknowledgedAlertNeverResolved(t *testing.T) {
	hook := newWebhook(t)
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(acknowledge(base))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("acknowledged tick = %+v, want nothing", out)
	}

	// It disappears without ever being delivered: no resolution payload.
	src.set(resultOf(), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || out.Delivered || out.Resolved != 0 {
		t.Fatalf("disappearance tick = %+v, want no resolution", out)
	}
	if hook.count() != 0 {
		t.Fatalf("webhook received %d requests, want 0", hook.count())
	}
}

func TestDeliveredThenAcknowledgedAlertResolves(t *testing.T) {
	hook := newWebhook(t)
	base := alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")
	src := &fakeSource{result: resultOf(base)}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); !out.Delivered || out.Active != 1 {
		t.Fatalf("first tick = %+v", out)
	}
	src.set(resultOf(acknowledge(base)), nil)
	if out := n.RunOnce(context.Background()); out.Delivered {
		t.Fatalf("acknowledged tick = %+v, want nothing", out)
	}

	// The consumer saw the active before the acknowledgment, so the
	// disappearance is still reported as resolved.
	src.set(resultOf(), nil)
	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Resolved != 1 {
		t.Fatalf("disappearance tick = %+v, want one resolution", out)
	}
}

// ---------------------------------------------------------------------------
// email channel
// ---------------------------------------------------------------------------

// fakeMailer captures the mails the notifier sends and can fail them.
type fakeMailer struct {
	mu       sync.Mutex
	calls    int
	subjects []string
	bodies   []string
	err      error
}

func (f *fakeMailer) Send(_ context.Context, subject, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.subjects = append(f.subjects, subject)
	f.bodies = append(f.bodies, body)
	return f.err
}

func (f *fakeMailer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeMailer) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeMailer) lastSubject() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subjects[len(f.subjects)-1]
}

func (f *fakeMailer) lastBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[len(f.bodies)-1]
}

func TestValidateMailIsADeliveryChannel(t *testing.T) {
	mailer := &fakeMailer{}
	rec := &fakeRecorder{}
	cases := []struct {
		name    string
		url     string
		mail    Mailer
		history Recorder
		wantErr bool
	}{
		{name: "neither", wantErr: true},
		{name: "mail only", mail: mailer},
		{name: "mail and history", mail: mailer, history: rec},
		{name: "history only", history: rec},
		{name: "webhook only", url: "http://example.com/hook"},
		{name: "webhook and mail", url: "http://example.com/hook", mail: mailer},
		{name: "blank webhook with mail", url: "   ", mail: mailer},
		{name: "invalid webhook even with mail", url: "ftp://example.com/hook", mail: mailer, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := &Notifier{Source: &fakeSource{}, WebhookURL: tc.url, Mail: tc.mail, History: tc.history}
			err := n.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate = nil, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
		})
	}
}

func TestMailOnlyDeliversAndClearsPending(t *testing.T) {
	mailer := &fakeMailer{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := &Notifier{Source: src, Mail: mailer, Interval: time.Hour, Logger: log.New(&logs, "", 0)}

	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 || out.Pending != 0 {
		t.Fatalf("mail-only tick = %+v, want one active delivered", out)
	}
	if mailer.callCount() != 1 {
		t.Fatalf("mailer called %d times, want 1", mailer.callCount())
	}
	if subject := mailer.lastSubject(); subject != "[ATC] 1 active alerts" {
		t.Fatalf("subject = %q", subject)
	}
	if body := mailer.lastBody(); !strings.Contains(body, "Active:") || !strings.Contains(body, "pve-1") {
		t.Fatalf("body = %q, want the active block", body)
	}

	// The unchanged snapshot must not mail again.
	if out := n.RunOnce(context.Background()); out.Delivered || mailer.callCount() != 1 {
		t.Fatalf("unchanged tick = %+v after %d mails", out, mailer.callCount())
	}
}

func TestMailOnlyFailureKeepsPendingAndRetries(t *testing.T) {
	mailer := &fakeMailer{err: errors.New("smtp is down")}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := &Notifier{Source: src, Mail: mailer, Interval: time.Hour, Logger: log.New(&logs, "", 0)}

	out := n.RunOnce(context.Background())
	if out.Err == nil || out.Delivered || out.Pending != 1 {
		t.Fatalf("failed mail tick = %+v, want a pending error", out)
	}
	if !strings.Contains(logs.String(), "email delivery") {
		t.Fatalf("logs = %q, want the mail error", logs.String())
	}

	mailer.setErr(nil)
	out = n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 || out.Pending != 0 {
		t.Fatalf("retry tick = %+v, want the pending mail delivered", out)
	}
	if mailer.callCount() != 2 {
		t.Fatalf("mailer called %d times, want 2", mailer.callCount())
	}
}

func TestWebhookSuccessThenMailFailureDoesNotKeepPending(t *testing.T) {
	hook := newWebhook(t)
	mailer := &fakeMailer{err: errors.New("smtp is down")}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Mail = mailer

	out := n.RunOnce(context.Background())
	if out.Err != nil || !out.Delivered || out.Active != 1 || out.Pending != 0 {
		t.Fatalf("tick = %+v, want the webhook delivery and no pending", out)
	}
	if hook.count() != 1 || mailer.callCount() != 1 {
		t.Fatalf("webhook=%d mail=%d, want one of each", hook.count(), mailer.callCount())
	}
	if !strings.Contains(logs.String(), "email delivery after webhook") {
		t.Fatalf("logs = %q, want the best-effort mail error", logs.String())
	}
}

func TestWebhookFailureSkipsMail(t *testing.T) {
	hook := newWebhook(t)
	hook.failNext(1)
	mailer := &fakeMailer{}
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	n.Mail = mailer

	out := n.RunOnce(context.Background())
	if out.Err == nil || out.Delivered || out.Pending != 1 {
		t.Fatalf("tick = %+v, want a pending webhook error", out)
	}
	if mailer.callCount() != 0 {
		t.Fatalf("mailer called %d times after a webhook failure, want 0", mailer.callCount())
	}
}

func TestRenderBatchText(t *testing.T) {
	batch := []pendingAlert{
		{key: alertKey{hostID: "h1", kind: "disk_usage", source: "/"}, alert: alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", "full")},
		{key: alertKey{hostID: "h2", kind: "ups_on_battery", source: "ups0"}, alert: alert("h2", "pve-2", alertsapi.SeverityWarning, "ups_on_battery", "ups0", "on battery"), resolved: true},
	}

	subject, body := renderBatchText(batch)
	if subject != "[ATC] 1 active, 1 resolved alerts" {
		t.Fatalf("subject = %q", subject)
	}
	for _, want := range []string{
		"Active:\n[critical] pve-1 disk_usage /: full\n",
		"Resolved:\n[warning] pve-2 ups_on_battery ups0: on battery\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body misses %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "Active:") > strings.Index(body, "Resolved:") {
		t.Fatalf("body has Resolved before Active:\n%s", body)
	}

	// Deterministic across calls and map-free input order.
	for i := 0; i < 5; i++ {
		againSubject, againBody := renderBatchText(batch)
		if againSubject != subject || againBody != body {
			t.Fatalf("call %d = (%q, %q), want (%q, %q)", i, againSubject, againBody, subject, body)
		}
	}

	// A zero part is omitted from the subject.
	if subject, _ := renderBatchText(batch[:1]); subject != "[ATC] 1 active alerts" {
		t.Fatalf("active-only subject = %q", subject)
	}
	if subject, _ := renderBatchText(batch[1:]); subject != "[ATC] 1 resolved alerts" {
		t.Fatalf("resolved-only subject = %q", subject)
	}

	// The host label falls back to the id, then to "unknown".
	if _, body := renderBatchText([]pendingAlert{{alert: alertsapi.Alert{HostID: "h9", Kind: "k", Source: "s"}}}); !strings.Contains(body, "h9 k s:") {
		t.Fatalf("body = %q, want the host id fallback", body)
	}
	if _, body := renderBatchText([]pendingAlert{{alert: alertsapi.Alert{Kind: "k", Source: "s"}}}); !strings.Contains(body, "unknown k s:") {
		t.Fatalf("body = %q, want the unknown host fallback", body)
	}
}

func TestRenderBatchTextCap(t *testing.T) {
	batch := []pendingAlert{{alert: alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", strings.Repeat("x", 5000))}}
	_, body := renderBatchText(batch)
	if got := len([]rune(body)); got > DefaultMaxTextRunes {
		t.Fatalf("body has %d runes, want at most %d", got, DefaultMaxTextRunes)
	}
	if !strings.HasSuffix(body, "… (truncated)") {
		t.Fatalf("body does not end with the truncation marker")
	}
}

func TestPostDoesNotFollowRedirect(t *testing.T) {
	var mu sync.Mutex
	redirectTargetHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		redirectTargetHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	firstHits := 0
	var gotContentType string
	var gotBody []byte
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		firstHits++
		gotContentType = r.Header.Get("Content-Type")
		gotBody = body
		mu.Unlock()
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer first.Close()

	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "disk full"))}
	var logs bytes.Buffer
	n := newNotifier(src, first.URL, &logs)

	out := n.RunOnce(context.Background())
	if out.Err == nil || !strings.Contains(out.Err.Error(), "302") {
		t.Fatalf("delivery error = %v, want the 302 status surfaced as an error", out.Err)
	}
	if out.Delivered || out.Pending != 1 {
		t.Fatalf("outcome = %+v, want not delivered and one pending (302 is not success)", out)
	}

	mu.Lock()
	firstCount, targetCount := firstHits, redirectTargetHits
	contentType, body := gotContentType, gotBody
	mu.Unlock()

	if firstCount != 1 {
		t.Fatalf("first server received %d requests, want 1", firstCount)
	}
	if targetCount != 0 {
		t.Fatalf("redirect target received %d requests, want 0", targetCount)
	}
	if contentType != "application/json" {
		t.Fatalf("first server Content-Type = %q, want application/json", contentType)
	}
	var payload Payload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("first server body is not a JSON payload: %v (%q)", err, body)
	}
	if len(payload.Active) != 1 || payload.Active[0].Hostname != "pve-1" || payload.Active[0].Message != "disk full" {
		t.Fatalf("first server payload = %+v, want the alert transition", payload)
	}
	if !strings.Contains(logs.String(), "302") {
		t.Fatalf("log = %q, want the 302 status reported as the delivery result", logs.String())
	}
}

func TestPostCustomClientKeepsRedirectBehavior(t *testing.T) {
	var mu sync.Mutex
	redirectTargetHits := 0
	var gotBody []byte
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		redirectTargetHits++
		gotBody = body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		// 307 preserves the method and body when the client follows it.
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()

	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "disk full"))}
	var logs bytes.Buffer
	n := newNotifier(src, first.URL, &logs)
	custom := &http.Client{}
	n.Client = custom

	out := n.RunOnce(context.Background())
	if out.Err != nil {
		t.Fatalf("RunOnce with a custom client: %v", out.Err)
	}
	if !out.Delivered || out.Active != 1 {
		t.Fatalf("outcome = %+v, want the custom client to follow the redirect and deliver", out)
	}
	mu.Lock()
	targetCount, body := redirectTargetHits, gotBody
	mu.Unlock()
	if targetCount != 1 {
		t.Fatalf("redirect target received %d requests, want 1 (custom client follows redirects)", targetCount)
	}
	var payload Payload
	if err := json.Unmarshal(body, &payload); err != nil || len(payload.Active) != 1 {
		t.Fatalf("redirect target body = %q, want the forwarded alert payload", body)
	}
	if custom.CheckRedirect != nil || custom.Timeout != 0 {
		t.Fatalf("custom client was modified: timeout=%v checkRedirect=%v", custom.Timeout, custom.CheckRedirect != nil)
	}
}
