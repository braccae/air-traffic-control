package clock

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

type fakeResult struct {
	out string
	err error
}

type fakeRunner struct {
	results map[string]fakeResult
	calls   []string
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if res, ok := f.results[cmd]; ok {
		return res.out, res.err
	}
	return "", errors.New("command not found: " + cmd)
}

func newFakeRunner(results map[string]fakeResult) *fakeRunner {
	return &fakeRunner{results: results}
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	h := plugin.HostFacts{OSFamily: "linux"}
	p := New()

	t.Run("nil runner", func(t *testing.T) {
		det, err := p.Probe(ctx, nil, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("timedatectl online", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"command -v timedatectl": {out: " /usr/bin/timedatectl\n"},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "/usr/bin/timedatectl" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("date fallback", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"command -v date": {out: "/usr/bin/date"},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "LIMITED" || !strings.Contains(det.Details, "read-only date") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("nothing available", func(t *testing.T) {
		det, err := p.Probe(ctx, newFakeRunner(nil), h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Error, "timedatectl") || !strings.Contains(det.Error, "date") {
			t.Fatalf("error should name both missing commands: %q", det.Error)
		}
	})
}

func TestReadTimedatectl(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"timedatectl show":   {out: "Timezone=Europe/Berlin\nLocalTime=ignored\nLocalRTC=yes\nCanNTP=yes\nNTP=yes\nNTPSynchronized=no\nnot a pair\n=no-key\n"},
		dateLocalTimeCmd:     {out: "2026-12-19T13:04:05+0100\n"},
		"command -v chronyc": {out: "/usr/bin/chronyc"},
		"command -v ntpq":    {out: "/usr/bin/ntpq"},
	})

	data, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(ClockState)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	if state.Timezone != "Europe/Berlin" {
		t.Errorf("timezone = %q", state.Timezone)
	}
	if state.LocalTime != "2026-12-19T13:04:05+0100" {
		t.Errorf("localTime = %q, want the date command output", state.LocalTime)
	}
	if !state.NTPEnabled || state.NTPSynchronized || !state.RTCInLocalTZ {
		t.Errorf("unexpected booleans: %+v", state)
	}
	if state.NTPClient != "chrony" {
		t.Errorf("ntpClient = %q, want chrony", state.NTPClient)
	}
	if state.Source != "timedatectl" {
		t.Errorf("source = %q", state.Source)
	}
}

func TestReadMalformedTimedatectl(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"timedatectl show": {out: "not a pair\n=\nNTP=maybe\n"},
	})
	data, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("malformed output should not error: %v", err)
	}
	state := data.(ClockState)
	if state.NTPEnabled {
		t.Errorf("malformed boolean should be tolerated as false: %+v", state)
	}
	if state.Source != "timedatectl" {
		t.Errorf("source = %q", state.Source)
	}
}

func TestReadNTPClientPreference(t *testing.T) {
	base := func(extra map[string]fakeResult) map[string]fakeResult {
		m := map[string]fakeResult{
			"timedatectl show": {out: "Timezone=UTC\nNTP=yes\n"},
			dateLocalTimeCmd:   {out: "2026-12-19T13:04:05+0000"},
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	tests := []struct {
		name  string
		extra map[string]fakeResult
		want  string
	}{
		{
			name: "chrony wins over ntpd",
			extra: map[string]fakeResult{
				"command -v chronyc": {out: "/usr/bin/chronyc"},
				"command -v ntpq":    {out: "/usr/bin/ntpq"},
			},
			want: "chrony",
		},
		{
			name:  "ntpd",
			extra: map[string]fakeResult{"command -v ntpq": {out: "/usr/bin/ntpq"}},
			want:  "ntpd",
		},
		{
			name: "timesyncd",
			extra: map[string]fakeResult{
				"command -v timedatectl":                        {out: "/usr/bin/timedatectl"},
				"systemctl is-active --quiet systemd-timesyncd": {},
			},
			want: "timesyncd",
		},
		{name: "none", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := New().Read(context.Background(), newFakeRunner(base(tt.extra)), plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := data.(ClockState).NTPClient; got != tt.want {
				t.Fatalf("ntpClient = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadDateFallback(t *testing.T) {
	ctx := context.Background()
	h := plugin.HostFacts{OSFamily: "linux"}

	t.Run("timedatectl fails", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"timedatectl show": {err: errors.New("exit status 1")},
			"date +%Z":         {out: "CET\n"},
			dateLocalTimeCmd:   {out: "2026-12-19T13:04:05+0100\n"},
		})
		data, err := New().Read(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		state := data.(ClockState)
		if state.Source != "date" || state.Timezone != "CET" || state.LocalTime != "2026-12-19T13:04:05+0100" {
			t.Fatalf("unexpected fallback state: %+v", state)
		}
	})

	t.Run("empty timedatectl output falls back", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"timedatectl show": {out: "\n"},
			"date +%Z":         {out: "UTC"},
			dateLocalTimeCmd:   {out: "2026-12-19T13:04:05+0000"},
		})
		data, err := New().Read(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if state := data.(ClockState); state.Source != "date" || state.Timezone != "UTC" {
			t.Fatalf("unexpected fallback state: %+v", state)
		}
	})

	t.Run("both fail", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"timedatectl show": {err: errors.New("not found")},
		})
		_, err := New().Read(ctx, r, h)
		if err == nil || !strings.Contains(err.Error(), "date") {
			t.Fatalf("expected a combined error, got %v", err)
		}
	})

	t.Run("nil runner", func(t *testing.T) {
		if _, err := New().Read(ctx, nil, h); err == nil {
			t.Fatal("expected an error for a nil runner")
		}
	})
}
