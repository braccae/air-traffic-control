package wireguard

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func argvOf(t *testing.T, step plugin.TaskStep) []string {
	t.Helper()
	argv, ok := step.Params["argv"].([]string)
	if !ok {
		t.Fatalf("step %q has no []string argv: %+v", step.Name, step.Params)
	}
	return argv
}

func TestCompileInstallTools(t *testing.T) {
	spec, err := New().Compile(plugin.HostFacts{}, "install_tools", nil)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.builtin.package" {
		t.Fatalf("unexpected steps: %+v", spec.Steps)
	}
	if spec.Steps[0].Params["name"] != "wireguard-tools" || spec.Steps[0].Params["state"] != "present" {
		t.Errorf("unexpected params: %+v", spec.Steps[0].Params)
	}
}

func TestCompileInterfaceLifecycle(t *testing.T) {
	p := New()

	up, err := p.Compile(plugin.HostFacts{}, "bring_up", map[string]any{"interface": "wg7"})
	if err != nil {
		t.Fatalf("bring_up: %v", err)
	}
	if len(up.Steps) != 1 || up.Steps[0].Module != "ansible.builtin.systemd_service" {
		t.Fatalf("unexpected bring_up steps: %+v", up.Steps)
	}
	if up.Steps[0].Params["name"] != "wg-quick@wg7" || up.Steps[0].Params["state"] != "started" || up.Steps[0].Params["enabled"] != true {
		t.Errorf("unexpected bring_up params: %+v", up.Steps[0].Params)
	}

	upNoEnable, err := p.Compile(plugin.HostFacts{}, "bring_up", map[string]any{"interface": "wg7", "enable": false})
	if err != nil {
		t.Fatalf("bring_up enable=false: %v", err)
	}
	if upNoEnable.Steps[0].Params["enabled"] != false {
		t.Errorf("expected enabled=false, got %+v", upNoEnable.Steps[0].Params)
	}

	down, err := p.Compile(plugin.HostFacts{}, "bring_down", map[string]any{"interface": "wg7", "disable": true})
	if err != nil {
		t.Fatalf("bring_down: %v", err)
	}
	if down.Steps[0].Params["state"] != "stopped" || down.Steps[0].Params["enabled"] != false {
		t.Errorf("unexpected bring_down params: %+v", down.Steps[0].Params)
	}

	downKeepEnabled, err := p.Compile(plugin.HostFacts{}, "bring_down", map[string]any{"interface": "wg7"})
	if err != nil {
		t.Fatalf("bring_down default: %v", err)
	}
	if _, has := downKeepEnabled.Steps[0].Params["enabled"]; has {
		t.Errorf("bring_down without disable must not touch enabled: %+v", downKeepEnabled.Steps[0].Params)
	}

	quick, err := p.Compile(plugin.HostFacts{}, "bring_up", map[string]any{"interface": "wg7", "method": "wg-quick"})
	if err != nil {
		t.Fatalf("bring_up wg-quick: %v", err)
	}
	if quick.Steps[0].Module != "ansible.builtin.command" {
		t.Fatalf("unexpected module: %s", quick.Steps[0].Module)
	}
	if argv := argvOf(t, quick.Steps[0]); !reflect.DeepEqual(argv, []string{"wg-quick", "up", "wg7"}) {
		t.Errorf("argv = %v", argv)
	}

	quickDown, err := p.Compile(plugin.HostFacts{}, "bring_down", map[string]any{"interface": "wg7", "method": "wg-quick"})
	if err != nil {
		t.Fatalf("bring_down wg-quick: %v", err)
	}
	if argv := argvOf(t, quickDown.Steps[0]); !reflect.DeepEqual(argv, []string{"wg-quick", "down", "wg7"}) {
		t.Errorf("argv = %v", argv)
	}
}

