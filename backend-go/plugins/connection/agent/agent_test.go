package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/agent"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	_ "air-traffic-control/backend/plugins/all"
	agentconn "air-traffic-control/backend/plugins/connection/agent"
)

type fakeSession struct {
	info     agent.SessionInfo
	commands []string
	output   string
	err      error
	files    map[string][]byte
}

func (f *fakeSession) RunCommand(_ context.Context, cmd string) (string, error) {
	f.commands = append(f.commands, cmd)
	return f.output, f.err
}

func (f *fakeSession) ReadFile(_ context.Context, path string, _ int64) ([]byte, error) {
	content, ok := f.files[path]
	if !ok {
		return nil, errors.New("no such file")
	}
	return content, nil
}

func (f *fakeSession) WriteFile(_ context.Context, path string, content []byte, _ os.FileMode, _ bool) (int64, error) {
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[path] = content
	return int64(len(content)), nil
}

func (f *fakeSession) Info() agent.SessionInfo { return f.info }

type fakeSource struct {
	byHost map[string]agentconn.Session
}

func (s *fakeSource) Session(hostID string) (agentconn.Session, bool) {
	session, ok := s.byHost[hostID]
	return session, ok
}

func testInfo(hostID string) agent.SessionInfo {
	return agent.SessionInfo{
		ID:                  "session-1",
		HostID:              hostID,
		AgentVersion:        "1.2.3",
		Platform:            "linux/amd64",
		Capabilities:        []string{"exec", "file_read"},
		WireGuardAddress:    "10.99.0.2",
		ConnectedAt:         time.Unix(1700000000, 0).UTC(),
		LastHeartbeat:       time.Unix(1700000060, 0).UTC(),
		CertificateSerial:   "ABC123",
		CertificateNotAfter: time.Unix(1700003600, 0).UTC(),
		RemoteAddr:          "10.99.0.2:51234",
	}
}

func TestPluginRegistration(t *testing.T) {
	raw, ok := plugin.Get(agentconn.PluginID)
	if !ok {
		t.Fatalf("%s is not registered", agentconn.PluginID)
	}
	meta := raw.Meta()
	if meta.Kind != plugin.KindConnection || meta.Name != "agent" || meta.ID != agentconn.PluginID {
		t.Errorf("unexpected meta: %+v", meta)
	}
	if meta.Order != 15 {
		t.Errorf("order = %d, want 15 (after local, before ssh)", meta.Order)
	}
}

