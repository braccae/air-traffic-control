package clock

import (
	"context"
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

func withSettings(t *testing.T, values map[string]any) {
	t.Helper()
	store := settingsframework.NewMemoryStore()
	if err := store.Save(SettingsPageID, values); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	old := settingsAdapter
	settingsAdapter = func() *settingsframework.StoreAdapter {
		return settingsframework.NewStoreAdapter(store)
	}
	t.Cleanup(func() { settingsAdapter = old })
}

func TestMetaCompatibleRequirements(t *testing.T) {
	p := New()
	meta := p.Meta()
	want := plugin.Meta{
		ID:          "system/clock",
		Kind:        plugin.KindSystem,
		Name:        "clock",
		Label:       "Clock & Time Sync",
		Icon:        "sync",
		Order:       20,
		Description: "Host clock, timezone, RTC and NTP synchronization status",
	}
	if meta != want {
		t.Fatalf("meta = %+v, want %+v", meta, want)
	}
	if !p.Compatible(plugin.HostFacts{OSFamily: "linux"}) || !p.Compatible(plugin.HostFacts{}) {
		t.Errorf("expected non-windows hosts to be compatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Errorf("expected windows to be incompatible")
	}
	req := p.Requirements()
	if !slices.Contains(req.ControllerCollections, "community.general") {
		t.Errorf("controller collections = %v", req.ControllerCollections)
	}
	if len(req.HostPackages) != 0 {
		t.Errorf("host packages should be empty, got %v", req.HostPackages)
	}
}

func TestRegistration(t *testing.T) {
	if _, ok := plugin.Get(PluginID); !ok {
		t.Fatalf("%s is not registered", PluginID)
	}
	found := false
	for _, candidate := range plugin.List() {
		if candidate.Meta().ID == PluginID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("%s missing from plugin.List()", PluginID)
	}
}

func TestCollectionScheduleAndSchema(t *testing.T) {
	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindSystem); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "clock" || schema.Description == "" {
		t.Errorf("unexpected schema: %+v", schema)
	}
}

func TestContextMenuEntries(t *testing.T) {
	p := New()
	entries := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "linux"})
	if len(entries) < 3 {
		t.Fatalf("expected at least 3 entries, got %+v", entries)
	}
	byAction := make(map[string]plugin.ContextMenuEntry, len(entries))
	for _, entry := range entries {
		byAction[entry.Action] = entry
	}
	for _, action := range []string{"set-timezone", "set-ntp", "set-time"} {
		if _, ok := byAction[action]; !ok {
			t.Errorf("missing context menu action %q in %+v", action, entries)
		}
	}
	if danger := byAction["set-time"]; !danger.Danger || danger.ConfirmPrompt == "" {
		t.Errorf("set-time should be a confirmed danger action: %+v", danger)
	}
	if got := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "windows"}); got != nil {
		t.Errorf("expected nil entries for windows, got %+v", got)
	}
}

func TestSettingsPage(t *testing.T) {
	p := New()
	page := p.CategorizedSettingsPage()
	if page.ID != SettingsPageID || page.Scope != newapi.SettingsScopeDatacenter || page.Category != "system" {
		t.Fatalf("unexpected categorized page: %+v", page)
	}
	if legacy := p.SettingsPage(); legacy.ID != SettingsPageID {
		t.Fatalf("legacy settings page id = %q", legacy.ID)
	}
	fields := make(map[string]plugin.SettingsField, len(page.Fields))
	for _, field := range page.Fields {
		fields[field.Name] = field
	}
	tz, ok := fields["defaultTimezone"]
	if !ok || tz.Type != plugin.SettingsFieldString || tz.Default != "UTC" {
		t.Errorf("unexpected defaultTimezone field: %+v", tz)
	}
	manual, ok := fields["allowManualTimeSet"]
	if !ok || manual.Type != plugin.SettingsFieldBool || manual.Default != false {
		t.Errorf("unexpected allowManualTimeSet field: %+v", manual)
	}
}

