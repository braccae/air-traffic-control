package wineventlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/winshell"
)

// fakeRunner implements only plugin.Runner, so winshell exercises the
// encoded-command path. It records the decoded script it received.
type fakeRunner struct {
	out     string
	err     error
	scripts []string
}

func (r *fakeRunner) RunCommand(_ context.Context, command string) (string, error) {
	script, err := winshell.DecodeCommand(command)
	if err != nil {
		r.scripts = append(r.scripts, command)
		return "", err
	}
	r.scripts = append(r.scripts, script)
	return r.out, r.err
}

// fakePowerShellRunner implements winshell.PowerShellRunner natively, like the
// WinRM connection plugin, and records the untouched script.
type fakePowerShellRunner struct {
	result  winshell.Result
	err     error
	scripts []string
}

func (r *fakePowerShellRunner) RunCommand(_ context.Context, _ string) (string, error) {
	return r.result.Stdout, r.err
}

func (r *fakePowerShellRunner) RunPowerShell(_ context.Context, script string) (winshell.Result, error) {
	r.scripts = append(r.scripts, script)
	return r.result, r.err
}

func windowsFacts(overrides map[string]string) plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "win-1",
		OSFamily:         "windows",
		HostRoute:        "10.20.0.4",
		ActiveConnection: "connection/winrm",
		Overrides:        overrides,
	}
}

func payload(t *testing.T, data any) map[string]any {
	t.Helper()
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("payload type = %T, want map[string]any", data)
	}
	return m
}

func payloadEntries(t *testing.T, data any) []Entry {
	t.Helper()
	entries, ok := payload(t, data)["entries"].([]Entry)
	if !ok {
		t.Fatalf("entries type = %T, want []Entry (never null)", payload(t, data)["entries"])
	}
	return entries
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(encoded)
}

func TestPlugin_Metadata(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindLogs || meta.Name != "wineventlog" || meta.Order != 20 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Label == "" || meta.Icon == "" || meta.Description == "" {
		t.Fatalf("incomplete meta: %+v", meta)
	}

	for _, family := range []string{"windows", " Windows ", "WINDOWS"} {
		if !p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("Compatible(%q) = false, want true", family)
		}
	}
	for _, family := range []string{"linux", "darwin", "router_switch", ""} {
		if p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("Compatible(%q) = true, want false", family)
		}
	}

	reqs := p.Requirements()
	if len(reqs.HostPackages) != 0 || len(reqs.ControllerCollections) != 0 {
		t.Fatalf("Requirements = %+v, want none (PowerShell is built in)", reqs)
	}

	if schedule := p.CollectionSchedule(); schedule != newapi.DefaultScheduleForKind(plugin.KindLogs) || !schedule.Realtime {
		t.Fatalf("unexpected collection schedule: %+v", schedule)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "entries" {
		t.Fatalf("unexpected collection schema: %+v", schema)
	}
}

func TestPlugin_SettingsPage(t *testing.T) {
	p := New()
	categorized := p.CategorizedSettingsPage()
	legacy := p.SettingsPage()
	if categorized.ID != SettingsPageID || legacy.ID != SettingsPageID {
		t.Fatalf("settings page IDs = %q / %q", categorized.ID, legacy.ID)
	}
	if categorized.Scope != plugin.SettingsScopeDatacenter || categorized.Category != string(plugin.KindLogs) {
		t.Fatalf("unexpected settings scope/category: %+v", categorized)
	}
	if len(legacy.Fields) != 4 || len(legacy.Fields) != len(categorized.SettingsPage.Fields) {
		t.Fatalf("legacy fields = %d, categorized = %d, want 4", len(legacy.Fields), len(categorized.SettingsPage.Fields))
	}
	defaults := map[string]any{}
	for _, field := range legacy.Fields {
		defaults[field.Name] = field.Default
	}
	if defaults["defaultLog"] != DefaultLog || defaults["defaultLines"] != DefaultLines {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}
	if _, ok := defaults["defaultLevel"]; !ok {
		t.Fatalf("missing defaultLevel: %+v", defaults)
	}
	if _, ok := defaults["defaultProvider"]; !ok {
		t.Fatalf("missing defaultProvider: %+v", defaults)
	}
}

