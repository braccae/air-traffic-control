package listeners

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// Exact command strings, duplicated from the package on purpose: a typo in a
// constant must fail the tests, not be hidden by sharing the constant.
const (
	wantProbe = "command -v ss >/dev/null 2>&1"
	wantList  = "ss -H -tulpn"
)

type fakeResult struct {
	out string
	err error
}

type fakeRunner struct {
	mu      sync.Mutex
	results map[string]fakeResult
	calls   []string
	hook    func()
}

func newFakeRunner(results map[string]fakeResult) *fakeRunner {
	return &fakeRunner{results: results}
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cmd)
	if f.hook != nil {
		f.hook()
	}
	if res, ok := f.results[cmd]; ok {
		return res.out, res.err
	}
	return "", fmt.Errorf("unexpected command: %s", cmd)
}

func (f *fakeRunner) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func readState(t *testing.T, r *fakeRunner) State {
	t.Helper()
	data, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(State)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	return state
}

func assertCalls(t *testing.T, r *fakeRunner, want ...string) {
	t.Helper()
	if got := r.callList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func hasWarningContaining(warnings []string, substr string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, substr) {
			return true
		}
	}
	return false
}

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindNetwork || meta.Name != "listeners" ||
		meta.Label != "Listening Sockets" || meta.Icon != "dns" || meta.Order != 18 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "Listening TCP/UDP sockets with address, port, owning process and external exposure" {
		t.Errorf("unexpected description: %q", meta.Description)
	}
	for _, family := range []string{"windows", "router_switch"} {
		if p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be incompatible", family)
		}
	}
	for _, family := range []string{"linux", "", "freebsd"} {
		if !p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be compatible", family)
		}
	}
}

func TestRequirementsAndCollectionContract(t *testing.T) {
	req := New().Requirements()
	if len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Errorf("requirements = %+v, want none", req)
	}

	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindNetwork); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.RootKey != "listeners" || schema.Version != "v2" || schema.Description != p.Meta().Description {
		t.Errorf("schema = %+v, want rootKey listeners, version v2 and the plugin description", schema)
	}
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

	t.Run("ss present", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "iproute2 ss" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		assertCalls(t, r, wantProbe)
	})

	t.Run("ss missing", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			wantProbe: {err: errors.New("exit status 1")},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Error, "exit status 1") {
			t.Fatalf("error should carry the command failure: %q", det.Error)
		}
	})
}

func TestReadCommandsAndPayload(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: strings.Join([]string{
			`tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=456,fd=3))`,
			`tcp6 LISTEN 0 511 [::]:80 [::]:* users:(("nginx",pid=789,fd=6))`,
			`udp UNCONN 0 0 *:68 *:*`,
			`tcp LISTEN 0 4096 127.0.0.53%lo:53 0.0.0.0:*`,
			`tcp LISTEN 0 4096 127.0.0.1:631 0.0.0.0:*`,
			`tcp6 LISTEN 0 4096 [::1]:631 [::]:*`,
			`tcp LISTEN 0 128 10.0.0.5:9000 0.0.0.0:* users:(("a",pid=1,fd=2),("b",pid=3,fd=4))`,
		}, "\n")},
	})

	state := readState(t, r)
	assertCalls(t, r, wantList)

	if state.Source != "ss" {
		t.Errorf("source = %q, want ss", state.Source)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", state.Warnings)
	}
	want := []Listener{
		{Protocol: "tcp", State: "LISTEN", Address: "0.0.0.0", Port: 22, Process: "sshd", PID: 456, Exposed: true},
		{Protocol: "tcp", State: "LISTEN", Address: "127.0.0.53%lo", Port: 53, Exposed: false},
		{Protocol: "udp", State: "UNCONN", Address: "*", Port: 68, Exposed: true},
		{Protocol: "tcp6", State: "LISTEN", Address: "::", Port: 80, Process: "nginx", PID: 789, Exposed: true},
		{Protocol: "tcp", State: "LISTEN", Address: "127.0.0.1", Port: 631, Exposed: false},
		{Protocol: "tcp6", State: "LISTEN", Address: "::1", Port: 631, Exposed: false},
		{Protocol: "tcp", State: "LISTEN", Address: "10.0.0.5", Port: 9000, Process: "a", PID: 1, Exposed: true},
	}
	if !reflect.DeepEqual(state.Listeners, want) {
		t.Errorf("listeners =\n%+v\nwant\n%+v", state.Listeners, want)
	}
	wantSummary := Summary{Total: 7, TCP: 6, UDP: 1, Exposed: 4, Loopback: 3}
	if state.Summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", state.Summary, wantSummary)
	}
}

