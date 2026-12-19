package tailscale

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestRepairRunsLadderAgainstFakeTsnet walks the full repair ladder against the
// in-process fake tsnet node. Unlike the host-socket ladder test this reaches
// the rebind step and the close+Up restart while a *tsnet.Server is cached.
// The state dir is a regular file so the server rebuilt after the restart can
// never start a real backend: tsnet fails immediately in MkdirAll.
func TestRepairRunsLadderAgainstFakeTsnet(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	statePath := filepath.Join(nonTmpDir(t), "state-is-a-file")
	if err := os.WriteFile(statePath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write state file: %v", err)
	}

	p := New(WithAuthKey("tskey-auth-test"), WithStateDir(statePath))
	p.tsServer = fakeTsnetServer(t, &fakeLocalAPI{})
	p.tsDialer = &tsnetDialer{srv: p.tsServer}
	cfg := p.effectiveSettings()
	p.tsnetFP = cfg.fingerprint()
	p.tsnetAuth = cfg.AuthKey
	t.Cleanup(func() { _ = p.Close() })

	fakeServer := p.tsServer
	st, steps, err := p.Repair(context.Background())
	if err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if st.Connected {
		t.Fatalf("Repair status claims a connection: %+v", st)
	}
	for _, want := range []string{"force-netmap-update", "rebind", "close+Up restart"} {
		if !slices.Contains(steps, want) {
			t.Fatalf("steps = %v, want %q", steps, want)
		}
	}
	if p.tsServer == fakeServer {
		t.Fatal("Repair kept the closed fake tsnet server")
	}
	if p.dialer != nil {
		t.Fatalf("Repair left an injected dialer behind: %v", p.dialer)
	}
}