func TestRead_DefaultScriptAndPayload(t *testing.T) {
	out := `{"TimeCreated":"2024-01-02T03:04:05.1234567Z","Id":7000,"LevelDisplayName":"Information","ProviderName":"Service Control Manager","Message":"started"}`
	r := &fakeRunner{out: out}
	data, err := New().Read(context.Background(), r, windowsFacts(nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(r.scripts) != 1 {
		t.Fatalf("scripts = %d, want 1", len(r.scripts))
	}
	script := r.scripts[0]
	for _, want := range []string{"$ErrorActionPreference = 'Stop'", "LogName = 'System'", "Get-WinEvent -FilterHashtable $f -MaxEvents 100", "ConvertTo-Json -Depth 3 -Compress"} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	for _, forbidden := range []string{"$f.Level", "$f.ProviderName"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("unfiltered script must not contain %q:\n%s", forbidden, script)
		}
	}

	got := payload(t, data)
	if got["log"] != "System" || got["provider"] != "" || got["count"] != 1 || got["truncated"] != false {
		t.Fatalf("unexpected payload: %+v", got)
	}
	if levels, ok := got["levels"].([]string); !ok || len(levels) != 0 {
		t.Fatalf("levels = %#v, want empty []string", got["levels"])
	}
	entries := payloadEntries(t, data)
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[0].ID != 7000 || entries[0].Level != "Information" || entries[0].Provider != "Service Control Manager" || entries[0].Message != "started" {
		t.Fatalf("unexpected entry: %+v", entries[0])
	}
	if entries[0].Time != "2024-01-02T03:04:05.1234567Z" {
		t.Fatalf("time = %q", entries[0].Time)
	}
}

func TestRead_OverridesAreValidatedAndQuoted(t *testing.T) {
	r := &fakeRunner{out: ""}
	data, err := New().Read(context.Background(), r, windowsFacts(map[string]string{
		"log":      "  Microsoft-Windows-Sysmon/Operational ",
		"level":    " Error, WARNING ,error ",
		"provider": " Service Control Manager ",
		"lines":    " 250 ",
	}))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	script := r.scripts[0]
	for _, want := range []string{
		"LogName = 'Microsoft-Windows-Sysmon/Operational'",
		"$f.Level = @(2,3)",
		"$f.ProviderName = 'Service Control Manager'",
		"-MaxEvents 250",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	got := payload(t, data)
	if got["log"] != "Microsoft-Windows-Sysmon/Operational" || got["provider"] != "Service Control Manager" {
		t.Fatalf("payload = %+v", got)
	}
	if levels := got["levels"].([]string); len(levels) != 2 || levels[0] != "error" || levels[1] != "warning" {
		t.Fatalf("levels = %#v, want [error warning]", levels)
	}
}

func TestRead_NativePowerShellRunner(t *testing.T) {
	r := &fakePowerShellRunner{result: winshell.Result{Stdout: `[{"TimeCreated":"2024-01-02T00:00:00Z","Id":1,"Message":"a"},{"TimeCreated":"2024-01-03T00:00:00Z","Id":2,"Message":"b"}]`}}
	data, err := New().Read(context.Background(), r, windowsFacts(nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(r.scripts) != 1 || !strings.Contains(r.scripts[0], "Get-WinEvent") {
		t.Fatalf("native runner did not receive the raw script: %#v", r.scripts)
	}
	entries := payloadEntries(t, data)
	if len(entries) != 2 || entries[0].ID != 2 || entries[1].ID != 1 {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestRead_NoMatchingEventsIsEmptyPayload(t *testing.T) {
	tests := []struct {
		name string
		out  string
	}{
		{name: "empty output", out: ""},
		{name: "null output", out: "null"},
		{name: "empty array", out: "[]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakePowerShellRunner{result: winshell.Result{Stdout: tt.out}}
			data, err := New().Read(context.Background(), r, windowsFacts(nil))
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			entries := payloadEntries(t, data)
			if entries == nil || len(entries) != 0 {
				t.Fatalf("entries = %#v, want a non-nil empty slice", entries)
			}
			got := payload(t, data)
			if got["count"] != 0 || got["truncated"] != false {
				t.Fatalf("payload = %+v, want count 0 and truncated false", got)
			}
		})
	}
}

func TestReadScript_NoMatchingEventsGuard(t *testing.T) {
	r := &fakeRunner{out: ""}
	if _, err := New().Read(context.Background(), r, windowsFacts(nil)); err != nil {
		t.Fatalf("Read: %v", err)
	}
	script := r.scripts[0]
	for _, want := range []string{
		"try {",
		"} catch {",
		"$_.FullyQualifiedErrorId -notlike 'NoMatchingEvents*'",
		"Get-WinEvent -FilterHashtable $f",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "-ErrorAction SilentlyContinue") {
		t.Errorf("script must not swallow errors silently:\n%s", script)
	}
}

// filterHashtableKeys parses the `$f = @{ ... }` line into its filter keys, so
// assertions do not depend on key order or spacing.
func filterHashtableKeys(t *testing.T, script string) []string {
	t.Helper()
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "$f = @{") {
			continue
		}
		body := strings.TrimSuffix(strings.TrimPrefix(line, "$f = @{"), "}")
		keys := make([]string, 0, 2)
		for _, pair := range strings.Split(body, ";") {
			if key, _, ok := strings.Cut(pair, "="); ok {
				keys = append(keys, strings.TrimSpace(key))
			}
		}
		return keys
	}
	t.Fatalf("script has no $f hashtable:\n%s", script)
	return nil
}

// TestReadScript_MaxEventsIsAParameter pins the hardware-test regression:
// MaxEvents is a Get-WinEvent parameter, not a FilterHashtable key. Inside the
// hashtable it matched nothing and the NoMatchingEvents catch hid the bug.
func TestReadScript_MaxEventsIsAParameter(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		want      string
	}{
		{name: "default limit", overrides: nil, want: "-MaxEvents 100"},
		{name: "override limit", overrides: map[string]string{"lines": "42"}, want: "-MaxEvents 42"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{out: ""}
			if _, err := New().Read(context.Background(), r, windowsFacts(tt.overrides)); err != nil {
				t.Fatalf("Read: %v", err)
			}
			script := r.scripts[0]
			if want := "Get-WinEvent -FilterHashtable $f " + tt.want; !strings.Contains(script, want) {
				t.Fatalf("script missing %q:\n%s", want, script)
			}
			keys := filterHashtableKeys(t, script)
			hasLogName := false
			for _, key := range keys {
				if key == "LogName" {
					hasLogName = true
				}
				if key == "MaxEvents" {
					t.Fatalf("MaxEvents must not be a FilterHashtable key:\n%s", script)
				}
			}
			if !hasLogName {
				t.Fatalf("hashtable keys = %v, want a LogName filter", keys)
			}
		})
	}
}

func TestRead_Decoding(t *testing.T) {
	long := `{"TimeCreated":"2024-01-02T03:04:05Z","Id":1,"Unknown":{"nested":true},"Message":"ok"}`
	tests := []struct {
		name    string
		out     string
		want    []Entry
		wantErr string
	}{
		{name: "empty output", out: "  \n\t ", want: []Entry{}},
		{name: "bom and whitespace", out: "\ufeff  ", want: []Entry{}},
		{name: "null output", out: "null", want: []Entry{}},
		{name: "empty array", out: "[]", want: []Entry{}},
		{name: "single object", out: `{"Id":7,"Message":"one"}`, want: []Entry{{ID: 7, Message: "one"}}},
		{
			name: "null fields become zero values",
			out:  `{"TimeCreated":null,"Id":null,"LevelDisplayName":null,"ProviderName":null,"Message":null}`,
			want: []Entry{{}},
		},
		{name: "numeric string id", out: `{"Id":"42"}`, want: []Entry{{ID: 42}}},
		{name: "non numeric id is zero", out: `{"Id":"seven"}`, want: []Entry{{}}},
		{name: "unknown fields ignored", out: long, want: []Entry{{Time: "2024-01-02T03:04:05Z", ID: 1, Message: "ok"}}},
		{name: "malformed json", out: `{"Id":`, wantErr: "decode System events"},
		{name: "non object element", out: `[{"Id":1},5]`, wantErr: "decode System events"},
		{name: "top level scalar", out: `"nope"`, wantErr: "decode System events"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{out: tt.out}
			data, err := New().Read(context.Background(), r, windowsFacts(nil))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			got := payloadEntries(t, data)
			if len(got) != len(tt.want) {
				t.Fatalf("entries = %+v, want %+v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("entry %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
			if payload(t, data)["count"] != len(tt.want) {
				t.Errorf("count = %v, want %d", payload(t, data)["count"], len(tt.want))
			}
		})
	}
}

func TestRead_InvalidOptionsRunNoScript(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		wantErr   string
	}{
		{"log invalid character", map[string]string{"log": "System!"}, "invalid Windows event log name"},
		{"log starts with a digit", map[string]string{"log": "1System"}, "invalid Windows event log name"},
		{"level unknown", map[string]string{"level": "bogus"}, "invalid Windows event level"},
		{"level partially unknown", map[string]string{"level": "error,bogus"}, "invalid Windows event level"},
		{"level empty item", map[string]string{"level": "error,"}, "invalid Windows event level"},
		{"level too many", map[string]string{"level": "critical,error,warning,information,verbose,critical"}, "at most 5 levels"},
		{"provider invalid start", map[string]string{"provider": "-Provider"}, "invalid Windows event provider"},
		{"provider quote injection", map[string]string{"provider": "x'; Remove-Item C:\\ -Recurse; '"}, "invalid Windows event provider"},
		{"lines not numeric", map[string]string{"lines": "ten"}, "invalid Windows event count"},
		{"lines zero", map[string]string{"lines": "0"}, "invalid Windows event count"},
		{"lines above cap", map[string]string{"lines": "501"}, "invalid Windows event count"},
		{"lines too many digits", map[string]string{"lines": "1000"}, "invalid Windows event count"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{out: `{"Id":1}`}
			_, err := New().Read(context.Background(), r, windowsFacts(tt.overrides))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
			if !errors.Is(err, plugin.ErrInvalidInput) {
				t.Fatalf("error = %v, want it to wrap plugin.ErrInvalidInput", err)
			}
			if len(r.scripts) != 0 {
				t.Fatalf("runner was called for invalid input: %#v", r.scripts)
			}
		})
	}
}

