package tailscale

import (
	"context"
	"testing"
	"time"
)

// A canceled context must not make sleepCtx wait out the full duration: Repair
// passes multi-second waits and must abandon them as soon as the caller is
// gone.
func TestSleepCtxCanceledContextReturnsImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	if sleepCtx(ctx, time.Hour) {
		t.Fatal("sleepCtx reported a full wait for an already canceled context")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("sleepCtx took %v for a canceled context, want an immediate return", elapsed)
	}
}

// Cancellation during the wait must interrupt it, not only be checked first.
func TestSleepCtxCanceledDuringWaitReturnsEarly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	if sleepCtx(ctx, time.Hour) {
		t.Fatal("sleepCtx reported a full wait after the context was canceled")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("sleepCtx waited %v after cancellation, want an early return", elapsed)
	}
}

// A live context must still wait the requested duration and report completion.
func TestSleepCtxLiveContextWaits(t *testing.T) {
	start := time.Now()
	if !sleepCtx(context.Background(), time.Millisecond) {
		t.Fatal("sleepCtx reported cancellation for a live context")
	}
	if elapsed := time.Since(start); elapsed < time.Millisecond {
		t.Fatalf("sleepCtx returned after %v, want at least the requested 1ms", elapsed)
	}
}

// A deadline is cancellation too: an expired context must not wait.
func TestSleepCtxExpiredDeadlineReturnsImmediately(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	start := time.Now()
	if sleepCtx(ctx, time.Hour) {
		t.Fatal("sleepCtx reported a full wait for an expired deadline")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("sleepCtx took %v for an expired deadline, want an immediate return", elapsed)
	}
}
