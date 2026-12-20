package wireguard

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// coverSettings installs a temporary settings store for the duration of a test
// and restores the previous global store on cleanup.
func coverSettings(t *testing.T, values map[string]any) *plugin.SettingsStore {
	t.Helper()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "cover-settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	old := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(old)
		_ = store.Close()
	})
	if values != nil {
		if err := store.Save(SettingsPageID, values); err != nil {
			t.Fatalf("Save settings: %v", err)
		}
	}
	return store
}

func TestCoverSettingsFallbacks(t *testing.T) {
	// An empty defaultInterface falls back to wg0. StringOrDefault already
	// substitutes the default for an empty stored value, so the guard in
	// defaultInterfaceName (wireguard.go:142-144) stays a documented ceiling.
	coverSettings(t, map[string]any{"defaultInterface": "", "handshakeStaleMinutes": 0})

	if got := defaultInterfaceName(); got != "wg0" {
		t.Errorf("defaultInterfaceName() = %q, want wg0", got)
	}
	// A non-positive threshold disables staleness marking (wireguard.go:154-156).
	if got := handshakeStaleAfter(); got != 0 {
		t.Errorf("handshakeStaleAfter() = %v, want 0", got)
	}
}

func TestCoverProbeLookupError(t *testing.T) {
	runner := &fakeRunner{errs: map[string]error{"command -v wg": errors.New("exec: wg not found")}}
	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "wg lookup failed") {
		t.Errorf("unexpected detection: %+v", det)
	}
}

func TestCoverReadErrorPaths(t *testing.T) {
	p := New()
	ctx := context.Background()

	// Empty dump, then the interface listing itself fails.
	listFails := &fakeRunner{
		responses: map[string]string{"wg show all dump": ""},
		errs:      map[string]error{"wg show interfaces": errors.New("permission denied")},
	}
	if _, err := p.Read(ctx, listFails, plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "wg show interfaces failed") {
		t.Errorf("expected interface listing error, got %v", err)
	}

	// Malformed dump surfaces the parser error unchanged.
	badDump := &fakeRunner{responses: map[string]string{"wg show all dump": "wg0\ttoo\tfew\n"}}
	if _, err := p.Read(ctx, badDump, plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "wg dump line 1") {
		t.Errorf("expected parse error, got %v", err)
	}
}

func TestCoverValidateActionArms(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{}

	if err := p.ValidateAction(facts, "add_peer", map[string]any{
		"interface":  "bad name!",
		"publicKey":  fixturePublicKey,
		"allowedIps": "10.0.0.0/24",
	}); err == nil || !strings.Contains(err.Error(), "invalid WireGuard interface name") {
		t.Errorf("peer bad interface: %v", err)
	}

	// Whitespace passes the required-option check but trims to empty.
	if err := p.ValidateAction(facts, "add_peer", map[string]any{
		"publicKey":  fixturePublicKey,
		"allowedIps": "   ",
	}); err == nil || !strings.Contains(err.Error(), "allowedIps is required") {
		t.Errorf("add_peer blank allowedIps: %v", err)
	}

	if err := p.ValidateAction(facts, "set_listen_port", map[string]any{
		"interface": "!",
		"port":      51820,
	}); err == nil || !strings.Contains(err.Error(), "invalid WireGuard interface name") {
		t.Errorf("set_listen_port bad interface: %v", err)
	}

	// The enum check in ValidateManagementOptions rejects an unknown method
	// first, so the wireguard-specific arm (wireguard.go:504-507) is a
	// documented ceiling.
	if err := p.ValidateAction(facts, "bring_up", map[string]any{
		"interface": "wg0",
		"method":    "nonsense",
	}); err == nil || !strings.Contains(err.Error(), "not in allowed enum") {
		t.Errorf("unknown method: %v", err)
	}
}

func TestCoverCompileSaveSteps(t *testing.T) {
	p := New()

	atc, err := p.Compile(plugin.HostFacts{}, "configure_atc_peer", map[string]any{
		"interface":  "wg0",
		"publicKey":  fixturePublicKey,
		"allowedIps": "10.99.0.0/24",
		"save":       true,
	})
	if err != nil {
		t.Fatalf("configure_atc_peer save: %v", err)
	}
	if len(atc.Steps) != 2 {
		t.Fatalf("expected wg set + save steps, got %+v", atc.Steps)
	}
	if argv := argvOf(t, atc.Steps[1]); len(argv) != 3 || argv[0] != "wg-quick" || argv[1] != "save" || argv[2] != "wg0" {
		t.Errorf("save argv = %v", argv)
	}

	port, err := p.Compile(plugin.HostFacts{}, "set_listen_port", map[string]any{
		"interface": "wg0",
		"port":      51821,
		"save":      true,
	})
	if err != nil {
		t.Fatalf("set_listen_port save: %v", err)
	}
	if len(port.Steps) != 2 {
		t.Fatalf("expected listen-port + save steps, got %+v", port.Steps)
	}

	// save_config validation returns early, so the compile-time interface
	// check is the only guard (wireguard.go:739-742).
	if _, err := p.Compile(plugin.HostFacts{}, "save_config", map[string]any{"interface": "!"}); err == nil || !strings.Contains(err.Error(), "invalid WireGuard interface name") {
		t.Errorf("save_config bad interface: %v", err)
	}
}

