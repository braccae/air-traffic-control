package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func logBuffer() (*log.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return log.New(&buf, "", 0), &buf
}

func testSub(url string) Subscription {
	return Subscription{ID: "sub-1", URL: url, Enabled: true, Secret: "whsec_test"}
}

// runDispatcher starts d and cancels it at test cleanup.
func runDispatcher(t *testing.T, d *Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.Run(ctx)
}

func TestValidateSubscription(t *testing.T) {
	valid := []struct {
		name, url string
		events    []string
	}{
		{"hook", "https://example.com/hook", nil},
		{"hook", "http://127.0.0.1:8080/x?y=1", []string{EventAlertFired}},
		{strings.Repeat("a", MaxNameLen), "https://x", []string{" alert.resolved "}},
	}
	for _, tc := range valid {
		if err := ValidateSubscription(tc.name, tc.url, tc.events); err != nil {
			t.Errorf("ValidateSubscription(%q, %q, %v) = %v", tc.name, tc.url, tc.events, err)
		}
	}

	invalid := []struct {
		label  string
		name   string
		url    string
		events []string
		want   string
	}{
		{"empty name", "", "https://x", nil, "name must be"},
		{"long name", strings.Repeat("a", MaxNameLen+1), "https://x", nil, "name must be"},
		{"300-char name", strings.Repeat("a", 300), "https://x", nil, "name must be"},
		{"empty url", "x", "", nil, "http or https"},
		{"ftp", "x", "ftp://x", nil, "http or https"},
		{"userinfo", "x", "http://user:pass@x", nil, "credentials"},
		{"no host", "x", "http://", nil, "host"},
		{"unparseable", "x", "://bad", nil, "not valid"},
		{"long url", "x", "https://example.com/" + strings.Repeat("a", MaxURLLen), nil, "at most"},
		{"unknown event", "x", "https://x", []string{"nope"}, "unknown event"},
		{"empty event", "x", "https://x", []string{""}, "unknown event"},
		{"duplicate event", "x", "https://x", []string{EventAlertFired, EventAlertFired}, "duplicate"},
	}
	for _, tc := range invalid {
		t.Run(tc.label, func(t *testing.T) {
			err := ValidateSubscription(tc.name, tc.url, tc.events)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestKnownEvents(t *testing.T) {
	events := KnownEvents()
	if len(events) != 2 || !knownEvent(events[0]) || !knownEvent(events[1]) || knownEvent("other") {
		t.Fatalf("KnownEvents = %v", events)
	}
}

func TestGenerateSecret(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("GenerateSecret: %v", err)
	}
	raw := strings.TrimPrefix(secret, SecretPrefix)
	if raw == secret || len(raw) != 64 {
		t.Fatalf("secret = %q, want %s plus 64 hex chars", secret, SecretPrefix)
	}
	for _, c := range raw {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("secret %q has non-hex character %q", secret, c)
		}
	}
	other, err := GenerateSecret()
	if err != nil || other == secret {
		t.Fatalf("second secret = %q, %v; want a fresh value", other, err)
	}
}

func TestSign(t *testing.T) {
	body := []byte(`{"event":"alert.fired"}`)
	const want = "sha256=ee09a56a801037692221a8d186b6bb8b918b960f86677f32c3085cc856e1f832"
	if got := Sign("whsec_test", 1700000000, body); got != want {
		t.Fatalf("Sign = %q, want %q", got, want)
	}
	if Sign("whsec_other", 1700000000, body) == want {
		t.Fatal("a different secret must not produce the same signature")
	}
	if Sign("whsec_test", 1700000001, body) == want {
		t.Fatal("a different timestamp must not produce the same signature")
	}
	if Sign("whsec_test", 1700000000, []byte("other")) == want {
		t.Fatal("a different body must not produce the same signature")
	}
}

func TestDispatcherSignedDelivery(t *testing.T) {
	type received struct {
		header http.Header
		body   []byte
	}
	ch := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ch <- received{r.Header.Clone(), body}
	}))
	defer srv.Close()

	store := NewMemoryStore()
	if err := store.Create(context.Background(), testSub(srv.URL)); err != nil {
		t.Fatalf("Create: %v", err)
	}
	now := time.Unix(1700000000, 0)
	d := &Dispatcher{Store: store, Now: func() time.Time { return now }}
	runDispatcher(t, d)
	d.Enqueue(EventAlertFired, map[string]string{"host": "h1"})

	select {
	case got := <-ch:
		var env Envelope
		if err := json.Unmarshal(got.body, &env); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if env.Event != EventAlertFired || env.Timestamp != now.Unix() || len(env.Delivery) != 32 {
			t.Fatalf("envelope = %+v", env)
		}
		data, ok := env.Data.(map[string]any)
		if !ok || data["host"] != "h1" {
			t.Fatalf("envelope data = %#v", env.Data)
		}
		if sig, want := got.header.Get("X-ATC-Signature"), Sign("whsec_test", now.Unix(), got.body); sig != want {
			t.Fatalf("signature = %q, want %q", sig, want)
		}
		if got.header.Get("X-ATC-Event") != EventAlertFired ||
			got.header.Get("X-ATC-Delivery") != env.Delivery ||
			got.header.Get("X-ATC-Timestamp") != strconv.FormatInt(now.Unix(), 10) ||
			got.header.Get("Content-Type") != "application/json" {
			t.Fatalf("headers = %v", got.header)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("delivery timed out")
	}
}

