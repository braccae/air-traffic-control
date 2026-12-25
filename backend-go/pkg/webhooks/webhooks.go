// Package webhooks manages named, revocable webhook subscriptions and
// delivers alert events with HMAC-SHA256 signatures. Subscription URLs are
// operator-supplied: only absolute http(s) URLs without userinfo are accepted.
// Signing secrets are stored in the shared host-cache SQLite database (0600,
// operator-only) because delivery must sign with them, and the API returns a
// secret only once, on create.
package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	EventAlertFired    = "alert.fired"
	EventAlertResolved = "alert.resolved"
	SecretPrefix       = "whsec_"
	MaxNameLen         = 64
	MaxURLLen          = 2048
	defaultTimeout     = 10 * time.Second
	defaultQueue       = 128
	maxAttempts        = 3
	maxBackoff         = 30 * time.Second
	responseLimit      = 4 << 10
	dropLogEvery       = 5 * time.Minute
)

// defaultHTTPClient is used when a Dispatcher has no Client of its own. It
// refuses to follow redirects: following one would forward the signed request
// headers (including X-ATC-Signature) to the redirect target, leaking the
// delivery signature and allowing redirect-based SSRF bypass.
var defaultHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Subscription is one named webhook endpoint. Secret is set only on the create
// response; listings clear it.
type Subscription struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Events    []string  `json:"events"`
	Enabled   bool      `json:"enabled"`
	Secret    string    `json:"secret,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// KnownEvents lists the events a subscription may select. Empty Events means
// every event.
func KnownEvents() []string { return []string{EventAlertFired, EventAlertResolved} }

func knownEvent(event string) bool {
	return event == EventAlertFired || event == EventAlertResolved
}

// matchesEvent reports whether a subscription's event filter selects event.
func matchesEvent(events []string, event string) bool {
	if len(events) == 0 {
		return true
	}
	for _, candidate := range events {
		if candidate == event {
			return true
		}
	}
	return false
}

// ValidateSubscription checks a subscription's name, URL and event filter. The
// URL must be absolute http(s), have a host and carry no userinfo; events must
// be known and unique.
func ValidateSubscription(name, rawURL string, events []string) error {
	if n := utf8.RuneCountInString(strings.TrimSpace(name)); n < 1 || n > MaxNameLen {
		return fmt.Errorf("name must be 1-%d characters", MaxNameLen)
	}
	rawURL = strings.TrimSpace(rawURL)
	if len(rawURL) > MaxURLLen {
		return fmt.Errorf("url must be at most %d characters", MaxURLLen)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("url is not valid")
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("url must use http or https")
	case u.Host == "":
		return fmt.Errorf("url must include a host")
	case u.User != nil:
		return fmt.Errorf("url must not include credentials")
	}
	seen := make(map[string]bool, len(events))
	for _, event := range events {
		event = strings.TrimSpace(event)
		if !knownEvent(event) {
			return fmt.Errorf("unknown event %q", event)
		}
		if seen[event] {
			return fmt.Errorf("duplicate event %q", event)
		}
		seen[event] = true
	}
	return nil
}

// randomHex returns n crypto-random bytes, hex encoded.
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// GenerateSecret mints "whsec_" plus 32 random hex bytes. A crypto/rand
// failure is the only error (an unreachable ceiling in practice).
func GenerateSecret() (string, error) {
	raw, err := randomHex(32)
	if err != nil {
		return "", fmt.Errorf("webhooks: generate secret: %w", err)
	}
	return SecretPrefix + raw, nil
}

// Sign returns X-ATC-Signature: hex HMAC-SHA256 of "<timestamp>.<body>" keyed
// by the subscription secret, prefixed "sha256=".
func Sign(secret string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", timestamp)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Envelope is the JSON body POSTed to a subscription.
type Envelope struct {
	Event     string `json:"event"`
	Delivery  string `json:"delivery"`
	Timestamp int64  `json:"timestamp"`
	Data      any    `json:"data"`
}

// Dispatcher fans alert events out to the enabled subscriptions that selected
// them. Enqueue is non-blocking and never runs HTTP; Run starts the single
// background goroutine that delivers from a bounded queue.
type Dispatcher struct {
	Store   Store
	Client  *http.Client
	Timeout time.Duration
	Queue   int
	Now     func() time.Time
	Log     *log.Logger
	// Backoff returns the wait before retry number (1-based). Nil uses 1s for
	// the first retry and 5s after; values are capped at maxBackoff.
	Backoff func(retry int) time.Duration
	// Wait sleeps for the delay or returns early when ctx is done. Tests
	// inject a fake so retries need no real sleeping.
	Wait func(ctx context.Context, delay time.Duration) error

	mu          sync.Mutex
	pending     chan delivery
	dropMu      sync.Mutex
	drops       int
	lastDropLog time.Time
}

// delivery is one event enqueued for a set of subscriptions.
type delivery struct {
	event     string
	data      any
	id        string
	timestamp int64
	subs      []Subscription
}

// Run starts delivery and stops it when ctx is cancelled. A nil dispatcher or
// store is a no-op.
func (d *Dispatcher) Run(ctx context.Context) {
	if d == nil || d.Store == nil {
		return
	}
	queue := d.queue()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case item := <-queue:
				d.deliver(ctx, item)
			}
		}
	}()
}

// queue lazily creates the bounded delivery queue.
func (d *Dispatcher) queue() chan delivery {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending == nil {
		size := d.Queue
		if size <= 0 {
			size = defaultQueue
		}
		d.pending = make(chan delivery, size)
	}
	return d.pending
}

// Enqueue queues one event for every enabled subscription that selected it.
// It never blocks on delivery: a full queue drops the oldest pending item.
// Unknown events are ignored; a store error is logged.
func (d *Dispatcher) Enqueue(event string, data any) {
	if d == nil || d.Store == nil || !knownEvent(event) {
		return
	}
	subs, err := d.Store.List(context.Background())
	if err != nil {
		d.logf("webhooks: list subscriptions: %v", err)
		return
	}
	targets := make([]Subscription, 0, len(subs))
	for _, sub := range subs {
		if sub.Enabled && matchesEvent(sub.Events, event) {
			targets = append(targets, sub)
		}
	}
	if len(targets) == 0 {
		return
	}
	id, err := randomHex(16)
	if err != nil {
		d.logf("webhooks: delivery id: %v", err)
		return
	}
	item := delivery{event: event, data: data, id: id, timestamp: d.now().Unix(), subs: targets}
	queue := d.queue()
	d.mu.Lock()
	dropped := len(queue) == cap(queue)
	if dropped {
		<-queue // drop the oldest pending delivery
	}
	queue <- item
	d.mu.Unlock()
	if dropped {
		d.noteDrop()
	}
}

// noteDrop counts a drop and logs at most once per dropLogEvery.
func (d *Dispatcher) noteDrop() {
	d.dropMu.Lock()
	defer d.dropMu.Unlock()
	d.drops++
	now := d.now()
	if !d.lastDropLog.IsZero() && now.Sub(d.lastDropLog) < dropLogEvery {
		return
	}
	d.lastDropLog = now
	d.logf("webhooks: delivery queue full, dropped oldest pending delivery (%d dropped so far)", d.drops)
}

// deliver posts one event to every target subscription, retrying retryable
// failures up to maxAttempts with the configured backoff.
func (d *Dispatcher) deliver(ctx context.Context, item delivery) {
	body, err := json.Marshal(Envelope{Event: item.event, Delivery: item.id, Timestamp: item.timestamp, Data: item.data})
	if err != nil {
		d.logf("webhooks: encode %s delivery: %v", item.event, err)
		return
	}
	for _, sub := range item.subs {
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			retry, err := d.post(ctx, sub, item, body)
			if !retry {
				if err != nil {
					d.logf("webhooks: %s delivery to subscription %s failed: %v", item.event, sub.ID, err)
				}
				break
			}
			if attempt == maxAttempts {
				d.logf("webhooks: giving up on %s delivery to subscription %s after %d attempts: %v", item.event, sub.ID, maxAttempts, err)
				break
			}
			if d.pause(ctx, attempt) != nil {
				return
			}
		}
	}
}

// post makes one attempt and reports whether a retry may help.
func (d *Dispatcher) post(ctx context.Context, sub Subscription, item delivery, body []byte) (bool, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(body))
	if err != nil {
		return false, sanitizeURLError("webhook request could not be built", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-ATC-Event", item.event)
	req.Header.Set("X-ATC-Delivery", item.id)
	req.Header.Set("X-ATC-Timestamp", strconv.FormatInt(item.timestamp, 10))
	req.Header.Set("X-ATC-Signature", Sign(sub.Secret, item.timestamp, body))
	client := d.Client
	if client == nil {
		client = defaultHTTPClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return true, sanitizeURLError("webhook request failed", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, responseLimit))
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return false, nil
	}
	err = fmt.Errorf("subscription returned %s", resp.Status)
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, err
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

// pause waits before the next retry, honouring an injected Wait and capping
// the backoff.
func (d *Dispatcher) pause(ctx context.Context, retry int) error {
	delay := 5 * time.Second
	switch {
	case d.Backoff != nil:
		delay = d.Backoff(retry)
	case retry <= 1:
		delay = time.Second
	}
	delay = min(max(delay, 0), maxBackoff)
	if d.Wait != nil {
		return d.Wait(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Dispatcher) logf(format string, args ...any) {
	if d.Log != nil {
		d.Log.Printf(format, args...)
		return
	}
	log.Printf(format, args...)
}
