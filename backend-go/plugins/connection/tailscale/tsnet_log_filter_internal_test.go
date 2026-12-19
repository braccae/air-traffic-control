package tailscale

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

// TestTsnetLogfFiltersPacketNoise exercises the Logf filter installed on the
// real tsnet.Server: packet-level noise is dropped while state/health lines
// reach the daemon log.
func TestTsnetLogfFiltersPacketNoise(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p := New(WithAuthKey("tskey-auth-test"), WithStateDir(nonTmpDir(t)))
	t.Cleanup(func() { _ = p.Close() })

	if _, err := p.ensureTsnet(); err != nil {
		t.Fatalf("ensureTsnet: %v", err)
	}
	if p.tsServer == nil || p.tsServer.Logf == nil {
		t.Fatal("ensureTsnet did not install a Logf filter")
	}

	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })

	p.tsServer.Logf("magicsock: disco: received ping from %s", "peer")
	p.tsServer.Logf("state: %s", "Running")

	out := buf.String()
	if strings.Contains(out, "magicsock") {
		t.Fatalf("packet noise reached the log: %q", out)
	}
	if !strings.Contains(out, "tsnet: state: Running") {
		t.Fatalf("state line was filtered out: %q", out)
	}
}
