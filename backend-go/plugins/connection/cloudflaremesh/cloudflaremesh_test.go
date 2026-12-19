package cloudflaremesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

type fakeRunner struct {
	outputs map[string]string
	errs    map[string]error
	calls   []string
}

func (f *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if err, ok := f.errs[cmd]; ok {
		return f.outputs[cmd], err
	}
	if out, ok := f.outputs[cmd]; ok {
		return out, nil
	}
	return "", fmt.Errorf("unexpected command: %s", cmd)
}

func connectedRunner() *fakeRunner {
	return &fakeRunner{outputs: map[string]string{
		warpStatusCommand: "Status update: Connected\nwarp-cli 2026.9.1.0\n",
		hostnameCommand:   "web-server\n",
	}}
}

func TestMeta(t *testing.T) {
	meta := New().Meta()
	if meta.ID != SettingsPageID || meta.Kind != plugin.KindConnection || meta.Name != "cloudflaremesh" {
		t.Fatalf("meta = %+v", meta)
	}
	if meta.Label == "" || meta.Description == "" || meta.Icon == "" {
		t.Fatalf("meta is missing display fields: %+v", meta)
	}
}

func TestCompatible(t *testing.T) {
	cases := []struct {
		name  string
		facts plugin.HostFacts
		want  bool
	}{
		{"active connection", plugin.HostFacts{ActiveConnection: SettingsPageID}, true},
		{"provider override", plugin.HostFacts{Overrides: map[string]string{OverrideProvider: "cloudflare"}}, true},
		{"provider override alias", plugin.HostFacts{Overrides: map[string]string{OverrideProvider: "Cloudflare-Mesh"}}, true},
		{"mesh override", plugin.HostFacts{Overrides: map[string]string{OverrideMesh: "true"}}, true},
		{"connection override", plugin.HostFacts{Overrides: map[string]string{"connection": SettingsPageID}}, true},
		{"tailscale range alone is ambiguous", plugin.HostFacts{ActiveConnection: "connection/tailscale", HostRoute: "100.96.0.5"}, false},
		{"tailscale provider", plugin.HostFacts{Overrides: map[string]string{OverrideProvider: "tailscale"}}, false},
		{"empty", plugin.HostFacts{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := New().Compatible(tc.facts); got != tc.want {
				t.Fatalf("Compatible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	if len(req.HostPackages["apt"]) == 0 || req.HostPackages["apt"][0] != "cloudflare-mesh" {
		t.Fatalf("apt requirements = %+v", req.HostPackages)
	}
	if len(req.HostPackages["dnf"]) == 0 || req.HostPackages["dnf"][0] != "cloudflare-mesh" {
		t.Fatalf("dnf requirements = %+v", req.HostPackages)
	}
}

func TestCollectionContract(t *testing.T) {
	p := New()
	schedule := p.CollectionSchedule()
	if schedule.TTL <= 0 || schedule.Interval <= 0 {
		t.Fatalf("schedule = %+v", schedule)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "connection" {
		t.Fatalf("schema = %+v", schema)
	}
}

func TestSettingsPage(t *testing.T) {
	page := New().SettingsPage()
	if page.ID != SettingsPageID {
		t.Fatalf("page ID = %q", page.ID)
	}
	byName := map[string]plugin.SettingsField{}
	for _, f := range page.Fields {
		byName[f.Name] = f
	}
	for _, want := range []string{FieldAccountID, FieldAPIToken, FieldTeamName, FieldNodeName} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("settings page has no %q field: %+v", want, page.Fields)
		}
	}
	token := byName[FieldAPIToken]
	if !plugin.IsSecretField(token) {
		t.Fatalf("api token must be a secret field: %+v", token)
	}
	if token.Default != nil {
		t.Fatalf("api token must not carry a default: %v", token.Default)
	}
}

// withSettingsStore installs a temporary settings store process-wide for the
// duration of a test and restores the previous one afterwards.
func withSettingsStore(t *testing.T) *plugin.SettingsStore {
	t.Helper()
	previous := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(previous)
		_ = store.Close()
	})
	return store
}

func TestEffectiveSettings(t *testing.T) {
	store := withSettingsStore(t)
	t.Setenv(EnvAccountID, "env-account")
	t.Setenv(EnvAPIToken, "env-token")
	t.Setenv(EnvTeamName, "env-team")

	// Environment is the fallback when nothing is persisted.
	cfg := New().effectiveSettings(plugin.HostFacts{})
	if cfg.AccountID != "env-account" || cfg.APIToken != "env-token" || cfg.TeamName != "env-team" {
		t.Fatalf("env settings = %+v", cfg)
	}

	if err := store.Save(SettingsPageID, map[string]any{
		FieldAccountID: "stored-account",
		FieldAPIToken:  "stored-token",
		FieldTeamName:  "stored-team",
		FieldNodeName:  "stored-node",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	cfg = New().effectiveSettings(plugin.HostFacts{})
	if cfg.AccountID != "stored-account" || cfg.APIToken != "stored-token" || cfg.TeamName != "stored-team" || cfg.NodeName != "stored-node" {
		t.Fatalf("stored settings = %+v", cfg)
	}

	// A per-host node name override wins over the datacenter setting.
	cfg = New().effectiveSettings(plugin.HostFacts{Overrides: map[string]string{OverrideNodeName: "host-node"}})
	if cfg.NodeName != "host-node" {
		t.Fatalf("node name = %q", cfg.NodeName)
	}

	// A mask echoed back from the UI is never used as a real secret.
	if err := store.Save(SettingsPageID, map[string]any{FieldAPIToken: plugin.MaskedSecretValue(FieldAPIToken)}); err != nil {
		t.Fatalf("Save mask: %v", err)
	}
	cfg = New().effectiveSettings(plugin.HostFacts{})
	if cfg.APIToken != "env-token" {
		t.Fatalf("masked token resolved to %q, want the env fallback", cfg.APIToken)
	}
}

func TestProbe(t *testing.T) {
	cases := []struct {
		name       string
		runner     *fakeRunner
		detected   bool
		status     string
		wantErrSub string
	}{
		{
			name:     "connected",
			runner:   connectedRunner(),
			detected: true,
			status:   "CONNECTED",
		},
		{
			name: "disconnected",
			runner: &fakeRunner{outputs: map[string]string{
				warpStatusCommand: "Status update: Disconnected\nwarp-cli 2026.9.1.0\n",
			}},
			detected: true,
			status:   "DISCONNECTED",
		},
		{
			name: "missing client",
			runner: &fakeRunner{
				outputs: map[string]string{warpStatusCommand: "warp-cli: command not found\n"},
				errs:    map[string]error{warpStatusCommand: errors.New("exit status 127")},
			},
			detected:   false,
			status:     "UNAVAILABLE",
			wantErrSub: "command not found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			det, err := New().Probe(context.Background(), tc.runner, meshFacts())
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if det.Detected != tc.detected || det.Status != tc.status {
				t.Fatalf("detection = %+v", det)
			}
			if tc.wantErrSub != "" && !strings.Contains(det.Error, tc.wantErrSub) {
				t.Fatalf("error = %q, want %q", det.Error, tc.wantErrSub)
			}
		})
	}
}

func TestProbeWithoutRunnerFailsLoudlyWithoutSSHTransport(t *testing.T) {
	prev := lookupConnectionPlugin
	lookupConnectionPlugin = func(string) (plugin.Plugin, bool) { return nil, false }
	t.Cleanup(func() { lookupConnectionPlugin = prev })

	det, err := New().Probe(context.Background(), nil, meshFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || !strings.Contains(det.Error, "connection/ssh") {
		t.Fatalf("detection = %+v", det)
	}
}

func TestReadCombinesClientAndAPI(t *testing.T) {
	store := withSettingsStore(t)
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAccountID, "")
	t.Setenv(EnvTeamName, "")
	if err := store.Save(SettingsPageID, map[string]any{
		FieldAccountID: "acct-123",
		FieldAPIToken:  "read-secret-token",
		FieldTeamName:  "acme",
		FieldNodeName:  "web",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	srv := fakeMeshAPI{
		nodes: []map[string]any{
			{"id": "node-1", "name": "web", "status": "healthy"},
			{"id": "node-2", "name": "db", "status": "down"},
		},
		connections:    []map[string]any{{"id": "replica-1", "ha_status": "active"}},
		routes:         []map[string]any{{"id": "route-1", "network": "10.0.0.0/24", "tunnel_id": "node-1"}},
		hostnameRoutes: []map[string]any{},
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	payload, err := New().Read(context.Background(), connectedRunner(), meshFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	raw := mustJSON(t, payload)
	if strings.Contains(raw, "read-secret-token") {
		t.Fatalf("read payload leaked the API token: %s", raw)
	}

	root, ok := payload.(map[string]any)["connection"].(map[string]any)
	if !ok {
		t.Fatalf("payload has no connection root: %#v", payload)
	}
	if root["provider"] != "cloudflare-mesh" || root["plugin"] != SettingsPageID {
		t.Fatalf("root = %#v", root)
	}
	client, _ := root["client"].(warpClientStatus)
	if !client.Connected || client.Status != "Connected" {
		t.Fatalf("client = %+v", client)
	}

	api, _ := root["api"].(meshAPIStatus)
	if !api.Configured || !api.Matched || api.Node == nil || api.Node.ID != "node-1" {
		t.Fatalf("api = %+v", api)
	}
	if len(api.Peers) != 1 || api.Peers[0].ID != "node-2" {
		t.Fatalf("peers = %+v", api.Peers)
	}
	if len(api.Routes) != 1 || api.Routes[0].Network != "10.0.0.0/24" {
		t.Fatalf("routes = %+v", api.Routes)
	}
	if api.Identity != "warp_connector@acme.cloudflareaccess.com" {
		t.Fatalf("identity = %q", api.Identity)
	}
}

func TestReadWithoutAPIConfigurationReportsItHonestly(t *testing.T) {
	withSettingsStore(t)
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAPITokenAlias, "")
	t.Setenv(EnvAccountID, "")

	payload, err := New().Read(context.Background(), connectedRunner(), meshFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	root := payload.(map[string]any)["connection"].(map[string]any)
	api := root["api"].(meshAPIStatus)
	if api.Configured {
		t.Fatalf("api reported configured without credentials: %+v", api)
	}
	if !strings.Contains(api.Error, "not configured") {
		t.Fatalf("api error = %q", api.Error)
	}
}

func TestReadAPIErrorKeepsClientData(t *testing.T) {
	store := withSettingsStore(t)
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAccountID, "")
	if err := store.Save(SettingsPageID, map[string]any{
		FieldAccountID: "acct-123",
		FieldAPIToken:  "read-secret-token",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	srv := fakeMeshAPI{
		nodesStatus: 401,
		nodes:       `{"success":false,"errors":[{"code":10000,"message":"bad credentials"}]}`,
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	payload, err := New().Read(context.Background(), connectedRunner(), meshFacts())
	if err != nil {
		t.Fatalf("Read must keep the healthy client half: %v", err)
	}
	root := payload.(map[string]any)["connection"].(map[string]any)
	api := root["api"].(meshAPIStatus)
	if !strings.Contains(api.Error, "bad credentials") {
		t.Fatalf("api error = %q", api.Error)
	}
	if !root["client"].(warpClientStatus).Connected {
		t.Fatalf("client data lost")
	}
}

func TestReadFailsWhenBothSourcesFail(t *testing.T) {
	store := withSettingsStore(t)
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAccountID, "")
	if err := store.Save(SettingsPageID, map[string]any{
		FieldAccountID: "acct-123",
		FieldAPIToken:  "read-secret-token",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	srv := fakeMeshAPI{
		nodesStatus: 401,
		nodes:       `{"success":false,"errors":[{"code":10000,"message":"bad credentials"}]}`,
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	runner := &fakeRunner{
		outputs: map[string]string{warpStatusCommand: "warp-cli: command not found\n"},
		errs:    map[string]error{warpStatusCommand: errors.New("exit status 127")},
	}
	_, err := New().Read(context.Background(), runner, meshFacts())
	if err == nil {
		t.Fatal("expected an error when both sources fail")
	}
	if !strings.Contains(err.Error(), "bad credentials") || !strings.Contains(err.Error(), "exit status 127") {
		t.Fatalf("err = %v", err)
	}
}

func TestDial(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			_ = conn.Close()
		}
	}()

	conn, err := New().Dial(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	_ = conn.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New().Dial(ctx, "tcp", listener.Addr().String()); err == nil {
		t.Fatal("Dial with a cancelled context must fail")
	}
}

type fakeConnectionPlugin struct{}

func (f *fakeConnectionPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: "connection/ssh", Kind: plugin.KindConnection, Name: "ssh"}
}
func (f *fakeConnectionPlugin) Compatible(plugin.HostFacts) bool  { return true }
func (f *fakeConnectionPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (f *fakeConnectionPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}
func (f *fakeConnectionPlugin) NewRunner(plugin.HostFacts) (plugin.Runner, error) {
	return &fakeRunner{}, nil
}

func TestNewRunnerDelegatesToSSHTransport(t *testing.T) {
	prev := lookupConnectionPlugin
	fake := &fakeConnectionPlugin{}
	lookupConnectionPlugin = func(id string) (plugin.Plugin, bool) {
		if id == "connection/ssh" {
			return fake, true
		}
		return nil, false
	}
	t.Cleanup(func() { lookupConnectionPlugin = prev })

	runner, err := New().NewRunner(meshFacts())
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if runner == nil {
		t.Fatal("nil runner")
	}

	if _, err := New().GetClient(meshFacts()); err == nil || !strings.Contains(err.Error(), "interactive ssh clients") {
		t.Fatalf("GetClient err = %v", err)
	}
	// EvictClient on a transport without an evictor must be a no-op.
	New().EvictClient(meshFacts())
}

func TestNewRunnerFailsWithoutSSHTransport(t *testing.T) {
	prev := lookupConnectionPlugin
	lookupConnectionPlugin = func(string) (plugin.Plugin, bool) { return nil, false }
	t.Cleanup(func() { lookupConnectionPlugin = prev })

	_, err := New().NewRunner(meshFacts())
	if err == nil || !strings.Contains(err.Error(), "connection/ssh") {
		t.Fatalf("err = %v", err)
	}
}

// guard against accidentally dropping the JSON contract of the read payload.
func TestReadPayloadIsJSONSerializable(t *testing.T) {
	payload := map[string]any{
		"connection": map[string]any{
			"client": warpClientStatus{},
			"api":    meshAPIStatus{},
		},
	}
	if _, err := json.Marshal(payload); err != nil {
		t.Fatalf("marshal: %v", err)
	}
}
