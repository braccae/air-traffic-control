package hardwareapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// steppedContext is a context whose Err stays nil for the first failAt-1 calls
// and then returns context.Canceled. Snapshot only observes the request context
// at four points (api.go:141, 149, 154 and 162) because the synchronous SQLite
// store calls take no context, so this deterministically simulates a deadline
// firing between two store calls without sleeping, racing or touching a host.
type steppedContext struct {
	context.Context
	failAt int
	calls  int
}

func (c *steppedContext) Err() error {
	c.calls++
	if c.calls >= c.failAt {
		return context.Canceled
	}
	return nil
}

// TestSnapshotChecksContextAroundEveryStoreCall covers the four Err checks in
// Snapshot: before the hosts read (already covered by the canceled-context
// test), after GetAllHosts (api.go:150), before GetHostSection (api.go:155) and
// after GetHostSection (api.go:163).
func TestSnapshotChecksContextAroundEveryStoreCall(t *testing.T) {
	cases := []struct {
		name   string
		failAt int
		seed   bool
	}{
		{"after GetAllHosts", 2, false},
		{"before GetHostSection", 3, true},
		{"after GetHostSection", 4, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newTestAPI(t)
			if tc.seed {
				seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
				seedSection(t, store, "node-a", `{"components":[]}`)
			}
			ctx := &steppedContext{Context: context.Background(), failAt: tc.failAt}
			if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Snapshot with Err canceled on call %d = %v, want context.Canceled", tc.failAt, err)
			}
		})
	}
}

// TestSnapshotSectionReadErrorIsReported covers api.go:160. The hosts read must
// succeed first, so a closed store (the existing 500 test) cannot reach it. The
// store's public SQLDB handle lets this test drop the section table: GetAllHosts
// still works against the intact hosts table while GetHostSection fails with a
// real "no such table" error. This is genuine fault injection against the real
// store, not a mock.
func TestSnapshotSectionReadErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop host_section_cache: %v", err)
	}

	result, err := api.Snapshot(context.Background())
	if err == nil {
		t.Fatalf("Snapshot = %+v, want a section read error", result)
	}
	if !strings.Contains(err.Error(), "read hardware section for node-a") {
		t.Fatalf("Snapshot error = %v, want it to name the failed section read", err)
	}
}

// TestInventoryHostnameFallbacks covers hostnameOf: the short name is used when
// the name is empty or blank, and the id is used when both are blank.
func TestInventoryHostnameFallbacks(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-id-only"}`)
	seedHost(t, store, `{"id":"node-short","shortName":"short-name"}`)
	seedHost(t, store, `{"id":"node-space","name":"   ","shortName":"space-short"}`)
	seedHost(t, store, `{"id":"node-all-blank","name":"   ","shortName":"  "}`)
	for _, id := range []string{"node-id-only", "node-short", "node-space", "node-all-blank"} {
		seedSection(t, store, id, `{"components":[]}`)
	}

	_, body := getInventory(t, api)
	got := map[string]string{}
	for _, host := range body.Hosts {
		got[host.HostID] = host.Hostname
	}
	want := map[string]string{
		"node-id-only":   "node-id-only",
		"node-short":     "short-name",
		"node-space":     "space-short",
		"node-all-blank": "node-all-blank",
	}
	for id, name := range want {
		if got[id] != name {
			t.Errorf("hostname of %s = %q, want %q", id, got[id], name)
		}
	}
}