func TestCompatibleIsOptIn(t *testing.T) {
	p := agentconn.New()
	cases := []struct {
		name  string
		facts plugin.HostFacts
		want  bool
	}{
		{"default ssh host", plugin.HostFacts{HostRoute: "10.0.0.5", ActiveConnection: "connection/ssh"}, false},
		{"plain route", plugin.HostFacts{HostRoute: "10.0.0.5"}, false},
		{"active connection", plugin.HostFacts{ActiveConnection: agentconn.PluginID}, true},
		{"connection override", plugin.HostFacts{Overrides: map[string]string{"connection": agentconn.PluginID}}, true},
		{"agent managed flag", plugin.HostFacts{Overrides: map[string]string{"agent_managed": "TRUE"}}, true},
		{"other override", plugin.HostFacts{Overrides: map[string]string{"agent_managed": "no"}}, false},
	}
	for _, tc := range cases {
		if got := p.Compatible(tc.facts); got != tc.want {
			t.Errorf("%s: Compatible = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSettingsAndCollectionContracts(t *testing.T) {
	p := agentconn.New()
	page := p.CategorizedSettingsPage()
	if page.ID != agentconn.SettingsPageID || page.Category != "connection" || page.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("unexpected settings page: %+v", page)
	}
	if err := settingsframework.ValidateSchema(page.SettingsPage); err != nil {
		t.Fatalf("ValidateSchema: %v", err)
	}
	if err := newapi.ValidateCategorizedSettingsPage(page); err != nil {
		t.Fatalf("ValidateCategorizedSettingsPage: %v", err)
	}
	wanted := map[string]bool{
		agentconn.FieldEnabled:                   false,
		agentconn.FieldListenAddress:             false,
		agentconn.FieldServerName:                false,
		agentconn.FieldCADirectory:               false,
		agentconn.FieldCertificateTTLHours:       false,
		agentconn.FieldEnrollmentTokenTTLMinutes: false,
		agentconn.FieldMaxInflight:               false,
		agentconn.FieldRequestsPerMinute:         false,
		agentconn.FieldAuditLogPath:              false,
		agentconn.FieldExecTimeoutSeconds:        false,
		agentconn.FieldMaxOutputBytes:            false,
	}
	for _, field := range page.Fields {
		wanted[field.Name] = true
	}
	for name, found := range wanted {
		if !found {
			t.Errorf("settings page is missing field %q", name)
		}
	}

	schedule := p.CollectionSchedule()
	if schedule.Interval != 60*time.Second || schedule.TTL != 60*time.Second {
		t.Errorf("collection schedule = %+v, want 60s", schedule)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "connection" {
		t.Errorf("collection schema = %+v", schema)
	}
}

func TestNewRunnerRequiresLiveSession(t *testing.T) {
	p := agentconn.NewWithSessionSource(&fakeSource{})
	if _, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a"}); err == nil || !strings.Contains(err.Error(), "no live agent session") {
		t.Fatalf("NewRunner without a session = %v, want an explicit error", err)
	}
	if _, err := p.NewRunner(plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "no node ID") {
		t.Fatalf("NewRunner without a host ID = %v", err)
	}
}

func TestRunnerRoutesCommands(t *testing.T) {
	session := &fakeSession{info: testInfo("node-a"), output: "command output"}
	other := &fakeSession{info: testInfo("node-b"), output: "other output"}
	source := &fakeSource{byHost: map[string]agentconn.Session{"node-a": session, "node-b": other}}
	p := agentconn.NewWithSessionSource(source)

	runner, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a"})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	out, err := runner.RunCommand(context.Background(), "uptime")
	if err != nil || out != "command output" {
		t.Fatalf("RunCommand = %q, %v", out, err)
	}
	if len(session.commands) != 1 || session.commands[0] != "uptime" {
		t.Errorf("session commands = %v", session.commands)
	}

	// A per-host override may point at a different enrolled agent.
	overrideRunner, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a", Overrides: map[string]string{agentconn.OverrideAgentHostID: "node-b"}})
	if err != nil {
		t.Fatalf("NewRunner with override: %v", err)
	}
	if out, _ := overrideRunner.RunCommand(context.Background(), "hostname"); out != "other output" {
		t.Errorf("override output = %q, want other output", out)
	}
}

func TestRunnerFailsWhenSessionDisappears(t *testing.T) {
	source := &fakeSource{byHost: map[string]agentconn.Session{"node-a": &fakeSession{}}}
	p := agentconn.NewWithSessionSource(source)
	runner, err := p.NewRunner(plugin.HostFacts{NodeID: "node-a"})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	delete(source.byHost, "node-a")
	if _, err := runner.RunCommand(context.Background(), "uptime"); !errors.Is(err, agent.ErrHostNotFound) {
		t.Fatalf("RunCommand after disconnect = %v, want ErrHostNotFound", err)
	}
}

func TestProbeAndRead(t *testing.T) {
	ctx := context.Background()
	empty := agentconn.NewWithSessionSource(&fakeSource{})

	detection, err := empty.Probe(ctx, nil, plugin.HostFacts{NodeID: "node-a"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if detection.Detected || detection.Status != "OFFLINE" || detection.Error == "" {
		t.Errorf("Probe without a session = %+v, want OFFLINE with an error", detection)
	}
	if _, err := empty.Read(ctx, nil, plugin.HostFacts{NodeID: "node-a"}); err == nil {
		t.Error("Read without a session should fail loudly")
	}

	session := &fakeSession{info: testInfo("node-a")}
	live := agentconn.NewWithSessionSource(&fakeSource{byHost: map[string]agentconn.Session{"node-a": session}})
	detection, err = live.Probe(ctx, nil, plugin.HostFacts{NodeID: "node-a"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !detection.Detected || detection.Status != "ONLINE" || !strings.Contains(detection.Details, "1.2.3") || !strings.Contains(detection.Details, "10.99.0.2") {
		t.Errorf("Probe with a session = %+v", detection)
	}

	payload, err := live.Read(ctx, nil, plugin.HostFacts{NodeID: "node-a"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	m, ok := payload.(map[string]any)
	if !ok {
		t.Fatalf("Read payload = %T", payload)
	}
	conn, ok := m["connection"].(map[string]any)
	if !ok {
		t.Fatalf("connection payload = %T", m["connection"])
	}
	if conn["hostId"] != "node-a" || conn["status"] != "ONLINE" || conn["wireguardAddress"] != "10.99.0.2" || conn["agentVersion"] != "1.2.3" {
		t.Errorf("unexpected connection payload: %+v", conn)
	}
}

func TestDialIsNotSupported(t *testing.T) {
	p := agentconn.New()
	if _, err := p.Dial(context.Background(), "tcp", "10.0.0.5:22"); err == nil || !strings.Contains(err.Error(), "does not provide raw dialing") {
		t.Fatalf("Dial = %v, want an explicit unsupported error", err)
	}
}

// installSettingsStore wires a temporary SQLite settings store as the global
// store and restores the previous one when the test ends.
func installSettingsStore(t *testing.T) *plugin.SettingsStore {
	t.Helper()
	old := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(old)
		_ = store.Close()
	})
	return store
}

func TestEffectiveServerConfig(t *testing.T) {
	store := installSettingsStore(t)

	if agentconn.AgentEnabled() {
		t.Fatal("the agent must be disabled by default")
	}
	defaults := agentconn.EffectiveServerConfig()
	if defaults.Listen != agentconn.DefaultListenAddress || defaults.CADir != agentconn.DefaultCADirectory {
		t.Errorf("unexpected defaults: %+v", defaults)
	}
	if defaults.CertificateTTL != 24*time.Hour || defaults.RequestsPerMinute != agentconn.DefaultRequestsPerMinute {
		t.Errorf("unexpected default TTL/rate: %+v", defaults)
	}

	if err := store.Save(agentconn.SettingsPageID, map[string]any{
		agentconn.FieldEnabled:                   true,
		agentconn.FieldListenAddress:             "0.0.0.0:19091",
		agentconn.FieldCADirectory:               "/var/lib/atc-agent-ca",
		agentconn.FieldCertificateTTLHours:       2,
		agentconn.FieldEnrollmentTokenTTLMinutes: 15,
		agentconn.FieldMaxInflight:               8,
		agentconn.FieldRequestsPerMinute:         500,
		agentconn.FieldExecTimeoutSeconds:        45,
		agentconn.FieldMaxOutputBytes:            4096,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	cfg := agentconn.EffectiveServerConfig()
	if !agentconn.AgentEnabled() {
		t.Error("expected the agent to be enabled from settings")
	}
	if cfg.Listen != "0.0.0.0:19091" || cfg.CADir != "/var/lib/atc-agent-ca" {
		t.Errorf("settings not applied: %+v", cfg)
	}
	if cfg.CertificateTTL != 2*time.Hour || cfg.EnrollmentTokenTTL != 15*time.Minute {
		t.Errorf("TTLs not applied: %+v", cfg)
	}
	if cfg.MaxInflight != 8 || cfg.RequestsPerMinute != 500 || cfg.ExecTimeout != 45*time.Second || cfg.MaxOutputBytes != 4096 {
		t.Errorf("limits not applied: %+v", cfg)
	}

	// Environment overrides win for deployment-time configuration.
	t.Setenv(agentconn.EnvListen, "10.99.0.1:18091")
	t.Setenv(agentconn.EnvEnabled, "false")
	if got := agentconn.EffectiveServerConfig().Listen; got != "10.99.0.1:18091" {
		t.Errorf("listen = %q, want the environment override", got)
	}
	if agentconn.AgentEnabled() {
		t.Error("ATC_AGENT_ENABLED=false must disable the agent")
	}
}