func TestDeliverRetryPolicy(t *testing.T) {
	cases := []struct {
		name         string
		statuses     []int
		wantAttempts int
		wantWaits    int
	}{
		{"500 twice then 200", []int{500, 500, 200}, 3, 2},
		{"always 500 gives up", []int{500, 500, 500, 500}, 3, 2},
		{"404 is final", []int{404}, 1, 0},
		{"400 is final", []int{400}, 1, 0},
		{"429 retries", []int{429, 200}, 2, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			attempts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				status := tc.statuses[min(attempts, len(tc.statuses)-1)]
				attempts++
				mu.Unlock()
				w.WriteHeader(status)
			}))
			defer srv.Close()

			logger, _ := logBuffer()
			var waits []time.Duration
			d := &Dispatcher{Client: srv.Client(), Log: logger, Wait: func(_ context.Context, delay time.Duration) error {
				waits = append(waits, delay)
				return nil
			}}
			d.deliver(context.Background(), delivery{
				event: EventAlertFired, id: "d1", timestamp: 1, subs: []Subscription{testSub(srv.URL)},
			})
			mu.Lock()
			got := attempts
			mu.Unlock()
			if got != tc.wantAttempts {
				t.Fatalf("attempts = %d, want %d", got, tc.wantAttempts)
			}
			if len(waits) != tc.wantWaits {
				t.Fatalf("waits = %v, want %d", waits, tc.wantWaits)
			}
			if tc.wantWaits > 0 && waits[0] != time.Second {
				t.Fatalf("first backoff = %v, want 1s", waits[0])
			}
			if tc.wantWaits > 1 && waits[1] != 5*time.Second {
				t.Fatalf("second backoff = %v, want 5s", waits[1])
			}
		})
	}
}