// TestHostLessOrdersByNameCaseThenID covers every hostLess arm: different
// names, names that differ only by case, and identical names with different ids.
func TestHostLessOrdersByNameCaseThenID(t *testing.T) {
	cases := []struct {
		name string
		a, b Host
		want bool
	}{
		{"different names", Host{Hostname: "alpha"}, Host{Hostname: "beta"}, true},
		{"different names reversed", Host{Hostname: "beta"}, Host{Hostname: "alpha"}, false},
		{"case-insensitive equal, case tiebreak", Host{Hostname: "Alpha"}, Host{Hostname: "alpha"}, true},
		{"case tiebreak reversed", Host{Hostname: "alpha"}, Host{Hostname: "Alpha"}, false},
		{"same hostname, id tiebreak", Host{Hostname: "alpha", HostID: "node-a"}, Host{Hostname: "alpha", HostID: "node-b"}, true},
		{"same hostname, id reversed", Host{Hostname: "alpha", HostID: "node-b"}, Host{Hostname: "alpha", HostID: "node-a"}, false},
		{"identical", Host{Hostname: "alpha", HostID: "node-a"}, Host{Hostname: "alpha", HostID: "node-a"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostLess(tc.a, tc.b); got != tc.want {
				t.Fatalf("hostLess(%+v, %+v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestComponentLessOrdersEveryField covers every componentLess arm: name,
// detail, serial, size and extra, plus two fully equal components.
func TestComponentLessOrdersEveryField(t *testing.T) {
	full := Component{Name: "gpu", Detail: "detail", Serial: "serial", Size: "1 GiB", Extra: "extra"}
	cases := []struct {
		name string
		a, b Component
		want bool
	}{
		{"name", Component{Name: "a"}, Component{Name: "b"}, true},
		{"name reversed", Component{Name: "b"}, Component{Name: "a"}, false},
		{"detail", Component{Name: "gpu", Detail: "a"}, Component{Name: "gpu", Detail: "b"}, true},
		{"serial", Component{Name: "gpu", Detail: "d", Serial: "a"}, Component{Name: "gpu", Detail: "d", Serial: "b"}, true},
		{"size", Component{Name: "gpu", Detail: "d", Serial: "s", Size: "1 GiB"}, Component{Name: "gpu", Detail: "d", Serial: "s", Size: "2 GiB"}, true},
		{"extra", full, Component{Name: "gpu", Detail: "detail", Serial: "serial", Size: "1 GiB", Extra: "zzz"}, true},
		{"identical", full, full, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := componentLess(tc.a, tc.b); got != tc.want {
				t.Fatalf("componentLess(%+v, %+v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestDecodeSectionDefensiveShapes covers the tolerant decode branches: empty
// sections, array envelopes, per-field decode failures, an object instead of a
// components list, a section without any components list and a component
// without a kind.
func TestDecodeSectionDefensiveShapes(t *testing.T) {
	cases := []struct {
		name      string
		payload   string
		wantWarn  []string
		wantCPU   []string
		wantGPU   []string
		wantEmpty bool
	}{
		{name: "empty", payload: "", wantWarn: []string{"hardware section is empty"}, wantEmpty: true},
		{name: "whitespace", payload: "   ", wantWarn: []string{"hardware section is empty"}, wantEmpty: true},
		{
			name:    "array envelope hardware",
			payload: `{"hardware":[{"kind":"cpu","name":"CPU in array"},{"kind":"gpu","name":"GPU in array"}]}`,
			wantCPU: []string{"CPU in array"},
			wantGPU: []string{"GPU in array"},
		},
		{
			name:    "array envelope data",
			payload: `{"data":[{"kind":"gpu","name":"GPU from data"}]}`,
			wantGPU: []string{"GPU from data"},
		},
		{
			name:     "blank string envelope",
			payload:  `{"hardware":"   "}`,
			wantWarn: []string{"hardware section has no components list"},
		},
		{
			name:     "collectedAt is a number",
			payload:  `{"collectedAt":123,"components":[]}`,
			wantWarn: []string{"collectedAt:"},
		},
		{
			name:     "components is an object",
			payload:  `{"components":{}}`,
			wantWarn: []string{"components:"},
		},
		{
			name:     "source only",
			payload:  `{"source":"x"}`,
			wantWarn: []string{"hardware section has no components list"},
		},
		{
			name:     "component without kind",
			payload:  `{"components":[{"name":"no kind"}]}`,
			wantWarn: []string{"missing kind"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, warnings := decodeSection(json.RawMessage(tc.payload))
			joined := strings.Join(warnings, "\n")
			for _, want := range tc.wantWarn {
				if !strings.Contains(joined, want) {
					t.Fatalf("warnings %q missing %q", joined, want)
				}
			}
			if names := componentNames(got.Components.CPU); strings.Join(names, "|") != strings.Join(tc.wantCPU, "|") {
				t.Fatalf("cpu = %v, want %v", names, tc.wantCPU)
			}
			if names := componentNames(got.Components.GPU); strings.Join(names, "|") != strings.Join(tc.wantGPU, "|") {
				t.Fatalf("gpu = %v, want %v", names, tc.wantGPU)
			}
			if tc.wantEmpty && (got.Components.CPU == nil || got.Components.Memory == nil || got.Components.GPU == nil ||
				got.Components.Disk == nil || got.Components.System == nil) {
				t.Fatalf("empty section components = %+v, want empty non-nil groups", got.Components)
			}
		})
	}
}

// TestInventorySummaryMemoryTotalEdgeCases covers summarize's memory-total
// guard and humanizeBytes for zero and sub-kibibyte totals.
func TestInventorySummaryMemoryTotalEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		size string
		want string
	}{
		{"unparseable size leaves the total unset", "lots", ""},
		{"zero bytes renders 0 B", "0 B", "0 B"},
		{"sub-kibibyte renders raw bytes", "512 B", "512 B"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newTestAPI(t)
			seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
			seedSection(t, store, "node-a", `{"components":[{"kind":"memory","name":"System memory","size":"`+tc.size+`"}]}`)

			_, body := getInventory(t, api)
			if body.Summary.Memory != 1 {
				t.Fatalf("summary memory = %d, want 1", body.Summary.Memory)
			}
			if body.Summary.MemoryTotal != tc.want {
				t.Fatalf("memoryTotal = %q, want %q", body.Summary.MemoryTotal, tc.want)
			}
		})
	}
}

// TestInventoryWarningsAreCleaned covers cleanList dropping an empty and a
// duplicate warning while keeping the decode warnings: a host whose section has
// an object in place of the components array and plugin warnings
// ["", "dup", "dup", "  spaced  "] ends up with four sorted, unique warnings.
func TestInventoryWarningsAreCleaned(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"components":{},"warnings":["", "dup", "dup", "  spaced  "]}`)

	_, body := getInventory(t, api)
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", body.Hosts)
	}
	warnings := body.Hosts[0].Warnings
	if len(warnings) != 4 {
		t.Fatalf("warnings = %+v, want 4 cleaned entries", warnings)
	}
	if !strings.HasPrefix(warnings[0], "components:") || warnings[1] != "dup" ||
		warnings[2] != "hardware section has no components list" || warnings[3] != "spaced" {
		t.Fatalf("warnings = %+v, want [components:... dup hardware section has no components list spaced]", warnings)
	}
	for i, warning := range warnings {
		if warning == "" || (i > 0 && warning == warnings[i-1]) {
			t.Fatalf("warnings = %+v still contain an empty or duplicate entry", warnings)
		}
	}
}

func componentNames(list []Component) []string {
	names := make([]string, len(list))
	for i, component := range list {
		names[i] = component.Name
	}
	return names
}
