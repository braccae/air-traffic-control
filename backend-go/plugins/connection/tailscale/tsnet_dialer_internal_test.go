package tailscale

import (
	"context"
	"testing"
)

// TestEnsureRunningMarksDialerReady covers the successful Up path: once the
// node is up the dialer is cached as ready and a previous failure is cleared.
func TestEnsureRunningMarksDialerReady(t *testing.T) {
	td := &tsnetDialer{
		srv:     fakeTsnetServer(t, runningLocalAPI()),
		lastErr: context.DeadlineExceeded,
	}
	// A fresh failure timestamp would short-circuit on the cooldown, so expire
	// it to force the real Up call.
	td.lastErrAt = td.lastErrAt.Add(-tsnetFailureCooldown)

	if err := td.ensureRunning(context.Background()); err != nil {
		t.Fatalf("ensureRunning: %v", err)
	}
	if !td.ready {
		t.Fatal("dialer not marked ready after a successful Up")
	}
	if td.lastErr != nil {
		t.Fatalf("lastErr = %v, want it cleared after a successful Up", td.lastErr)
	}

	// A ready dialer returns immediately, without another Up.
	if err := td.ensureRunning(context.Background()); err != nil {
		t.Fatalf("ensureRunning on a ready dialer: %v", err)
	}
}