func TestCoverResolveHelpers(t *testing.T) {
	if _, _, err := resolveKeepalive(map[string]any{"persistentKeepalive": true}, false); err == nil || !strings.Contains(err.Error(), "invalid persistentKeepalive") {
		t.Errorf("keepalive coercion: %v", err)
	}

	if _, _, _, _, _, _, err := resolveATCPeer(map[string]any{"interface": "!"}); err == nil || !strings.Contains(err.Error(), "invalid WireGuard interface name") {
		t.Errorf("ATC bad interface: %v", err)
	}
	if _, _, _, _, _, _, err := resolveATCPeer(map[string]any{"publicKey": "nope"}); err == nil || !strings.Contains(err.Error(), "invalid WireGuard public key") {
		t.Errorf("ATC bad key: %v", err)
	}
	if _, _, _, _, _, _, err := resolveATCPeer(map[string]any{"publicKey": fixturePublicKey}); err == nil || !strings.Contains(err.Error(), "allowed IPs are not configured") {
		t.Errorf("ATC missing allowed IPs: %v", err)
	}
	if _, _, _, _, _, _, err := resolveATCPeer(map[string]any{"publicKey": fixturePublicKey, "allowedIps": "nope"}); err == nil || !strings.Contains(err.Error(), "invalid allowed IP") {
		t.Errorf("ATC invalid allowed IPs: %v", err)
	}
	if _, _, _, _, _, _, err := resolveATCPeer(map[string]any{"publicKey": fixturePublicKey, "allowedIps": "10.0.0.0/24", "endpoint": "nohost"}); err == nil || !strings.Contains(err.Error(), "invalid endpoint") {
		t.Errorf("ATC invalid endpoint: %v", err)
	}
}

func TestCoverOptionCoercion(t *testing.T) {
	if got := optString(nil, "x"); got != "" {
		t.Errorf("optString(nil) = %q, want empty", got)
	}

	intCases := []struct {
		raw  any
		want int
		ok   bool
	}{
		{int64(3), 3, true},
		{2.0, 2, true},
		{1.5, 0, false},
		{true, 0, false},
	}
	for _, tc := range intCases {
		got, err := coerceInt(tc.raw)
		if (err == nil) != tc.ok {
			t.Errorf("coerceInt(%v) error = %v, want ok=%v", tc.raw, err, tc.ok)
		}
		if tc.ok && got != tc.want {
			t.Errorf("coerceInt(%v) = %d, want %d", tc.raw, got, tc.want)
		}
	}

	boolCases := []struct {
		raw  any
		def  bool
		want bool
	}{
		{"TRUE", false, true},
		{"no", true, false},
		{"off", true, false},
		{2.0, false, true},
		{1, false, true},
		{"unparseable", true, true},
	}
	for _, tc := range boolCases {
		if got := coerceBoolDefault(tc.raw, tc.def); got != tc.want {
			t.Errorf("coerceBoolDefault(%v, %v) = %v, want %v", tc.raw, tc.def, got, tc.want)
		}
	}
}

func TestCoverParseErrorArms(t *testing.T) {
	if _, err := ParseWgDump("\tfoo\n"); err == nil || !strings.Contains(err.Error(), "empty interface name") {
		t.Errorf("empty interface name: %v", err)
	}

	badTx := "wg0\t(none)\t(none)\t0\toff\n" +
		"wg0\t" + fixturePeerKey + "\t(none)\t(none)\t10.0.0.1/32\t0\t0\tNaN\toff\n"
	if _, err := ParseWgDump(badTx); err == nil || !strings.Contains(err.Error(), "invalid transfer-tx") {
		t.Errorf("bad transfer-tx: %v", err)
	}
}

func TestCoverParseHelperArms(t *testing.T) {
	if got := splitAllowedIPs(""); len(got) != 0 {
		t.Errorf("splitAllowedIPs(\"\") = %v", got)
	}
	if got := splitAllowedIPs("(none)"); len(got) != 0 {
		t.Errorf("splitAllowedIPs(\"(none)\") = %v", got)
	}

	if err := validateInterfaceName(""); err == nil || !strings.Contains(err.Error(), "interface name is required") {
		t.Errorf("validateInterfaceName(\"\"): %v", err)
	}
	if err := validateWireGuardKey(""); err == nil || !strings.Contains(err.Error(), "public key is required") {
		t.Errorf("validateWireGuardKey(\"\"): %v", err)
	}
	if err := validateEndpoint(":1234"); err == nil || !strings.Contains(err.Error(), "host is empty") {
		t.Errorf("validateEndpoint(\":1234\"): %v", err)
	}
	if err := validateEndpoint("bad_host!:1234"); err == nil || !strings.Contains(err.Error(), "invalid endpoint host") {
		t.Errorf("validateEndpoint(bad host): %v", err)
	}

	if got, err := normalizeAllowedIPs(" ,10.0.0.0/8"); err != nil || got != "10.0.0.0/8" {
		t.Errorf("normalizeAllowedIPs empty part = %q, %v", got, err)
	}
	for _, raw := range []string{"", ","} {
		if _, err := normalizeAllowedIPs(raw); err == nil || !strings.Contains(err.Error(), "at least one CIDR") {
			t.Errorf("normalizeAllowedIPs(%q): %v", raw, err)
		}
	}
}