func TestDeliverDoesNotFollowRedirect(t *testing.T) {
	const secret = "whsec_test"
	now := time.Unix(1700000000, 0)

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
	var gotSignature string
	var gotBody []byte
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		firstHits++
		gotSignature = r.Header.Get("X-ATC-Signature")
		gotBody = body
		mu.Unlock()
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer first.Close()

	logger, buf := logBuffer()
	waits := 0
	d := &Dispatcher{
		Log:  logger,
		Now:  func() time.Time { return now },
		Wait: func(context.Context, time.Duration) error { waits++; return nil },
	}
	d.deliver(context.Background(), delivery{
		event: EventAlertFired, id: "d1", timestamp: now.Unix(),
		subs: []Subscription{{ID: "sub-1", URL: first.URL, Enabled: true, Secret: secret}},
	})

	mu.Lock()
	firstCount := firstHits
	targetCount := redirectTargetHits
	sig := gotSignature
	body := gotBody
	mu.Unlock()

	if firstCount != 1 {
		t.Fatalf("first server received %d requests, want 1", firstCount)
	}
	if sig == "" {
		t.Fatal("first server received no X-ATC-Signature header")
	}
	if want := Sign(secret, now.Unix(), body); sig != want {
		t.Fatalf("signature = %q, want %q", sig, want)
	}
	if targetCount != 0 {
		t.Fatalf("redirect target received %d requests, want 0", targetCount)
	}
	if waits != 0 {
		t.Fatalf("302 triggered %d retry waits, want 0 (not a retryable status)", waits)
	}
	if !strings.Contains(buf.String(), "302") {
		t.Fatalf("log = %q, want the 302 status reported as the delivery result", buf.String())
	}
}

func TestDeliverTimeoutRetries(t *testing.T) {
	release := make(chan struct{})
	attempted := make(chan struct{}, maxAttempts+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempted <- struct{}{}
		<-release // hold the response past the client timeout
	}))
	defer srv.Close()
	defer close(release)

	logger, _ := logBuffer()
	d := &Dispatcher{Client: srv.Client(), Timeout: 10 * time.Millisecond, Log: logger,
		Wait: func(context.Context, time.Duration) error { return nil }}
	d.deliver(context.Background(), delivery{
		event: EventAlertFired, id: "d1", subs: []Subscription{testSub(srv.URL)},
	})
	for i := 0; i < maxAttempts; i++ {
		select {
		case <-attempted:
		case <-time.After(2 * time.Second):
			t.Fatalf("attempt %d never reached the server", i+1)
		}
	}
	select {
	case <-attempted:
		t.Fatal("more than maxAttempts attempts")
	default:
	}
}

func TestDispatcherDropsOldestWhenQueueFull(t *testing.T) {
	started := make(chan struct{}, 1)
	unblock := make(chan struct{})
	var blockOnce sync.Once
	var mu sync.Mutex
	var tags []string
	done := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var env Envelope
		_ = json.Unmarshal(body, &env)
		tag, _ := env.Data.(map[string]any)["tag"].(string)
		mu.Lock()
		tags = append(tags, tag)
		mu.Unlock()
		blockOnce.Do(func() {
			started <- struct{}{}
			<-unblock
		})
		done <- struct{}{}
	}))
	defer srv.Close()

	store := NewMemoryStore()
	if err := store.Create(context.Background(), testSub(srv.URL)); err != nil {
		t.Fatalf("Create: %v", err)
	}
	logger, buf := logBuffer()
	now := time.Unix(1700000000, 0)
	d := &Dispatcher{Store: store, Queue: 1, Log: logger, Now: func() time.Time { return now }}
	runDispatcher(t, d)

	d.Enqueue(EventAlertFired, map[string]string{"tag": "first"})
	<-started // the first delivery is in flight and blocking
	d.Enqueue(EventAlertFired, map[string]string{"tag": "second"})
	d.Enqueue(EventAlertFired, map[string]string{"tag": "third"}) // evicts second
	close(unblock)

	<-done
	<-done
	mu.Lock()
	got := append([]string(nil), tags...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "first" || got[1] != "third" {
		t.Fatalf("delivered tags = %v, want [first third]", got)
	}
	if !strings.Contains(buf.String(), "dropped oldest pending delivery") {
		t.Fatalf("drop was not logged: %q", buf.String())
	}
}

