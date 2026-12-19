package tailscale

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

func TestSelfStatusEnrichesFromLocalAPIWhenUpFails(t *testing.T) {
	api := &fakeLocalAPI{
		status: &ipnstate.Status{
			BackendState: "NeedsLogin",
			AuthURL:      "https://login.tailscale.com/a/abc",
			Health:       []string{"backend error: control unreachable"},
			Peer:         map[key.NodePublic]*ipnstate.PeerStatus{{}: fakePeerStatus("peer-one")},
		},
		watchErr: http.StatusInternalServerError,
	}
	p := fakeTsnetPlugin(t, api)

	st := p.SelfStatus(context.Background())
	if st.Mode != "tsnet" {
		t.Fatalf("Mode = %q", st.Mode)
	}
	if !strings.Contains(st.Error, "tsnet node is not connected") {
		t.Fatalf("Error = %q", st.Error)
	}
	if st.BackendState != "NeedsLogin" || st.AuthURL != "https://login.tailscale.com/a/abc" {
		t.Fatalf("status not enriched from the LocalAPI: %+v", st)
	}
	if len(st.Health) != 1 || st.PeerCount != 1 {
		t.Fatalf("health/peer count = %v/%d", st.Health, st.PeerCount)
	}
	if st.Connected || st.Online {
		t.Fatalf("status claims a connection that does not exist: %+v", st)
	}
}

func TestTsnetStartErrorIncludesControlHint(t *testing.T) {
	orig := socketMarkAvailable
	socketMarkAvailable = func() bool { return false }
	t.Cleanup(func() { socketMarkAvailable = orig })

	srv := fakeTsnetServer(t, &fakeLocalAPI{status: &ipnstate.Status{BackendState: "NeedsLogin"}})
	err := tsnetStartError(srv, errors.New("tsnet.Up: context deadline exceeded"))
	if !strings.Contains(err.Error(), "backend state NeedsLogin") {
		t.Fatalf("error = %q", err)
	}
	if !strings.Contains(err.Error(), "hint:") || !strings.Contains(err.Error(), "CAP_NET_ADMIN") {
		t.Fatalf("error lacks the unprivileged control hint: %q", err)
	}
}

func TestSelfStatusConfiguredFromRegisteredNodeState(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")
	fakeTailscaleCLI(t, "printf '%s\\n' '"+fakeHostStatusJSON+"'")

	stateDir := nonTmpDir(t)
	state := fmt.Sprintf(`{%q: {"ProfileID": "profile-1"}}`, ipn.CurrentProfileStateKey)
	if err := os.WriteFile(filepath.Join(stateDir, "tailscaled.state"), []byte(state), 0o600); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	p := New(WithStateDir(stateDir))
	p.SetDialer(directDialer{})

	st := p.SelfStatus(context.Background())
	if !st.Configured {
		t.Fatal("Configured = false although registered node state exists")
	}
	if st.Mode != "host-socket" || st.NodeID != "n1" {
		t.Fatalf("status = %+v", st)
	}
}
