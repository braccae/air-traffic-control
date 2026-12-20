package tailscale

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"

	"air-traffic-control/backend/pkg/plugin"
)

// Residual coverage for plugins/connection/tailscale: the Compile tail that
// only strings.EqualFold can reach, and the repair-ladder arms that live after
// a rebind (rebind failure, cancellation during the post-rebind wait, recovery
// after rebind, cancellation before the restart wait).
//
// Ceilings - statements no test can reach, or that only the host can decide:
//
//	tailscale.go:62-63     candidate ssh-agent sockets are absolute
//	                       /run/user/<uid> paths; creating them would write
//	                       outside the test's temp dirs. Environment probe.
//	tailscale.go:300-301   StoreAdapter.StringOrDefault already trims and
//	                       returns the "-" default for blank input
//	                       (settingsframework/store.go:146-154), so
//	                       cfg.Tailnet is never empty here.
//	tailscale.go:326-327   plugin.ResolveDBPath never returns "" (pkg/plugin/
//	                       api.go:215-251 ends with the relative default).
//	tailscale.go:752-753   ValidateManagementOptions only fails on Required or
//	                       Enum options (newapi/management.go:44-61); none of
//	                       this plugin's actions declares either.
//	tailscale.go:875       isSystemTailscaledActive's false arm depends on the
//	                       host having no tailscaled socket; this host has
//	                       one, so only the true arm runs.
//	tailscale.go:1212-1213 startWatchdog runs watchdogLoop on
//	                       context.Background with a real 30s ticker and no
//	                       clock/context seam: starting it leaks a goroutine
//	                       forever.
//	tailscale.go:1231-1241 the watchdog ticker body; same missing seam.
//	tailscale.go:1748-1749 the same ResolveDBPath argument as 326-327.
//	tailscale.go:1814-1815 copyDir reads the file before checking its mode; a
//	                       mode-000 file is unreadable to the unprivileged
//	                       test user, so the 0600 fallback needs root.
//	tailscale.go:1875      secrets.Kind comes from secrets.Classify, which only
//	                       returns private_key or password; no seam hands
//	                       Resolve an arbitrary kind.
//	proxy.go:48-49,55-56   container marker detection reads absolute host
//	                       paths (/.dockerenv, /proc/1/cgroup).
//	proxy.go:168-169,195-196 crypto/rand never returns an error on modern Go
//	                       (it aborts instead), so these error arms cannot run.
//	proxy.go:179-180       json.Marshal of two strings cannot fail.
//	proxy.go:281-282,307-308 Serve on a closed listener only yields
//	                       net.ErrClosed/http.ErrServerClosed, both filtered;
//	                       there is no listener seam.

// TestCompileRejectsActionOnlyEqualFoldAccepts covers Compile's unsupported
// default: ValidateAction matches with strings.EqualFold, which folds U+017F
// LONG S onto "s", while the switch uses strings.ToLower, which keeps it. The
// action passes validation and falls through to the error tail.
func TestCompileRejectsActionOnlyEqualFoldAccepts(t *testing.T) {
	if !strings.EqualFold("restart_tailscaled", "reſtart_tailscaled") {
		t.Fatal("test premise broken: EqualFold no longer matches the long-s spelling")
	}

	_, err := New().Compile(plugin.HostFacts{}, "reſtart_tailscaled", nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported tailscale connection action") {
		t.Fatalf("Compile error = %v, want the unsupported-action tail", err)
	}
}