func TestCompilePeerActions(t *testing.T) {
	p := New()
	key := fixturePublicKey

	add, err := p.Compile(plugin.HostFacts{}, "add_peer", map[string]any{
		"interface":  "wg0",
		"publicKey":  key,
		"allowedIps": "10.0.0.2/32, fd00::2/128",
	})
	if err != nil {
		t.Fatalf("add_peer: %v", err)
	}
	if len(add.Steps) != 1 || add.Steps[0].Module != "ansible.builtin.command" {
		t.Fatalf("unexpected add_peer steps: %+v", add.Steps)
	}
	wantAdd := []string{"wg", "set", "wg0", "peer", key, "allowed-ips", "10.0.0.2/32,fd00::2/128", "persistent-keepalive", "25"}
	if argv := argvOf(t, add.Steps[0]); !reflect.DeepEqual(argv, wantAdd) {
		t.Errorf("add argv = %v, want %v", argv, wantAdd)
	}

	set, err := p.Compile(plugin.HostFacts{}, "set_peer", map[string]any{
		"interface": "wg0",
		"publicKey": key,
		"endpoint":  "vpn.example.net:51820",
	})
	if err != nil {
		t.Fatalf("set_peer: %v", err)
	}
	wantSet := []string{"wg", "set", "wg0", "peer", key, "endpoint", "vpn.example.net:51820"}
	if argv := argvOf(t, set.Steps[0]); !reflect.DeepEqual(argv, wantSet) {
		t.Errorf("set argv = %v, want %v", argv, wantSet)
	}

	setKeepalive, err := p.Compile(plugin.HostFacts{}, "set_peer", map[string]any{
		"interface":           "wg0",
		"publicKey":           key,
		"allowedIps":          "+10.9.0.0/16",
		"persistentKeepalive": 0,
	})
	if err != nil {
		t.Fatalf("set_peer keepalive: %v", err)
	}
	wantKeepalive := []string{"wg", "set", "wg0", "peer", key, "allowed-ips", "+10.9.0.0/16", "persistent-keepalive", "0"}
	if argv := argvOf(t, setKeepalive.Steps[0]); !reflect.DeepEqual(argv, wantKeepalive) {
		t.Errorf("keepalive argv = %v, want %v", argv, wantKeepalive)
	}

	remove, err := p.Compile(plugin.HostFacts{}, "remove_peer", map[string]any{
		"interface": "wg0",
		"publicKey": key,
		"save":      true,
	})
	if err != nil {
		t.Fatalf("remove_peer: %v", err)
	}
	if len(remove.Steps) != 2 {
		t.Fatalf("expected wg set + wg-quick save steps, got %+v", remove.Steps)
	}
	if argv := argvOf(t, remove.Steps[0]); !reflect.DeepEqual(argv, []string{"wg", "set", "wg0", "peer", key, "remove"}) {
		t.Errorf("remove argv = %v", argv)
	}
	if argv := argvOf(t, remove.Steps[1]); !reflect.DeepEqual(argv, []string{"wg-quick", "save", "wg0"}) {
		t.Errorf("save argv = %v", argv)
	}
}

func TestCompileConfigureATCPeer(t *testing.T) {
	p := New()
	key := fixturePublicKey

	spec, err := p.Compile(plugin.HostFacts{}, "configure_atc_peer", map[string]any{
		"interface":  "wg0",
		"publicKey":  key,
		"endpoint":   "atc.example.ts.net:51820",
		"allowedIps": "10.99.0.0/24",
	})
	if err != nil {
		t.Fatalf("configure_atc_peer: %v", err)
	}
	want := []string{"wg", "set", "wg0", "peer", key, "allowed-ips", "10.99.0.0/24", "endpoint", "atc.example.ts.net:51820", "persistent-keepalive", "25"}
	if argv := argvOf(t, spec.Steps[0]); !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %v, want %v", argv, want)
	}

	// Missing hub identity: the action fails loudly instead of guessing.
	if _, err := p.Compile(plugin.HostFacts{}, "configure_atc_peer", map[string]any{"interface": "wg0"}); err == nil || !strings.Contains(err.Error(), "atcPublicKey") {
		t.Errorf("expected missing ATC public key error, got %v", err)
	}
}

func TestCompileConfigureATCPeerFromSettings(t *testing.T) {
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	old := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(old)
		_ = store.Close()
	})

	if err := store.Save(SettingsPageID, map[string]any{
		"atcPublicKey":  fixturePublicKey,
		"atcEndpoint":   "hub.example.net:51821",
		"atcAllowedIps": "10.50.0.0/16",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	spec, err := New().Compile(plugin.HostFacts{}, "configure_atc_peer", map[string]any{
		"interface":           "wg2",
		"persistentKeepalive": 0,
	})
	if err != nil {
		t.Fatalf("configure_atc_peer from settings: %v", err)
	}
	want := []string{"wg", "set", "wg2", "peer", fixturePublicKey, "allowed-ips", "10.50.0.0/16", "endpoint", "hub.example.net:51821", "persistent-keepalive", "0"}
	if argv := argvOf(t, spec.Steps[0]); !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %v, want %v", argv, want)
	}
}

func TestCompileListenPortAndSave(t *testing.T) {
	p := New()

	port, err := p.Compile(plugin.HostFacts{}, "set_listen_port", map[string]any{"interface": "wg0", "port": "51821"})
	if err != nil {
		t.Fatalf("set_listen_port: %v", err)
	}
	if argv := argvOf(t, port.Steps[0]); !reflect.DeepEqual(argv, []string{"wg", "set", "wg0", "listen-port", "51821"}) {
		t.Errorf("argv = %v", argv)
	}

	save, err := p.Compile(plugin.HostFacts{}, "save_config", map[string]any{"interface": "wg0"})
	if err != nil {
		t.Fatalf("save_config: %v", err)
	}
	if len(save.Steps) != 1 || !reflect.DeepEqual(argvOf(t, save.Steps[0]), []string{"wg-quick", "save", "wg0"}) {
		t.Errorf("unexpected save steps: %+v", save.Steps)
	}
}

