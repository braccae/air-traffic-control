package tailscale

import (
	"context"
	"slices"
	"testing"
)

// A node that stays broken must walk the whole repair ladder. Host-socket mode
// keeps every step offline (no tsnet start) while still exercising the real
// sleeps, the re-reads and the final close+Up restart.
func TestRepairRunsFullLadderWhenNodeStaysBroken(t *testing.T) {
	fakeTailscaleCLI(t, "printf '%s\\n' '"+fakeHostStatusNeedsLogin+"'")
	p := hostSocketPlugin(t)

	st, steps, err := p.Repair(context.Background())
	if err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if st.Connected {
		t.Fatalf("Repair status claims a connection: %+v", st)
	}
	if !slices.Contains(steps, "close+Up restart") {
		t.Fatalf("steps = %v, want the final restart", steps)
	}
	if p.dialer != nil || p.tsDialer != nil || p.tsnetFP != "" || p.tsnetAuth != "" {
		t.Fatalf("Repair left tsnet state behind: dialer=%v tsDialer=%v fp=%q auth=%q",
			p.dialer, p.tsDialer, p.tsnetFP, p.tsnetAuth)
	}
}