func TestRead_EntryCapKeepsNewestFirst(t *testing.T) {
	base := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	var b strings.Builder
	b.WriteString("[")
	for i := 0; i < 600; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"TimeCreated":%q,"Id":%d,"Message":"event %d"}`,
			base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339Nano), i, i)
	}
	b.WriteString("]")

	r := &fakeRunner{out: b.String()}
	data, err := New().Read(context.Background(), r, windowsFacts(map[string]string{"lines": "500"}))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	entries := payloadEntries(t, data)
	if len(entries) != MaxEntries {
		t.Fatalf("entries = %d, want %d", len(entries), MaxEntries)
	}
	if entries[0].ID != 599 || entries[len(entries)-1].ID != 100 {
		t.Fatalf("newest first violated: first=%d last=%d", entries[0].ID, entries[len(entries)-1].ID)
	}
	if payload(t, data)["truncated"] != true {
		t.Fatalf("truncated = %v, want true", payload(t, data)["truncated"])
	}
}

func TestRead_MessageCap(t *testing.T) {
	long := strings.Repeat("é", 5000)
	r := &fakeRunner{out: mustJSON(t, []map[string]any{{"Id": 1, "Message": long}})}
	data, err := New().Read(context.Background(), r, windowsFacts(nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	message := payloadEntries(t, data)[0].Message
	if got := utf8.RuneCountInString(message); got != MaxMessageRunes {
		t.Fatalf("message runes = %d, want %d", got, MaxMessageRunes)
	}
	if !strings.HasSuffix(message, truncationSuffix) {
		t.Fatalf("message = %q, want the %q suffix", message[:10], truncationSuffix)
	}
	if payload(t, data)["truncated"] != true {
		t.Fatal("a cut message must set truncated")
	}

	exact := strings.Repeat("a", MaxMessageRunes)
	r = &fakeRunner{out: mustJSON(t, []map[string]any{{"Id": 1, "Message": exact}})}
	data, err = New().Read(context.Background(), r, windowsFacts(nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if message := payloadEntries(t, data)[0].Message; message != exact || payload(t, data)["truncated"] != false {
		t.Fatalf("an exactly capped message must be untouched: len=%d truncated=%v", len(message), payload(t, data)["truncated"])
	}
}

func TestRead_SortOrder(t *testing.T) {
	out := `[
	  {"TimeCreated":"2024-01-02T00:00:00Z","Id":1,"Message":"old"},
	  {"TimeCreated":"","Id":9,"Message":"no time"},
	  {"TimeCreated":"2024-01-03T00:00:00Z","Id":5,"Message":"tie high id"},
	  {"TimeCreated":"2024-01-03T00:00:00Z","Id":3,"Message":"tie low id"},
	  {"TimeCreated":"not a time","Id":8,"Message":"bad time"},
	  {"TimeCreated":"2024-01-02T12:00:00Z","Id":2,"Message":"middle"}
	]`
	r := &fakeRunner{out: out}
	data, err := New().Read(context.Background(), r, windowsFacts(nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	var ids []int
	for _, entry := range payloadEntries(t, data) {
		ids = append(ids, entry.ID)
	}
	want := []int{5, 3, 2, 1, 9, 8}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Fatalf("ids = %v, want %v (newest first, zero time last, id tie-break)", ids, want)
	}
}

func TestRead_RunnerErrors(t *testing.T) {
	sentinel := errors.New("winrm unreachable")
	r := &fakeRunner{err: sentinel}
	_, err := New().Read(context.Background(), r, windowsFacts(nil))
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want wrapped %v", err, sentinel)
	}

	native := &fakePowerShellRunner{result: winshell.Result{Stdout: "partial", Stderr: "access denied", ExitCode: 2}}
	_, err = New().Read(context.Background(), native, windowsFacts(nil))
	if err == nil || !strings.Contains(err.Error(), "exited with code 2") {
		t.Fatalf("error = %v, want a non-zero exit error", err)
	}

	if _, err := New().Read(context.Background(), nil, windowsFacts(nil)); err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("nil runner error = %v", err)
	}
}

func TestRead_GetWinEventFailureStillSurfaces(t *testing.T) {
	native := &fakePowerShellRunner{result: winshell.Result{Stderr: "access denied", ExitCode: 2}}
	_, err := New().Read(context.Background(), native, windowsFacts(nil))
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("error = %v, want the access denied failure", err)
	}

	encoded := &fakeRunner{err: errors.New("powershell exited with code 1: invalid channel")}
	_, err = New().Read(context.Background(), encoded, windowsFacts(nil))
	if err == nil || !strings.Contains(err.Error(), "invalid channel") {
		t.Fatalf("error = %v, want the encoded-path failure", err)
	}
}

func TestProbe(t *testing.T) {
	p := New()

	det, err := p.Probe(context.Background(), nil, windowsFacts(nil))
	if err != nil || det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Fatalf("nil runner detection = %+v, err = %v", det, err)
	}

	det, err = p.Probe(context.Background(), &fakeRunner{err: errors.New("access denied")}, windowsFacts(nil))
	if err != nil || det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "access denied") {
		t.Fatalf("runner error detection = %+v, err = %v", det, err)
	}

	det, err = p.Probe(context.Background(), &fakeRunner{out: "   "}, windowsFacts(nil))
	if err != nil || det.Detected || det.Status != "UNAVAILABLE" || det.Error == "" {
		t.Fatalf("empty output detection = %+v, err = %v", det, err)
	}

	r := &fakeRunner{out: "Get-WinEvent available\n"}
	det, err = p.Probe(context.Background(), r, windowsFacts(nil))
	if err != nil || !det.Detected || det.Status != "Get-WinEvent available" {
		t.Fatalf("success detection = %+v, err = %v", det, err)
	}
	if len(r.scripts) != 1 || !strings.Contains(r.scripts[0], "Get-Command Get-WinEvent") {
		t.Fatalf("probe script = %#v", r.scripts)
	}

	native := &fakePowerShellRunner{result: winshell.Result{Stdout: "Get-WinEvent available"}}
	det, err = p.Probe(context.Background(), native, windowsFacts(nil))
	if err != nil || !det.Detected {
		t.Fatalf("native probe = %+v, err = %v", det, err)
	}
}

// withGlobalSettings installs a temporary process-wide settings store and
// restores the previous one when the test finishes.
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
		if err := store.Save(SettingsPageID, values); err != nil {
			t.Fatalf("Save settings: %v", err)
		}
	}
	plugin.SetGlobalSettingsStore(store)
}

func TestRead_UsesSettingsDefaults(t *testing.T) {
	withGlobalSettings(t, map[string]any{
		"defaultLog":      "Application",
		"defaultLevel":    "warning, error",
		"defaultProvider": "Test Provider",
		"defaultLines":    "42",
	})
	r := &fakeRunner{out: ""}
	data, err := New().Read(context.Background(), r, windowsFacts(map[string]string{}))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	script := r.scripts[0]
	for _, want := range []string{
		"LogName = 'Application'",
		"$f.Level = @(3,2)",
		"$f.ProviderName = 'Test Provider'",
		"-MaxEvents 42",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	if got := payload(t, data); got["log"] != "Application" || got["provider"] != "Test Provider" {
		t.Fatalf("payload = %+v", got)
	}
}

func TestRead_SettingsDefaultsFallBackToConstants(t *testing.T) {
	tests := []struct {
		name   string
		stored string
	}{
		{"zero", "0"},
		{"above cap", "9999"},
		{"not numeric", "many"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withGlobalSettings(t, map[string]any{"defaultLines": tt.stored})
			r := &fakeRunner{out: ""}
			if _, err := New().Read(context.Background(), r, windowsFacts(nil)); err != nil {
				t.Fatalf("Read: %v", err)
			}
			if !strings.Contains(r.scripts[0], "-MaxEvents 100") {
				t.Fatalf("script = %s, want the 100 default", r.scripts[0])
			}
		})
	}

	withGlobalSettings(t, nil)
	r := &fakeRunner{out: ""}
	if _, err := New().Read(context.Background(), r, windowsFacts(nil)); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !strings.Contains(r.scripts[0], "LogName = 'System'") || !strings.Contains(r.scripts[0], "-MaxEvents 100") {
		t.Fatalf("script = %s, want the built-in defaults", r.scripts[0])
	}
}

func TestHelpers(t *testing.T) {
	if got := quotePowerShell("O'Brien"); got != "'O''Brien'" {
		t.Fatalf("quotePowerShell = %q", got)
	}
	if got := quotePowerShell("plain"); got != "'plain'" {
		t.Fatalf("quotePowerShell = %q", got)
	}

	if levels, err := parseLevelFilter("  "); err != nil || len(levels) != 0 {
		t.Fatalf("empty levels = %#v, err = %v", levels, err)
	}
	if levels, err := parseLevelFilter("Verbose,critical,verbose"); err != nil || len(levels) != 2 || levels[0] != "verbose" || levels[1] != "critical" {
		t.Fatalf("levels = %#v, err = %v", levels, err)
	}

	script := buildReadScript("System", nil, "", 100)
	if strings.Contains(script, "$f.Level") || strings.Contains(script, "$f.ProviderName") {
		t.Fatalf("unfiltered script = %s", script)
	}
}