func TestReadCommandError(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {err: errors.New("exit status 2")},
	})
	state := readState(t, r)
	if !hasWarningContaining(state.Warnings, "ss -H -tulpn failed") ||
		!hasWarningContaining(state.Warnings, "exit status 2") {
		t.Errorf("warnings = %v, want the command failure", state.Warnings)
	}
	if state.Listeners == nil || len(state.Listeners) != 0 {
		t.Errorf("listeners = %v, want a non-nil empty slice", state.Listeners)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want the zero value", state.Summary)
	}
}

func TestReadNilRunner(t *testing.T) {
	data, err := New().Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(State)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	if state.Source != "ss" || !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Fatalf("state = %+v, want an ss payload with a runner warning", state)
	}
	if state.Listeners == nil {
		t.Error("listeners must never be nil")
	}
}

func TestReadContextCanceledBeforeCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := newFakeRunner(nil)
	_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if len(r.callList()) != 0 {
		t.Errorf("calls = %v, want none for a canceled context", r.callList())
	}
}

func TestReadContextCanceledAfterCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r := newFakeRunner(map[string]fakeResult{wantList: {}})
	r.hook = cancel

	_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	assertCalls(t, r, wantList)
}

func TestParseListeners(t *testing.T) {
	t.Run("empty output", func(t *testing.T) {
		got, warnings := parseListeners("")
		if got == nil || len(got) != 0 {
			t.Errorf("listeners = %v, want a non-nil empty slice", got)
		}
		if len(warnings) != 0 {
			t.Errorf("warnings = %v, want none", warnings)
		}
	})

	t.Run("normal tcp with process", func(t *testing.T) {
		got, warnings := parseListeners(`tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=456,fd=3))`)
		want := []Listener{{Protocol: "tcp", State: "LISTEN", Address: "0.0.0.0", Port: 22, Process: "sshd", PID: 456, Exposed: true}}
		if !reflect.DeepEqual(got, want) || len(warnings) != 0 {
			t.Errorf("listeners = %+v, warnings = %v, want %+v", got, warnings, want)
		}
	})

	t.Run("ipv6 wildcard strips brackets", func(t *testing.T) {
		got, _ := parseListeners(`tcp6 LISTEN 0 511 [::]:80 [::]:* users:(("nginx",pid=789,fd=6))`)
		want := []Listener{{Protocol: "tcp6", State: "LISTEN", Address: "::", Port: 80, Process: "nginx", PID: 789, Exposed: true}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("listeners = %+v, want %+v", got, want)
		}
	})

	t.Run("udp without process column", func(t *testing.T) {
		got, _ := parseListeners(`udp UNCONN 0 0 *:68 *:*`)
		want := []Listener{{Protocol: "udp", State: "UNCONN", Address: "*", Port: 68, Exposed: true}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("listeners = %+v, want %+v", got, want)
		}
	})

	t.Run("scoped loopback", func(t *testing.T) {
		got, _ := parseListeners(`tcp LISTEN 0 4096 127.0.0.53%lo:53 0.0.0.0:*`)
		want := []Listener{{Protocol: "tcp", State: "LISTEN", Address: "127.0.0.53%lo", Port: 53, Exposed: false}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("listeners = %+v, want %+v", got, want)
		}
	})

	t.Run("multiple users entries keeps the first", func(t *testing.T) {
		got, _ := parseListeners(`tcp LISTEN 0 128 0.0.0.0:9000 0.0.0.0:* users:(("a",pid=1,fd=2),("b",pid=3,fd=4))`)
		if len(got) != 1 || got[0].Process != "a" || got[0].PID != 1 {
			t.Errorf("listeners = %+v, want the first users entry", got)
		}
	})

	t.Run("unparsable pid leaves both empty", func(t *testing.T) {
		got, _ := parseListeners(`tcp LISTEN 0 128 0.0.0.0:9000 0.0.0.0:* users:(("a",pid=99999999999999999999999,fd=2))`)
		if len(got) != 1 || got[0].Process != "" || got[0].PID != 0 {
			t.Errorf("listeners = %+v, want empty process and zero pid", got)
		}
	})

	t.Run("port bounds", func(t *testing.T) {
		got, warnings := parseListeners(strings.Join([]string{
			`tcp LISTEN 0 128 0.0.0.0:0 0.0.0.0:*`,
			`tcp LISTEN 0 128 0.0.0.0:65535 0.0.0.0:*`,
		}, "\n"))
		if len(got) != 2 || got[0].Port != 0 || got[1].Port != 65535 || len(warnings) != 0 {
			t.Errorf("listeners = %+v, warnings = %v, want ports 0 and 65535", got, warnings)
		}
	})

	t.Run("malformed lines are counted once", func(t *testing.T) {
		got, warnings := parseListeners(strings.Join([]string{
			`tcp LISTEN 0 128`,
			`tcp LISTEN 0 128 0.0.0.0:http 0.0.0.0:*`,
			`tcp LISTEN 0 128 0.0.0.0:70000 0.0.0.0:*`,
			`tcp LISTEN 0 128 0.0.0.0:-1 0.0.0.0:*`,
			`tcp LISTEN 0 128 noport 0.0.0.0:*`,
			`tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:*`,
		}, "\n"))
		if len(got) != 1 || got[0].Port != 22 {
			t.Errorf("listeners = %+v, want only the valid row", got)
		}
		want := []string{"skipped 5 malformed socket lines"}
		if !reflect.DeepEqual(warnings, want) {
			t.Errorf("warnings = %v, want %v", warnings, want)
		}
	})

	t.Run("duplicates collapse", func(t *testing.T) {
		row := `tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=456,fd=3))`
		got, _ := parseListeners(row + "\n" + row + "\n" + row)
		if len(got) != 1 {
			t.Errorf("listeners = %+v, want one collapsed row", got)
		}
	})

	t.Run("deterministic order", func(t *testing.T) {
		got, _ := parseListeners(strings.Join([]string{
			`tcp6 LISTEN 0 1 [::]:80 [::]:*`,
			`tcp LISTEN 0 1 0.0.0.0:80 0.0.0.0:* users:(("z",pid=9,fd=1))`,
			`udp UNCONN 0 0 0.0.0.0:53 0.0.0.0:*`,
			`tcp LISTEN 0 1 10.0.0.1:80 0.0.0.0:*`,
			`tcp LISTEN 0 1 0.0.0.0:80 0.0.0.0:* users:(("a",pid=1,fd=1))`,
		}, "\n"))
		type row struct {
			protocol string
			address  string
			port     int
			pid      int
		}
		want := []row{
			{"udp", "0.0.0.0", 53, 0},
			{"tcp", "0.0.0.0", 80, 1},
			{"tcp", "0.0.0.0", 80, 9},
			{"tcp", "10.0.0.1", 80, 0},
			{"tcp6", "::", 80, 0},
		}
		if len(got) != len(want) {
			t.Fatalf("listeners = %+v, want %d rows", got, len(want))
		}
		for i, w := range want {
			if got[i].Protocol != w.protocol || got[i].Address != w.address || got[i].Port != w.port || got[i].PID != w.pid {
				t.Errorf("row %d = %+v, want %+v", i, got[i], w)
			}
		}
	})

	t.Run("truncated to the cap", func(t *testing.T) {
		lines := make([]string, 0, 300)
		for i := 0; i < 300; i++ {
			lines = append(lines, fmt.Sprintf(`tcp LISTEN 0 1 0.0.0.0:%d 0.0.0.0:*`, 1000+i))
		}
		got, warnings := parseListeners(strings.Join(lines, "\n"))
		if len(got) != maxListeners {
			t.Errorf("listeners = %d, want %d", len(got), maxListeners)
		}
		if got[len(got)-1].Port != 1255 {
			t.Errorf("last port = %d, want 1255 after sorting", got[len(got)-1].Port)
		}
		want := []string{"listener list truncated to 256 entries: 44 dropped"}
		if !reflect.DeepEqual(warnings, want) {
			t.Errorf("warnings = %v, want %v", warnings, want)
		}
	})
}

func TestIsLoopback(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1":       true,
		"127.255.255.254": true,
		"127.0.0.53%lo":   true,
		"::1":             true,
		"0.0.0.0":         false,
		"::":              false,
		"*":               false,
		"10.0.0.1":        false,
		"fe80::1%eth0":    false,
	}
	for address, want := range cases {
		if got := isLoopback(address); got != want {
			t.Errorf("isLoopback(%q) = %v, want %v", address, got, want)
		}
	}
}
