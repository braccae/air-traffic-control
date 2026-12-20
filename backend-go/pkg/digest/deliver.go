package digest

import (
	"context"
	"fmt"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/hostcache"
)

// Mailer delivers one digest email. alertnotify.MailConfig implements it.
type Mailer interface {
	Send(ctx context.Context, subject, body string) error
}

// DigestSender delivers one digest. The scheduler depends on this, not on Sender.
type DigestSender interface {
	SendDigest(ctx context.Context) error
}

// subjectDateLayout is the local date in the digest subject.
const subjectDateLayout = "2006-01-02"

// SenderOptions configures a Sender. Store and Mailer are required; every
// other field has a default.
type SenderOptions struct {
	Store    *hostcache.Store
	History  alertsapi.HistoryQuery // optional: nil means no alert events
	Mailer   Mailer                 // required
	Now      func() time.Time       // nil = time.Now
	Since    time.Duration          // <= 0 = 168h (7 days)
	MaxItems int                    // <= 0 = 20; clamped to 1..100
}

// Sender builds one digest from the daemon's persisted state and mails it as
// Markdown. It reads no clock except through now.
type Sender struct {
	store    *hostcache.Store
	history  alertsapi.HistoryQuery
	mailer   Mailer
	now      func() time.Time
	since    time.Duration
	maxItems int
}

// NewSender validates opts and applies the defaults.
func NewSender(opts SenderOptions) (*Sender, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("digest: sender store is required")
	}
	if opts.Mailer == nil {
		return nil, fmt.Errorf("digest: sender mailer is required")
	}
	s := &Sender{
		store:    opts.Store,
		history:  opts.History,
		mailer:   opts.Mailer,
		now:      opts.Now,
		since:    opts.Since,
		maxItems: opts.MaxItems,
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.since <= 0 {
		s.since = defaultSince
	}
	if s.maxItems <= 0 {
		s.maxItems = DefaultMaxItems
	}
	if s.maxItems > MaxItemsCap {
		s.maxItems = MaxItemsCap
	}
	return s, nil
}

// SendDigest reads the persisted state, builds the digest for the configured
// window and mails its Markdown rendering. It implements DigestSender.
func (s *Sender) SendDigest(ctx context.Context) error {
	// One clock read: the window, the report and the subject share it.
	now := s.now()

	hosts, events, tasks, err := readPersisted(s.store, s.history)
	if err != nil {
		return fmt.Errorf("digest: read: %w", err)
	}
	report, err := Build(hosts, events, tasks, Options{
		Since:    now.Add(-s.since),
		Now:      now,
		MaxItems: s.maxItems,
	})
	if err != nil {
		return fmt.Errorf("digest: build: %w", err)
	}
	subject := fmt.Sprintf("ATC weekly digest - %s", now.Format(subjectDateLayout))
	if err := s.mailer.Send(ctx, subject, Markdown(report)); err != nil {
		return fmt.Errorf("digest: send: %w", err)
	}
	return nil
}

var _ DigestSender = (*Sender)(nil)