func TestValidateActionTimezoneAndNTP(t *testing.T) {
	p := New()
	h := plugin.HostFacts{OSFamily: "linux"}
	tests := []struct {
		name    string
		action  string
		opts    map[string]any
		wantErr string
	}{
		{name: "timezone valid", action: "set-timezone", opts: map[string]any{"timezone": "America/New_York"}},
		{name: "timezone UTC", action: "set-timezone", opts: map[string]any{"timezone": "UTC"}},
		{name: "timezone offset", action: "set-timezone", opts: map[string]any{"timezone": "Etc/GMT+5"}},
		{name: "case insensitive action", action: "SET-TIMEZONE", opts: map[string]any{"timezone": "UTC"}},
		{name: "timezone absent uses default", action: "set-timezone"},
		{name: "timezone empty uses default", action: "set-timezone", opts: map[string]any{"timezone": ""}},
		{name: "timezone dot dot", action: "set-timezone", opts: map[string]any{"timezone": "America/../etc"}, wantErr: ".."},
		{name: "timezone space", action: "set-timezone", opts: map[string]any{"timezone": "America/New York"}, wantErr: "invalid timezone"},
		{name: "timezone semicolon", action: "set-timezone", opts: map[string]any{"timezone": "UTC;rm -rf /"}, wantErr: "invalid timezone"},
		{name: "timezone leading dash", action: "set-timezone", opts: map[string]any{"timezone": "-UTC"}, wantErr: "invalid timezone"},
		{name: "timezone non string", action: "set-timezone", opts: map[string]any{"timezone": 42}, wantErr: "must be a string"},
		{name: "ntp missing enabled", action: "set-ntp", wantErr: "enabled"},
		{name: "ntp true", action: "set-ntp", opts: map[string]any{"enabled": true}},
		{name: "ntp false", action: "set-ntp", opts: map[string]any{"enabled": false}},
		{name: "ntp string", action: "set-ntp", opts: map[string]any{"enabled": "true"}},
		{name: "ntp bad string", action: "set-ntp", opts: map[string]any{"enabled": "perhaps"}, wantErr: "enabled"},
		{name: "ntp non bool", action: "set-ntp", opts: map[string]any{"enabled": 42}, wantErr: "enabled"},
		{name: "unknown", action: "frobnicate", wantErr: "unsupported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := p.ValidateAction(h, tt.action, tt.opts)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateActionSetTime(t *testing.T) {
	p := New()
	h := plugin.HostFacts{OSFamily: "linux"}

	if err := p.ValidateAction(h, "set-time", map[string]any{"time": "2026/12/19 13:04:05"}); err == nil {
		t.Fatal("expected a format error")
	}
	err := p.ValidateAction(h, "set-time", map[string]any{"time": "2026-12-19 13:04:05"})
	if err == nil || !strings.Contains(err.Error(), "allowManualTimeSet") {
		t.Fatalf("manual time should be blocked by default, got %v", err)
	}

	withSettings(t, map[string]any{"allowManualTimeSet": true})
	if err := p.ValidateAction(h, "set-time", map[string]any{"time": "2026-12-19 13:04:05"}); err != nil {
		t.Fatalf("unexpected error with allowManualTimeSet: %v", err)
	}
	if err := p.ValidateAction(h, "set-time", map[string]any{"time": "19/12/2026"}); err == nil {
		t.Fatal("expected a format error even when manual time is allowed")
	}
}

func TestActionsProjection(t *testing.T) {
	p := New()
	mgmt := p.ManagementActions()
	actions := p.Actions()
	if len(mgmt) != 3 || len(actions) != len(mgmt) {
		t.Fatalf("management actions = %d, actions = %d", len(mgmt), len(actions))
	}
	names := make([]string, 0, len(actions))
	for _, action := range actions {
		names = append(names, action.Name)
	}
	for _, want := range []string{"set-timezone", "set-ntp", "set-time"} {
		if !slices.Contains(names, want) {
			t.Errorf("missing action %q in %v", want, names)
		}
	}
	if mgmt[0].Category != newapi.ActionCategoryConfiguration || !mgmt[0].Idempotent {
		t.Errorf("set-timezone should be an idempotent configuration action: %+v", mgmt[0])
	}
	if mgmt[2].Category != newapi.ActionCategoryLifecycle || !mgmt[2].Dangerous {
		t.Errorf("set-time should be a dangerous lifecycle action: %+v", mgmt[2])
	}
}

func TestCompileTimezone(t *testing.T) {
	p := New()
	h := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	t.Run("explicit", func(t *testing.T) {
		task, err := p.Compile(h, "set-timezone", map[string]any{"timezone": "Europe/Berlin"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(task.Steps) != 1 || task.Steps[0].Module != "community.general.timezone" {
			t.Fatalf("unexpected steps: %+v", task.Steps)
		}
		if task.Steps[0].Params["name"] != "Europe/Berlin" {
			t.Fatalf("params = %+v", task.Steps[0].Params)
		}
	})

	t.Run("default from settings", func(t *testing.T) {
		withSettings(t, map[string]any{"defaultTimezone": "Europe/Paris"})
		task, err := p.Compile(h, "set-timezone", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if task.Steps[0].Params["name"] != "Europe/Paris" {
			t.Fatalf("params = %+v", task.Steps[0].Params)
		}
	})

	t.Run("default UTC without settings", func(t *testing.T) {
		task, err := p.Compile(h, "set-timezone", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if task.Steps[0].Params["name"] != "UTC" {
			t.Fatalf("params = %+v", task.Steps[0].Params)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		if _, err := p.Compile(h, "set-timezone", map[string]any{"timezone": "bad tz"}); err == nil {
			t.Fatal("expected a validation error")
		}
	})
}

func TestCompileNTPAndTime(t *testing.T) {
	p := New()
	h := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	task, err := p.Compile(h, "set-ntp", map[string]any{"enabled": true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.command" {
		t.Fatalf("module = %q", step.Module)
	}
	argv, ok := step.Params["argv"].([]string)
	if !ok || !slices.Equal(argv, []string{"timedatectl", "set-ntp", "true"}) {
		t.Fatalf("argv = %#v", step.Params["argv"])
	}

	task, err = p.Compile(h, "SET-NTP", map[string]any{"enabled": false})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if argv := task.Steps[0].Params["argv"].([]string); !slices.Equal(argv, []string{"timedatectl", "set-ntp", "false"}) {
		t.Fatalf("argv = %#v", argv)
	}

	if _, err := p.Compile(h, "set-time", map[string]any{"time": "2026-12-19 13:04:05"}); err == nil {
		t.Fatal("expected set-time to be blocked by default")
	}

	withSettings(t, map[string]any{"allowManualTimeSet": true})
	task, err = p.Compile(h, "set-time", map[string]any{"time": "2026-12-19 13:04:05"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if argv := task.Steps[0].Params["argv"].([]string); !slices.Equal(argv, []string{"timedatectl", "set-time", "2026-12-19 13:04:05"}) {
		t.Fatalf("argv = %#v", argv)
	}
}

// Coverage note: Compile's defensive default branch (clock.go:437) is
// unreachable from the fake runner or any other caller: Compile validates
// first and ValidateAction already returns an error for unknown actions
// (clock.go:349-350), so the switch can never fall through to it. It remains
// as a safeguard for actions added to one function but not the other.
func TestCompileTask(t *testing.T) {
	p := New()
	ctx := context.Background()
	h := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	task, err := p.CompileTask(ctx, h, newapi.TaskRequest{Action: "set-ntp", Params: map[string]any{"enabled": true}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if task.Steps[0].Module != "ansible.builtin.command" {
		t.Fatalf("unexpected task: %+v", task)
	}

	task, err = p.CompileTask(ctx, h, newapi.TaskRequest{Params: map[string]any{"action": "set-timezone", "timezone": "UTC"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if task.Steps[0].Module != "community.general.timezone" {
		t.Fatalf("unexpected task: %+v", task)
	}

	if _, err := p.CompileTask(ctx, h, newapi.TaskRequest{}); err == nil {
		t.Fatal("expected an error when no action is given")
	}
}