func TestNoteDropLogRateLimit(t *testing.T) {
	logger, buf := logBuffer()
	now := time.Unix(1700000000, 0)
	d := &Dispatcher{Log: logger, Now: func() time.Time { return now }}
	d.noteDrop()
	now = now.Add(time.Minute)
	d.noteDrop()
	if lines := strings.Count(strings.TrimSpace(buf.String()), "\n") + 1; lines != 1 {
		t.Fatalf("logged %d lines within the window, want 1: %q", lines, buf.String())
	}
	now = now.Add(6 * time.Minute)
	d.noteDrop()
	if lines := strings.Count(strings.TrimSpace(buf.String()), "\n") + 1; lines != 2 {
		t.Fatalf("logged %d lines, want 2: %q", lines, buf.String())
	}
	if !strings.Contains(buf.String(), "3 dropped so far") {
		t.Fatalf("log = %q, want the running count", buf.String())
	}
}

func TestEnqueueFiltersSubscriptions(t *testing.T) {
	events := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env Envelope
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &env)
		events <- env.Event
	}))
	defer srv.Close()

	store := NewMemoryStore()
	ctx := context.Background()
	_ = store.Create(ctx, Subscription{ID: "off", URL: srv.URL, Enabled: false, Secret: "s"})
	_ = store.Create(ctx, Subscription{ID: "resolved", URL: srv.URL, Enabled: true,
		Events: []string{EventAlertResolved}, Secret: "s"})
	d := &Dispatcher{Store: store}
	runDispatcher(t, d)

	d.Enqueue(EventAlertFired, nil) // no subscription selected it
	d.Enqueue("unknown.event", nil)
	select {
	case event := <-events:
		t.Fatalf("unexpected delivery for %q", event)
	case <-time.After(20 * time.Millisecond):
	}

	d.Enqueue(EventAlertResolved, nil)
	select {
	case event := <-events:
		if event != EventAlertResolved {
			t.Fatalf("event = %q", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("delivery timed out")
	}
}

func TestEnqueueStoreError(t *testing.T) {
	logger, buf := logBuffer()
	d := &Dispatcher{Store: failingStore{err: errors.New("boom")}, Log: logger}
	d.Enqueue(EventAlertFired, nil)
	if !strings.Contains(buf.String(), "list subscriptions") {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestDeliverEncodeError(t *testing.T) {
	logger, buf := logBuffer()
	d := &Dispatcher{Log: logger}
	d.deliver(context.Background(), delivery{event: EventAlertFired, data: make(chan int),
		subs: []Subscription{testSub("http://127.0.0.1:1")}})
	if !strings.Contains(buf.String(), "encode") {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestDeliverBadURL(t *testing.T) {
	logger, buf := logBuffer()
	d := &Dispatcher{Log: logger}
	d.deliver(context.Background(), delivery{event: EventAlertFired, id: "d1",
		subs: []Subscription{{ID: "s1", URL: "://bad", Secret: "x"}}})
	if !strings.Contains(buf.String(), "failed") {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestDeliverStopsWhenContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	logger, _ := logBuffer()
	d := &Dispatcher{Log: logger}
	d.deliver(ctx, delivery{event: EventAlertFired, id: "d1",
		subs: []Subscription{testSub("http://127.0.0.1:1")}})
}

func TestPauseBackoff(t *testing.T) {
	var got time.Duration
	d := &Dispatcher{
		Backoff: func(retry int) time.Duration {
			if retry == 1 {
				return time.Hour
			}
			return -time.Second
		},
		Wait: func(_ context.Context, delay time.Duration) error {
			got = delay
			return nil
		},
	}
	if err := d.pause(context.Background(), 1); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if got != maxBackoff {
		t.Fatalf("capped backoff = %v, want %v", got, maxBackoff)
	}
	if err := d.pause(context.Background(), 2); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if got != 0 {
		t.Fatalf("negative backoff = %v, want 0", got)
	}
}

func TestPauseContextAndTimer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&Dispatcher{}).pause(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause on a cancelled context = %v", err)
	}
	d := &Dispatcher{Backoff: func(int) time.Duration { return 0 }}
	if err := d.pause(context.Background(), 1); err != nil {
		t.Fatalf("pause with a zero delay: %v", err)
	}
}

func TestDispatcherQueueSize(t *testing.T) {
	if got := cap((&Dispatcher{}).queue()); got != defaultQueue {
		t.Fatalf("default queue = %d, want %d", got, defaultQueue)
	}
	if got := cap((&Dispatcher{Queue: 7}).queue()); got != 7 {
		t.Fatalf("queue = %d, want 7", got)
	}
}

func TestNilDispatcher(t *testing.T) {
	var d *Dispatcher
	d.Enqueue(EventAlertFired, nil)
	d.Run(context.Background())
	(&Dispatcher{}).Run(context.Background())
	(&Dispatcher{}).Enqueue(EventAlertFired, nil)
}

func TestLogfAndNowDefaults(t *testing.T) {
	old := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(old) })
	d := &Dispatcher{}
	d.logf("discarded")
	if d.now().IsZero() {
		t.Fatal("now() returned the zero time")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestDeliverRedactsWebhookURLOnErrors(t *testing.T) {
	const (
		pathSecret  = "PATHSECRET"
		querySecret = "QUERYSECRET"
		secretURL   = "https://127.0.0.1:1/services/T1/B2/" + pathSecret + "?token=" + querySecret
		badURL      = "://127.0.0.1:1/services/T1/B2/" + pathSecret + "?token=" + querySecret
	)
	assertNoLeak := func(t *testing.T, label, text, rawURL string) {
		t.Helper()
		for _, secret := range []string{pathSecret, querySecret, rawURL} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s leaked %q: %q", label, secret, text)
			}
		}
	}

	t.Run("transport error", func(t *testing.T) {
		cause := errors.New("dial tcp: connection refused")
		attempts := 0
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			attempts++
			return nil, cause
		})}
		logger, buf := logBuffer()
		d := &Dispatcher{Client: client, Log: logger, Wait: func(context.Context, time.Duration) error { return nil }}
		item := delivery{event: EventAlertFired, id: "d1", timestamp: 1, subs: []Subscription{testSub(secretURL)}}

		retry, err := d.post(context.Background(), item.subs[0], item, []byte(`{}`))
		if !retry || !errors.Is(err, cause) {
			t.Fatalf("post() = (retry=%v, err=%v), want retry=true wrapping %v", retry, err, cause)
		}
		assertNoLeak(t, "post error", err.Error(), secretURL)

		attempts = 0
		d.deliver(context.Background(), item)
		if attempts != maxAttempts {
			t.Fatalf("attempts = %d, want %d", attempts, maxAttempts)
		}
		if !strings.Contains(buf.String(), cause.Error()) {
			t.Fatalf("log = %q, want underlying cause %q", buf.String(), cause.Error())
		}
		assertNoLeak(t, "delivery log", buf.String(), secretURL)
	})

	t.Run("request build error", func(t *testing.T) {
		logger, buf := logBuffer()
		waits := 0
		d := &Dispatcher{Log: logger, Wait: func(context.Context, time.Duration) error { waits++; return nil }}
		item := delivery{event: EventAlertFired, id: "d1", timestamp: 1, subs: []Subscription{testSub(badURL)}}

		retry, err := d.post(context.Background(), item.subs[0], item, []byte(`{}`))
		if retry || err == nil || !strings.Contains(err.Error(), "webhook request could not be built") {
			t.Fatalf("post() = (retry=%v, err=%v), want retry=false build error", retry, err)
		}
		assertNoLeak(t, "post error", err.Error(), badURL)

		d.deliver(context.Background(), item)
		if waits != 0 {
			t.Fatalf("waits = %d, want 0", waits)
		}
		if !strings.Contains(buf.String(), "webhook request could not be built") {
			t.Fatalf("log = %q, want build error prefix", buf.String())
		}
		assertNoLeak(t, "delivery log", buf.String(), badURL)
	})

	t.Run("non-url error fallback", func(t *testing.T) {
		raw := errors.New("plain transport failure")
		err := sanitizeURLError("webhook request failed", raw)
		if !errors.Is(err, raw) || !strings.Contains(err.Error(), "webhook request failed") {
			t.Fatalf("sanitizeURLError = %v, want wrapped %v", err, raw)
		}
	})
}