// repairResidualPlugin wires a plugin to a fake tsnet server. Its state dir is
// a regular file, so if the ladder ever closes the fake and builds a fresh
// server, tsnet fails in MkdirAll instead of touching the network.
func repairResidualPlugin(t *testing.T, api *fakeLocalAPI) *Plugin {
	t.Helper()
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	statePath := filepath.Join(nonTmpDir(t), "state-is-a-file")
	if err := os.WriteFile(statePath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write state file: %v", err)
	}
	p := New(WithAuthKey("tskey-auth-test"), WithStateDir(statePath))
	p.tsServer = fakeTsnetServer(t, api)
	p.tsDialer = &tsnetDialer{srv: p.tsServer}
	cfg := p.effectiveSettings()
	p.tsnetFP = cfg.fingerprint()
	p.tsnetAuth = cfg.AuthKey
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// repairFakeNodeStatus is what the fake tsnet node reports to SelfStatus. The
// unhealthy variant keeps Up succeeding (Running plus an address) while a
// health warning keeps Repair from treating the node as healthy.
func repairFakeNodeStatus(healthy bool) *ipnstate.Status {
	st := &ipnstate.Status{
		BackendState: "Running",
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
		Self: &ipnstate.PeerStatus{
			ID:           "self-node",
			HostName:     "atc",
			DNSName:      "atc-1.tailnet.ts.net.",
			Online:       true,
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
		},
	}
	if !healthy {
		st.Health = []string{"mesh is broken"}
	}
	return st
}

func containsStepPrefix(steps []string, prefix string) bool {
	return slices.ContainsFunc(steps, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// TestRepairRecordsRebindFailureAndStopsOnCanceledWait covers the rebind error
// branch and the canceled wait after it in one ladder run: the first 3s wait
// elapses, the rebind is rejected, and the context expires during the second.
func TestRepairRecordsRebindFailureAndStopsOnCanceledWait(t *testing.T) {
	p := repairResidualPlugin(t, &fakeLocalAPI{debugErr: http.StatusInternalServerError})

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_, steps, err := p.Repair(ctx)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Repair error = %v, want the expired context", err)
	}
	if !containsStepPrefix(steps, "rebind failed:") {
		t.Fatalf("steps = %v, want the recorded rebind failure", steps)
	}
	if slices.Contains(steps, "close+Up restart") {
		t.Fatalf("steps = %v, want the ladder to stop at the canceled wait", steps)
	}
}

// TestRepairReturnsWhenNodeRecoversAfterRebind covers the early healthy return
// between the rebind and the restart: the fake node reports a health warning
// until the rebind is attempted, then comes back clean. The rebind itself is
// rejected, so the failure branch runs in the same ladder.
func TestRepairReturnsWhenNodeRecoversAfterRebind(t *testing.T) {
	// SelfStatus starts the real 30s watchdog once a node is up; consume the
	// once so this test stays hermetic.
	watchdogOnce.Do(func() {})

	state := ipn.Running
	recovered := false
	api := &fakeLocalAPI{
		watch:    []*ipn.Notify{{State: &state}},
		debugErr: http.StatusInternalServerError,
		debugHook: func(action string) {
			if action == "rebind" {
				recovered = true
			}
		},
		statusFn: func() *ipnstate.Status { return repairFakeNodeStatus(recovered) },
	}
	p := repairResidualPlugin(t, api)

	start := time.Now()
	st, steps, err := p.Repair(context.Background())
	if err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if !st.Connected || !st.Online || len(st.Health) != 0 {
		t.Fatalf("Repair status = %+v, want the recovered node", st)
	}
	if !containsStepPrefix(steps, "rebind failed:") {
		t.Fatalf("steps = %v, want the recorded rebind failure", steps)
	}
	if slices.Contains(steps, "close+Up restart") {
		t.Fatalf("steps = %v, want the ladder to stop after the recovery", steps)
	}
	if elapsed := time.Since(start); elapsed < 6*time.Second {
		t.Fatalf("Repair returned after %v, before both repair waits", elapsed)
	}
}

// TestRepairStopsBeforeRestartWaitWhenContextExpires covers the canceled wait
// after the close+Up restart: the two 3s waits elapse, the fake node is closed,
// and the context is canceled from the test as soon as that close is visible,
// so the final 1s wait returns immediately instead of being waited out.
func TestRepairStopsBeforeRestartWaitWhenContextExpires(t *testing.T) {
	p := repairResidualPlugin(t, &fakeLocalAPI{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watcherDone := make(chan struct{})
	t.Cleanup(func() { close(watcherDone) })
	go func() {
		for {
			select {
			case <-watcherDone:
				return
			default:
			}
			p.mu.Lock()
			restarted := p.tsServer == nil
			p.mu.Unlock()
			if restarted {
				cancel()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	_, steps, err := p.Repair(ctx)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Repair error = %v, want the canceled context", err)
	}
	if p.tsServer != nil {
		t.Fatalf("ladder did not reach the close+Up step: server still cached")
	}
	if slices.Contains(steps, "close+Up restart") {
		t.Fatalf("steps = %v, want the ladder to stop at the canceled restart wait", steps)
	}
}
