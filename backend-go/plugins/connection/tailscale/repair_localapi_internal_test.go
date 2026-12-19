package tailscale

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// repairWithShortDeadline runs one Repair against a fake tsnet node that stays
// unhealthy. The short deadline stops the ladder right after the first step, so
// the 3s wait is interrupted instead of being waited out.
func repairWithShortDeadline(t *testing.T, api *fakeLocalAPI) ([]string, error) {
	t.Helper()
	p := fakeTsnetPlugin(t, api)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, steps, err := p.Repair(ctx)
	return steps, err
}

// TestRepairForcesNetmapUpdate covers the successful DebugAction branch of the
// first repair step.
func TestRepairForcesNetmapUpdate(t *testing.T) {
	steps, err := repairWithShortDeadline(t, &fakeLocalAPI{})
	if err == nil {
		t.Fatal("Repair finished although the context expired during the wait")
	}
	if !slices.Contains(steps, "force-netmap-update") {
		t.Fatalf("steps = %v, want the netmap replay", steps)
	}
}

// TestRepairRecordsNetmapUpdateFailure covers the error branch: a rejected
// DebugAction is reported in the step list instead of being swallowed.
func TestRepairRecordsNetmapUpdateFailure(t *testing.T) {
	steps, err := repairWithShortDeadline(t, &fakeLocalAPI{debugErr: http.StatusInternalServerError})
	if err == nil {
		t.Fatal("Repair finished although the context expired during the wait")
	}
	found := false
	for _, step := range steps {
		if strings.HasPrefix(step, "force-netmap-update failed:") {
			found = true
		}
	}
	if !found {
		t.Fatalf("steps = %v, want the recorded netmap failure", steps)
	}
}