func TestCompileDefaultsInterface(t *testing.T) {
	// No interface option: the datacenter default (wg0 without a settings store) is used.
	spec, err := New().Compile(plugin.HostFacts{}, "bring_up", map[string]any{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if spec.Steps[0].Params["name"] != "wg-quick@wg0" {
		t.Errorf("unexpected unit: %+v", spec.Steps[0].Params)
	}
}

func TestCompileValidationErrors(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{}
	validKey := fixturePublicKey

	cases := []struct {
		name   string
		action string
		opts   map[string]any
		want   string
	}{
		{"missing allowed ips", "add_peer", map[string]any{"publicKey": validKey}, `missing required option "allowedIps"`},
		{"missing key", "add_peer", map[string]any{"allowedIps": "10.0.0.0/24"}, `missing required option "publicKey"`},
		{"bad key", "add_peer", map[string]any{"publicKey": "not-a-key", "allowedIps": "10.0.0.0/24"}, "invalid WireGuard public key"},
		{"bad allowed ip", "add_peer", map[string]any{"publicKey": validKey, "allowedIps": "10.0.0.0"}, "invalid allowed IP"},
		{"bad endpoint", "add_peer", map[string]any{"publicKey": validKey, "allowedIps": "10.0.0.0/24", "endpoint": "no-port"}, "invalid endpoint"},
		{"bad endpoint port", "add_peer", map[string]any{"publicKey": validKey, "allowedIps": "10.0.0.0/24", "endpoint": "host:0"}, "invalid endpoint port"},
		{"bad keepalive", "add_peer", map[string]any{"publicKey": validKey, "allowedIps": "10.0.0.0/24", "persistentKeepalive": 70000}, "invalid persistentKeepalive"},
		{"set peer without mutation", "set_peer", map[string]any{"publicKey": validKey}, "requires at least one"},
		{"bad interface", "bring_up", map[string]any{"interface": "wg0; rm -rf /"}, "invalid WireGuard interface name"},
		{"bad method", "bring_up", map[string]any{"interface": "wg0", "method": "networkmanager"}, "not in allowed enum"},
		{"bad port", "set_listen_port", map[string]any{"interface": "wg0", "port": 0}, "invalid port"},
		{"non-numeric port", "set_listen_port", map[string]any{"interface": "wg0", "port": "abc"}, "invalid port"},
		{"unknown action", "frobnicate", map[string]any{}, "unsupported wireguard action"},
	}
	for _, tc := range cases {
		_, err := p.Compile(facts, tc.action, tc.opts)
		if err == nil {
			t.Errorf("%s: expected an error", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not contain %q", tc.name, err.Error(), tc.want)
		}
	}
}

func TestActionAliasesAndCompileTask(t *testing.T) {
	p := New()
	key := fixturePublicKey

	canonical, err := p.Compile(plugin.HostFacts{}, "set_peer", map[string]any{"interface": "wg0", "publicKey": key, "allowedIps": "10.0.0.0/24"})
	if err != nil {
		t.Fatalf("set_peer: %v", err)
	}
	alias, err := p.Compile(plugin.HostFacts{}, "update_peer", map[string]any{"interface": "wg0", "publicKey": key, "allowedIps": "10.0.0.0/24"})
	if err != nil {
		t.Fatalf("update_peer alias: %v", err)
	}
	if !reflect.DeepEqual(canonical, alias) {
		t.Errorf("alias compiled differently:\n%+v\n%+v", canonical, alias)
	}

	spec, err := p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Type:     newapi.TaskTypePluginAction,
		PluginID: "network/wireguard",
		NodeID:   "node-1",
		Action:   "bring_up",
		Params:   map[string]any{"interface": "wg3"},
	})
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if spec.Steps[0].Params["name"] != "wg-quick@wg3" {
		t.Errorf("unexpected CompileTask steps: %+v", spec.Steps)
	}

	// Action carried inside Params instead of the request field.
	spec, err = p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		NodeID: "node-1",
		Params: map[string]any{"action": "save_config", "interface": "wg3"},
	})
	if err != nil {
		t.Fatalf("CompileTask params action: %v", err)
	}
	if argv := argvOf(t, spec.Steps[0]); !reflect.DeepEqual(argv, []string{"wg-quick", "save", "wg3"}) {
		t.Errorf("argv = %v", argv)
	}

	if _, err := p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{NodeID: "node-1"}); err == nil {
		t.Error("expected error without an action")
	}
}

func TestManagementActionsMatchLegacyActions(t *testing.T) {
	p := New()
	mgmt := p.ManagementActions()
	legacy := p.Actions()
	if len(mgmt) != len(legacy) || len(mgmt) != 9 {
		t.Fatalf("management actions = %d, legacy = %d, want 9", len(mgmt), len(legacy))
	}
	for i, m := range mgmt {
		if m.Name != legacy[i].Name {
			t.Errorf("action %d mismatch: %q vs %q", i, m.Name, legacy[i].Name)
		}
		if !m.Idempotent || len(m.InvalidatesKinds) == 0 || m.InvalidatesKinds[0] != plugin.KindNetwork {
			t.Errorf("unexpected management metadata for %q: %+v", m.Name, m)
		}
	}
}
