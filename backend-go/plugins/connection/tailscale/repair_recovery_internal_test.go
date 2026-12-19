package tailscale

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestRepairReturnsAfterFirstStepWhenNodeRecovers covers the early healthy
// return between repair steps: the first status read is broken, the read after
// the first wait is healthy, so the ladder must stop before rebinding.
func TestRepairReturnsAfterFirstStepWhenNodeRecovers(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "first-read-done")
	script := "#!/bin/sh\n" +
		"if [ -e " + marker + " ]; then printf '%s\\n' '" + fakeHostStatusJSON + "'; " +
		"else : > " + marker + "; printf '%s\\n' '" + fakeHostStatusNeedsLogin + "'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake tailscale: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	p := hostSocketPlugin(t)
	start := time.Now()
	st, steps, err := p.Repair(context.Background())
	if err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if !st.Connected || !st.Online {
		t.Fatalf("Repair status = %+v, want the recovered node", st)
	}
	if slices.Contains(steps, "close+Up restart") {
		t.Fatalf("steps = %v, want the ladder to stop after the first wait", steps)
	}
	if elapsed := time.Since(start); elapsed < 3*time.Second {
		t.Fatalf("Repair returned after %v, before the first repair wait", elapsed)
	}
}
