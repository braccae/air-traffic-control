package alertnotify

// This file pins the residual arms of notifier.go: the error and edge branches
// the per-feature tests do not reach. Arms that no input can reach are
// documented as ceilings in the PR body instead of being faked here.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
)

func TestIntervalExplicitArm(t *testing.T) {
	// notifier.go:151-152: an explicit positive interval is returned as is,
	// while zero and negative values fall back to the default.
	if got := (&Notifier{Interval: 90 * time.Second}).interval(); got != 90*time.Second {
		t.Fatalf("interval() = %v, want the explicit 90s", got)
	}
	for _, interval := range []time.Duration{0, -time.Second} {
		if got := (&Notifier{Interval: interval}).interval(); got != DefaultInterval {
			t.Fatalf("interval(%v) = %v, want %v", interval, got, DefaultInterval)
		}
	}
}

// TestRunTakesTickerBranch drives Run across the ticker.C arm: the source
// cancels the context on its second call, so the first tick must fire before
// Run can observe the cancellation. Both waits are bounded.
func TestRunTakesTickerBranch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls int32
	src := sourceFunc(func(context.Context) (alertsapi.Result, error) {
		if atomic.AddInt32(&calls, 1) >= 2 {
			cancel()
		}
		return alertsapi.Result{}, nil
	})
	n := &Notifier{
		Source:   src,
		History:  &fakeRecorder{},
		Interval: time.Millisecond,
		Logger:   log.New(io.Discard, "", 0),
	}

	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the source cancelled the context")
	}
	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Fatalf("source calls = %d, want at least 2 (one per ticker tick)", got)
	}
}

func TestRunOnceCancelledContextKeepsPending(t *testing.T) {
	// notifier.go:263-264: the in-lock context check reports the context error
	// and keeps the transitions already waiting for delivery.
	hook := newWebhook(t)
	hook.setStatus(http.StatusInternalServerError)
	src := &fakeSource{}
	src.set(resultOf(alert("host-1", "host-1", alertsapi.SeverityCritical, "disk_usage", "/", "full")), nil)
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err == nil || out.Pending != 1 {
		t.Fatalf("first RunOnce = %+v, want one pending entry after the rejected delivery", out)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := n.RunOnce(ctx)
	if !errors.Is(out.Err, context.Canceled) {
		t.Fatalf("cancelled RunOnce error = %v, want context.Canceled", out.Err)
	}
	if out.Pending != 1 {
		t.Fatalf("cancelled RunOnce pending = %d, want the queued transition kept", out.Pending)
	}
	if out.Delivered || out.Active != 0 || out.Resolved != 0 {
		t.Fatalf("cancelled RunOnce = %+v, want no delivery and no counts", out)
	}
}

func TestBatchOrderTieBreaks(t *testing.T) {
	// notifier.go:510-516: with two pending entries the batch comparator runs
	// once, so a pair sharing host and severity reaches the kind arm, and a
	// pair sharing host, severity and kind reaches the source arm.
	run := func(t *testing.T, first, second alertsapi.Alert) {
		t.Helper()
		hook := newWebhook(t)
		hook.setStatus(http.StatusInternalServerError)
		src := &fakeSource{}
		src.set(resultOf(first, second), nil)
		var logs bytes.Buffer
		n := newNotifier(src, hook.url(), &logs)
		if out := n.RunOnce(context.Background()); out.Err == nil || out.Pending != 2 {
			t.Fatalf("RunOnce = %+v, want both entries pending after the rejected delivery", out)
		}
	}

	t.Run("kind", func(t *testing.T) {
		run(t,
			alert("host-1", "host-1", alertsapi.SeverityWarning, "kind-a", "source-a", "m"),
			alert("host-1", "host-1", alertsapi.SeverityWarning, "kind-b", "source-a", "m"),
		)
	})
	t.Run("source", func(t *testing.T) {
		run(t,
			alert("host-1", "host-1", alertsapi.SeverityWarning, "kind-a", "source-a", "m"),
			alert("host-1", "host-1", alertsapi.SeverityWarning, "kind-a", "source-b", "m"),
		)
	})
}

func TestSanitizeURLErrorPlainError(t *testing.T) {
	// notifier.go:686: a non-*url.Error keeps its message and stays wrapped.
	cause := errors.New("boom")
	err := sanitizeURLError("webhook request failed", cause)
	if want := "webhook request failed: boom"; err.Error() != want {
		t.Fatalf("sanitizeURLError = %q, want %q", err, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("sanitizeURLError lost the cause: %v", err)
	}
}
