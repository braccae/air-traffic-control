package tailscale

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRequirementsDeclareTailscalePackages(t *testing.T) {
	req := New().Requirements()
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		if len(req.HostPackages[mgr]) == 0 || req.HostPackages[mgr][0] != "tailscale" {
			t.Fatalf("HostPackages[%q] = %v, want the tailscale package", mgr, req.HostPackages[mgr])
		}
	}
	if len(req.ControllerCollections) != 1 || req.ControllerCollections[0] != "ansible.builtin" {
		t.Fatalf("ControllerCollections = %v", req.ControllerCollections)
	}
}

func TestMarkUpTracksConnectionWindow(t *testing.T) {
	p := New()

	if got := p.markUp(false); got != "" {
		t.Fatalf("markUp(false) = %q, want empty while disconnected", got)
	}

	// Seed an old timestamp so the RFC3339 (second precision) comparison below
	// cannot accidentally match a re-mark within the same second.
	p.upMu.Lock()
	p.upSince = time.Now().UTC().Add(-time.Hour)
	p.upMu.Unlock()

	first := p.markUp(true)
	if first == "" {
		t.Fatal("markUp(true) returned an empty timestamp")
	}
	if _, err := time.Parse(time.RFC3339, first); err != nil {
		t.Fatalf("markUp(true) = %q is not RFC3339: %v", first, err)
	}
	if second := p.markUp(true); second != first {
		t.Fatalf("markUp(true) changed the window: %q -> %q", first, second)
	}

	if got := p.markUp(false); got != "" {
		t.Fatalf("markUp(false) = %q, want empty", got)
	}
	if restarted := p.markUp(true); restarted == first {
		t.Fatalf("markUp(true) after a disconnect reused the old window %q", restarted)
	}
}

func TestRepairReasonRendersCause(t *testing.T) {
	cases := []struct {
		name string
		st   SelfStatus
		want string
	}{
		{"disconnected", SelfStatus{Connected: false}, "backend not connected"},
		{"offline", SelfStatus{Connected: true, Online: false}, "control plane reports offline"},
		{"fatal health", SelfStatus{Connected: true, Online: true, Health: []string{"no DERP servers reachable"}}, "no DERP servers reachable"},
		{"backend state", SelfStatus{Connected: true, Online: true, BackendState: "Stopped", Health: []string{"informational"}}, "backend state Stopped"},
		{"degraded", SelfStatus{Connected: true, Online: true}, "degraded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := repairReason(tc.st); got != tc.want {
				t.Fatalf("repairReason(%+v) = %q, want %q", tc.st, got, tc.want)
			}
		})
	}
}

func TestIsNoisyTsnetLineFiltersPacketNoise(t *testing.T) {
	noisy := []string{
		"magicsock: disco: received ping",
		"portmap: UPnP disabled",
		"udp4 bound to 0.0.0.0:41641",
		"keepalive timeout",
		"disco ping timed out",
		"received packet from peer",
		"sending packet to peer",
		"stun: got response",
		"netcheck: probe done",
		"wireguard: handshake",
		"noise_handshake: done",
		"sendmsg failed",
		"recvmsg failed",
	}
	for _, line := range noisy {
		if !isNoisyTsnetLine(line) {
			t.Errorf("%q must be filtered as noise", line)
		}
	}

	important := []string{
		"state: Running",
		"derp: connected to region",
		"netmap: 42 peers",
		"health: no DERP servers reachable",
		"tsnet starting with hostname",
	}
	for _, line := range important {
		if isNoisyTsnetLine(line) {
			t.Errorf("%q must reach the daemon log", line)
		}
	}
}

func TestPersistedSettingReadsStoreValue(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldHostname: "persisted-host"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if got := persistedSetting(FieldHostname); got != "persisted-host" {
		t.Fatalf("persistedSetting(%q) = %q", FieldHostname, got)
	}
	if got := persistedSetting(FieldControlURL); got != "" {
		t.Fatalf("persistedSetting(unset) = %q, want empty", got)
	}
}

func TestIsSystemTailscaledActiveMatchesKnownSockets(t *testing.T) {
	want := false
	for _, candidate := range []string{
		"/run/tailscale/tailscaled.sock",
		"/var/run/tailscale/tailscaled.sock",
	} {
		if fi, err := os.Stat(candidate); err == nil && fi.Mode()&os.ModeSocket != 0 {
			want = true
		}
	}
	if got := isSystemTailscaledActive(); got != want {
		t.Fatalf("isSystemTailscaledActive() = %v, want %v from the socket paths", got, want)
	}
}

func TestCooldownUsesConfiguredBackoff(t *testing.T) {
	if got := (&repairPolicy{}).cooldown(); got != repairBaseBackoff {
		t.Fatalf("default cooldown = %s, want %s", got, repairBaseBackoff)
	}
	if got := (&repairPolicy{backoff: 2 * repairBaseBackoff}).cooldown(); got != 2*repairBaseBackoff {
		t.Fatalf("cooldown = %s, want the escalated backoff", got)
	}
}

func TestHealthIsFatalTreatsBlankAsBenign(t *testing.T) {
	if healthIsFatal("   ") {
		t.Fatal("blank health entry classified as fatal")
	}
}

func TestResetTsnetStateReportsRemoveFailure(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "tailscaled.state")
	if err := os.MkdirAll(filepath.Join(statePath, "locked"), 0o700); err != nil {
		t.Fatalf("seed non-empty state dir: %v", err)
	}
	if err := resetTsnetState(dir); err == nil {
		t.Fatal("resetTsnetState succeeded although the state path is a non-empty directory")
	}
}
