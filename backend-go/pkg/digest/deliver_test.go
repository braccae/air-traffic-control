package digest

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/hostcache"
)

// fakeMailer records every mail and can fail.
type fakeMailer struct {
	subjects []string
	bodies   []string
	err      error
}

func (f *fakeMailer) Send(_ context.Context, subject, body string) error {
	f.subjects = append(f.subjects, subject)
	f.bodies = append(f.bodies, body)
	return f.err
}

// newTestStore opens a SQLite store in a temp dir, closed with the test.
func newTestStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "deliver.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// newTestSender builds a Sender pinned to testNow with the given options.
func newTestSender(t *testing.T, store *hostcache.Store, history alertsapi.HistoryQuery, mailer Mailer, opts ...func(*SenderOptions)) *Sender {
	t.Helper()
	options := SenderOptions{
		Store:   store,
		History: history,
		Mailer:  mailer,
		Now:     func() time.Time { return testNow },
	}
	for _, apply := range opts {
		apply(&options)
	}
	sender, err := NewSender(options)
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}
	return sender
}

func TestSendDigestHappyPath(t *testing.T) {
	store := newTestStore(t)
	if err := store.UpsertHost(hostcache.NodeRecord{ID: "h1", Name: "alpha", Status: "online", UpdatedAt: testNow.UnixMilli()}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	if err := store.SaveTask(hostcache.Task{
		ID: "t1", StartTime: testNow.In(time.Local).Format(taskStartLayout),
		Status: "running", Description: "deploy", NodeTarget: "alpha",
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	history := &fakeHistory{entries: []alertsapi.HistoryEntry{{
		ID: 1, RecordedAt: testNow.Add(-time.Hour).Format(time.RFC3339), Transition: "fired",
		HostID: "h1", Hostname: "alpha", Severity: "critical", Kind: "cpu", Source: "proc", Message: "hot",
	}}}
	mailer := &fakeMailer{}

	if err := newTestSender(t, store, history, mailer).SendDigest(context.Background()); err != nil {
		t.Fatalf("SendDigest: %v", err)
	}

	if len(mailer.bodies) != 1 {
		t.Fatalf("mails = %d, want 1", len(mailer.bodies))
	}
	wantSubject := "ATC weekly digest - " + testNow.Format("2006-01-02")
	if mailer.subjects[0] != wantSubject {
		t.Fatalf("subject = %q, want %q", mailer.subjects[0], wantSubject)
	}
	body := mailer.bodies[0]
	if !strings.HasPrefix(body, "# Weekly digest") {
		t.Fatalf("body does not start with the Markdown report:\n%s", body)
	}
	if !strings.Contains(body, "Window: ") || !strings.Contains(body, "(168h)") {
		t.Fatalf("body misses the window header:\n%s", body)
	}
	if !strings.Contains(body, "1 fired, 0 resolved.") {
		t.Fatalf("body misses the alert summary:\n%s", body)
	}
}

func TestSendDigestNilHistoryStillSends(t *testing.T) {
	store := newTestStore(t)
	mailer := &fakeMailer{}

	if err := newTestSender(t, store, nil, mailer).SendDigest(context.Background()); err != nil {
		t.Fatalf("SendDigest: %v", err)
	}
	if len(mailer.bodies) != 1 {
		t.Fatalf("mails = %d, want 1", len(mailer.bodies))
	}
	if !strings.Contains(mailer.bodies[0], "Nothing changed.") {
		t.Fatalf("body = %q, want the empty alert section", mailer.bodies[0])
	}
}

func TestSendDigestMailerError(t *testing.T) {
	store := newTestStore(t)
	mailer := &fakeMailer{err: errors.New("smtp down")}

	err := newTestSender(t, store, nil, mailer).SendDigest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "digest: send") || !strings.Contains(err.Error(), "smtp down") {
		t.Fatalf("SendDigest error = %v, want the wrapped mailer error", err)
	}
}

func TestSendDigestStoreErrorSkipsMailer(t *testing.T) {
	store := newTestStore(t)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mailer := &fakeMailer{}

	err := newTestSender(t, store, nil, mailer).SendDigest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "digest: read") {
		t.Fatalf("SendDigest error = %v, want a wrapped read error", err)
	}
	if len(mailer.bodies) != 0 {
		t.Fatalf("mailer called %d times after a read error, want 0", len(mailer.bodies))
	}
}

func TestNewSenderDefaults(t *testing.T) {
	store := newTestStore(t)
	mailer := &fakeMailer{}
	sender := newTestSender(t, store, nil, mailer)

	if sender.since != 168*time.Hour {
		t.Fatalf("since = %s, want 168h", sender.since)
	}
	if sender.maxItems != DefaultMaxItems {
		t.Fatalf("maxItems = %d, want %d", sender.maxItems, DefaultMaxItems)
	}

	if err := sender.SendDigest(context.Background()); err != nil {
		t.Fatalf("SendDigest: %v", err)
	}
	if len(mailer.bodies) != 1 || !strings.Contains(mailer.bodies[0], "(168h)") {
		t.Fatalf("body misses the default window: %v", mailer.bodies)
	}

	capped := newTestSender(t, store, nil, &fakeMailer{}, func(o *SenderOptions) { o.MaxItems = 1000 })
	if capped.maxItems != MaxItemsCap {
		t.Fatalf("maxItems = %d, want the cap %d", capped.maxItems, MaxItemsCap)
	}

	plain, err := NewSender(SenderOptions{Store: store, Mailer: &fakeMailer{}})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}
	if plain.now == nil {
		t.Fatal("now = nil, want the time.Now default")
	}
}

func TestSendDigestBuildError(t *testing.T) {
	store := newTestStore(t)
	mailer := &fakeMailer{}
	sender := newTestSender(t, store, nil, mailer, func(o *SenderOptions) {
		o.Now = func() time.Time { return time.Time{} }
	})

	err := sender.SendDigest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "digest: build") {
		t.Fatalf("SendDigest error = %v, want a wrapped build error", err)
	}
	if len(mailer.bodies) != 0 {
		t.Fatalf("mailer called %d times after a build error, want 0", len(mailer.bodies))
	}
}

func TestNewSenderValidation(t *testing.T) {
	store := newTestStore(t)
	tests := []struct {
		name string
		opts SenderOptions
		want string
	}{
		{"nil store", SenderOptions{Mailer: &fakeMailer{}}, "store"},
		{"nil mailer", SenderOptions{Store: store}, "mailer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewSender(tt.opts); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewSender error = %v, want one naming %q", err, tt.want)
			}
		})
	}
}
