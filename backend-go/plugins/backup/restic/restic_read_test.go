package restic_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/types"
	"air-traffic-control/backend/plugins/backup/restic"
)

// captureRunner is an in-process, scripted plugin.Runner: it records the last
// command it was given and returns a canned response. Nothing is executed.
type captureRunner struct {
	output  string
	err     error
	command string
	calls   int
}

func (r *captureRunner) RunCommand(_ context.Context, command string) (string, error) {
	r.calls++
	r.command = command
	return r.output, r.err
}

// resticPlugin returns the registered backup/restic plugin instance.
func resticPlugin(t *testing.T) *restic.Plugin {
	t.Helper()
	registered, ok := plugin.Get(restic.PluginID)
	if !ok {
		t.Fatalf("backup/restic plugin is not registered")
	}
	p, ok := registered.(*restic.Plugin)
	if !ok {
		t.Fatalf("registered backup/restic plugin has type %T", registered)
	}
	return p
}

func TestRead_NilRunner(t *testing.T) {
	_, err := resticPlugin(t).Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("Read(nil runner) error = %v, want runner is nil", err)
	}
}

func TestRead_UsesOverridesForRepoAndPassword(t *testing.T) {
	runner := &captureRunner{output: "[]"}

	data, err := resticPlugin(t).Read(context.Background(), runner, plugin.HostFacts{
		OSFamily: "linux",
		Overrides: map[string]string{
			"resticRepo":     "/srv/restic custom",
			"resticPassword": "pa'ss",
		},
	})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}

	m := data.(map[string]any)
	if m["repo"] != "/srv/restic custom" {
		t.Errorf("repo = %v, want /srv/restic custom", m["repo"])
	}
	if runner.calls != 1 {
		t.Errorf("runner calls = %d, want 1", runner.calls)
	}
	if !strings.Contains(runner.command, "RESTIC_PASSWORD='pa'\\''ss'") {
		t.Errorf("command %q does not contain the single-quote-escaped password", runner.command)
	}
	if !strings.Contains(runner.command, "-r '/srv/restic custom'") {
		t.Errorf("command %q does not contain the overridden repository", runner.command)
	}
	if !strings.Contains(runner.command, "snapshots --json") {
		t.Errorf("command %q does not list snapshots as json", runner.command)
	}
}

func TestRead_ParsesSnapshotPayload(t *testing.T) {
	// A partial payload: the first snapshot carries a summary, the second omits
	// optional fields entirely.
	const payload = `[
		{"id":"full-id-1","short_id":"abc1234","time":"2026-10-19T10:00:00Z","hostname":"node1","paths":["/data"],"tags":["daily"],"summary":{"total_bytes_processed":2147483648}},
		{"id":"full-id-2","short_id":"def5678"}
	]`

	data, err := resticPlugin(t).Read(context.Background(), &captureRunner{output: payload}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}

	snapshots, ok := data.(map[string]any)["snapshots"].([]types.ResticSnapshot)
	if !ok {
		t.Fatalf("snapshots has type %T, want []types.ResticSnapshot", data.(map[string]any)["snapshots"])
	}
	if len(snapshots) != 2 {
		t.Fatalf("len(snapshots) = %d, want 2", len(snapshots))
	}
	first := snapshots[0]
	if first.ID != "full-id-1" || first.ShortID != "abc1234" || first.Hostname != "node1" {
		t.Errorf("unexpected first snapshot: %+v", first)
	}
	if first.Size != "2.0 GiB" {
		t.Errorf("first snapshot size = %q, want 2.0 GiB", first.Size)
	}
	if first.Deduplication != "verified" {
		t.Errorf("first snapshot deduplication = %q, want verified", first.Deduplication)
	}
	if len(first.Paths) != 1 || first.Paths[0] != "/data" || len(first.Tags) != 1 || first.Tags[0] != "daily" {
		t.Errorf("unexpected first snapshot paths/tags: %+v", first)
	}
	if second := snapshots[1]; second.Size != "" || second.Hostname != "" || second.Deduplication != "verified" {
		t.Errorf("unexpected second snapshot: %+v", second)
	}
}

func TestRead_NullPayloadIsEmptySnapshotList(t *testing.T) {
	data, err := resticPlugin(t).Read(context.Background(), &captureRunner{output: "null"}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if snapshots, ok := data.(map[string]any)["snapshots"].([]types.ResticSnapshot); !ok || len(snapshots) != 0 {
		t.Errorf("snapshots = %v, want an empty snapshot list for a null payload", data.(map[string]any)["snapshots"])
	}
}

func TestRead_ReturnsErrorPayloadWhenRunnerFails(t *testing.T) {
	runner := &captureRunner{err: errors.New("ssh: connect to host node1 port 22: connection refused")}

	data, err := resticPlugin(t).Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() must surface runner failures in the payload, got error %v", err)
	}

	m := data.(map[string]any)
	msg, _ := m["error"].(string)
	if !strings.Contains(msg, "failed to list restic snapshots") || !strings.Contains(msg, "connection refused") {
		t.Errorf("error payload = %q, want wrapped runner failure", msg)
	}
	if snapshots, ok := m["snapshots"].([]any); !ok || len(snapshots) != 0 {
		t.Errorf("snapshots = %v, want empty []any", m["snapshots"])
	}
	if m["repo"] != restic.DefaultRepoPath {
		t.Errorf("repo = %v, want %q", m["repo"], restic.DefaultRepoPath)
	}
}

func TestRead_UsesPersistedGlobalRepository(t *testing.T) {
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore() error = %v", err)
	}
	previous := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(previous)
		_ = store.Close()
	})
	if err := store.Save(restic.SettingsPageID, map[string]any{restic.FieldRepoPath: "/datacenter/restic"}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	runner := &captureRunner{output: "[]"}
	data, err := resticPlugin(t).Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if got := data.(map[string]any)["repo"]; got != "/datacenter/restic" {
		t.Errorf("repo = %v, want the persisted global default /datacenter/restic", got)
	}
	if !strings.Contains(runner.command, "-r '/datacenter/restic'") {
		t.Errorf("command %q does not use the persisted global repository", runner.command)
	}
}

func TestRead_MalformedJSON(t *testing.T) {
	cases := map[string]string{
		"empty":     "",
		"truncated": `[{"id":`,
		"object":    `{"snapshots":[]}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			data, err := resticPlugin(t).Read(context.Background(), &captureRunner{output: payload}, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("Read() must surface parse failures in the payload, got error %v", err)
			}
			m := data.(map[string]any)
			msg, _ := m["error"].(string)
			if !strings.Contains(msg, "failed to parse restic json") {
				t.Errorf("error payload = %q, want parse failure", msg)
			}
			if snapshots, ok := m["snapshots"].([]any); !ok || len(snapshots) != 0 {
				t.Errorf("snapshots = %v, want empty []any", m["snapshots"])
			}
		})
	}
}
