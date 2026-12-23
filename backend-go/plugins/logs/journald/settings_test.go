package journald_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// withGlobalSettings installs a temporary process-wide settings store holding
// values for the journald settings page, and restores the previous store when
// the test (or subtest) finishes.
func withGlobalSettings(t *testing.T, values map[string]any) {
	t.Helper()
	old := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })
	if values != nil {
		if err := store.Save("logs/journald", values); err != nil {
			t.Fatalf("Save settings: %v", err)
		}
	}
	plugin.SetGlobalSettingsStore(store)
}

func TestJournaldSettingsPage_LegacyAccessorMatchesCategorizedPage(t *testing.T) {
	p := journaldPlugin(t)
	legacy := p.(plugin.SettingsPageProvider).SettingsPage()
	categorized := p.(newapi.CategorizedSettingsProvider).CategorizedSettingsPage()

	if legacy.ID != "logs/journald" || legacy.ID != categorized.ID {
		t.Errorf("settings page IDs = %q / %q, want logs/journald", legacy.ID, categorized.ID)
	}
	if legacy.Title == "" || len(legacy.Fields) == 0 {
		t.Errorf("legacy settings page is incomplete: %+v", legacy)
	}
	if len(legacy.Fields) != len(categorized.SettingsPage.Fields) {
		t.Errorf("legacy fields = %d, categorized fields = %d; want equal",
			len(legacy.Fields), len(categorized.SettingsPage.Fields))
	}
}

func TestJournaldRead_DefaultLinesSetting(t *testing.T) {
	cases := []struct {
		name   string
		stored string
		want   string
	}{
		{name: "in range value is used", stored: "250", want: "journalctl -n 250 --no-pager -o json"},
		{name: "zero falls back to default", stored: "0", want: "journalctl -n 100 --no-pager -o json"},
		{name: "too large falls back to default", stored: "100000", want: "journalctl -n 100 --no-pager -o json"},
		{name: "non numeric falls back to default", stored: "not-a-number", want: "journalctl -n 100 --no-pager -o json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withGlobalSettings(t, map[string]any{"defaultLines": tc.stored})
			reader := journaldPlugin(t).(plugin.Reader)
			runner := &mockRunner{responses: map[string]string{"journalctl": "line"}}
			if _, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"}); err != nil {
				t.Fatalf("Read: %v", err)
			}
			if runner.lastCmd != tc.want {
				t.Errorf("command = %q, want %q", runner.lastCmd, tc.want)
			}
		})
	}
}

func TestJournaldRead_DefaultPriorityIsNormalized(t *testing.T) {
	withGlobalSettings(t, map[string]any{"defaultPriority": "  WARNING  "})
	reader := journaldPlugin(t).(plugin.Reader)
	runner := &mockRunner{responses: map[string]string{"journalctl": "line"}}
	if _, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if want := "journalctl -n 100 --no-pager -o json -p warning"; runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestJournaldCompile_StoredVacuumDefaults(t *testing.T) {
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	t.Run("stored values are used", func(t *testing.T) {
		withGlobalSettings(t, map[string]any{"defaultVacuumSize": "2G", "defaultVacuumTime": "2weeks"})
		actor := journaldPlugin(t).(plugin.Actor)
		sizeTask, err := actor.Compile(facts, "vacuum_size", nil)
		if err != nil {
			t.Fatalf("Compile vacuum_size: %v", err)
		}
		if got := sizeTask.Steps[0].Params["cmd"]; got != "journalctl --vacuum-size=2G" {
			t.Errorf("vacuum_size cmd = %v", got)
		}
		timeTask, err := actor.Compile(facts, "vacuum_time", nil)
		if err != nil {
			t.Fatalf("Compile vacuum_time: %v", err)
		}
		if got := timeTask.Steps[0].Params["cmd"]; got != "journalctl --vacuum-time=2weeks" {
			t.Errorf("vacuum_time cmd = %v", got)
		}
	})

	t.Run("blank stored values fall back to constants", func(t *testing.T) {
		withGlobalSettings(t, map[string]any{"defaultVacuumSize": "   ", "defaultVacuumTime": ""})
		actor := journaldPlugin(t).(plugin.Actor)
		sizeTask, err := actor.Compile(facts, "vacuum_size", nil)
		if err != nil {
			t.Fatalf("Compile vacuum_size: %v", err)
		}
		if got := sizeTask.Steps[0].Params["cmd"]; got != "journalctl --vacuum-size=500M" {
			t.Errorf("vacuum_size cmd = %v", got)
		}
		timeTask, err := actor.Compile(facts, "vacuum_time", nil)
		if err != nil {
			t.Fatalf("Compile vacuum_time: %v", err)
		}
		if got := timeTask.Steps[0].Params["cmd"]; got != "journalctl --vacuum-time=30d" {
			t.Errorf("vacuum_time cmd = %v", got)
		}
	})
}

func TestJournaldCompile_InvalidStoredVacuumDefaultsAreRejected(t *testing.T) {
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	withGlobalSettings(t, map[string]any{"defaultVacuumSize": "not-a-size"})
	if _, err := journaldPlugin(t).(plugin.Actor).Compile(facts, "vacuum_size", nil); err == nil ||
		!strings.Contains(err.Error(), "invalid journal vacuum size") {
		t.Errorf("vacuum_size error = %v, want invalid size", err)
	}

	withGlobalSettings(t, map[string]any{"defaultVacuumTime": "fortnight"})
	if _, err := journaldPlugin(t).(plugin.Actor).Compile(facts, "vacuum_time", nil); err == nil ||
		!strings.Contains(err.Error(), "invalid journal vacuum time") {
		t.Errorf("vacuum_time error = %v, want invalid time", err)
	}
}
