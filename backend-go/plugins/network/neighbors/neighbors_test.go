package neighbors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// fakeRunner is an offline command runner: scripted output and errors, no
// host and no shell.
type fakeRunner struct {
	calls []string
	fn    func(ctx context.Context, cmd string) (string, error)
}

func (f *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.fn == nil {
		return "", nil
	}
	return f.fn(ctx, cmd)
}

func linuxFacts() plugin.HostFacts {
	return plugin.HostFacts{NodeID: "server-1", OSFamily: "linux", HostRoute: "192.0.2.10"}
}

const (
	ipNeighFixture = `[
 {"dst":"192.168.1.10","dev":"eth0","lladdr":"AA:BB:CC:DD:EE:FF","state":["REACHABLE"],"family":"inet"},
 {"dst":"192.168.1.11","dev":"eth0","lladdr":"aa:bb:cc:dd:ee:11","state":"STALE"},
 {"dst":"fe80::1","dev":"eth0","lladdr":"aa:bb:cc:dd:ee:12","state":["REACHABLE","DELAY"],"family":"inet6"},
 {"dst":"192.168.1.12","dev":"eth0","state":["FAILED"]},
 {"dst":"192.168.1.13","dev":"eth0","lladdr":"00:00:00:00:00:00","state":["REACHABLE"]},
 {"dst":"192.168.1.10","dev":"eth0","lladdr":"aa:bb:cc:dd:ee:ff","state":["REACHABLE"],"family":"inet"}
]`

	lldpFixture = `{
  "lldp": {
    "interface": {
      "eth0": [
        {
          "via": "LLDP",
          "chassis": {"id": {"type": "mac", "value": "AA:BB:CC:DD:EE:FF"}, "name": {"type": "ifalias", "value": "switch1"}},
          "port": {"id": {"type": "ifname", "value": "Gi0/1"}},
          "mgmt-ip": ["10.0.0.2", "10.0.0.3"]
        },
        {
          "chassis": {"switch2": {"id": {"type": "mac", "value": "aa:bb:cc:dd:ee:02"}}},
          "port": {"id": "Gi0/2"},
          "mgmt-ip": "10.0.0.4"
        },
        {"via": "LLDP"}
      ],
      "eth1": {"chassis": {"id": {"value": "aa:bb:cc:dd:ee:03"}}},
      "eth2": []
    }
  }
}`
)

func TestMeta(t *testing.T) {
	meta := New().Meta()
	want := plugin.Meta{
		ID:          "network/neighbors",
		Kind:        plugin.KindNetwork,
		Name:        "neighbors",
		Label:       "Network Neighbors",
		Icon:        "lan",
		Order:       15,
		Description: "ARP/NDP and LLDP neighbors seen by the host, used to link topology hosts that actually see each other",
	}
	if meta != want {
		t.Errorf("Meta() = %+v, want %+v", meta, want)
	}
}

func TestRegistered(t *testing.T) {
	if _, ok := plugin.Get(PluginID); !ok {
		t.Fatalf("%s is not registered", PluginID)
	}
}

func TestCompatible(t *testing.T) {
	p := New()
	cases := []struct {
		os   string
		want bool
	}{
		{"linux", true},
		{"windows", false},
		{"router_switch", false},
		{"darwin", true},
		{"", true},
	}
	for _, tc := range cases {
		if got := p.Compatible(plugin.HostFacts{OSFamily: tc.os}); got != tc.want {
			t.Errorf("Compatible(%q) = %v, want %v", tc.os, got, tc.want)
		}
	}
}

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	for manager, want := range map[string]string{"dnf": "iproute", "apt": "iproute2", "apk": "iproute2"} {
		packages := req.HostPackages[manager]
		if len(packages) != 1 || packages[0] != want {
			t.Errorf("%s packages = %v, want %s", manager, packages, want)
		}
	}
	if len(req.ControllerCollections) != 0 {
		t.Errorf("controller collections = %v, want none", req.ControllerCollections)
	}
}

func TestCollectionContract(t *testing.T) {
	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindNetwork); got != want {
		t.Errorf("CollectionSchedule() = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v1" || schema.RootKey != "neighbors" || schema.Description == "" {
		t.Errorf("CollectionSchema() = %+v", schema)
	}
}

func TestInterfaces(t *testing.T) {
	var p any = New()
	if _, ok := p.(plugin.Reader); !ok {
		t.Error("neighbors must be a Reader")
	}
	if _, ok := p.(newapi.DataCollectionPlugin); !ok {
		t.Error("neighbors must be a DataCollectionPlugin")
	}
	if _, ok := p.(plugin.Actor); ok {
		t.Error("neighbors must stay read-only: no Actor")
	}
}

func TestProbe(t *testing.T) {
	cases := []struct {
		name       string
		runner     plugin.Runner
		wantStatus string
		wantError  string
	}{
		{name: "nil runner", runner: nil, wantStatus: "OFFLINE", wantError: "runner is nil"},
		{
			name: "ip missing",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "", errors.New("command not found")
			}},
			wantStatus: "UNAVAILABLE", wantError: "ip command not found",
		},
		{
			name: "ip empty output",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "  \n", nil
			}},
			wantStatus: "UNAVAILABLE", wantError: "ip command not found",
		},
		{
			name: "online",
			runner: &fakeRunner{fn: func(context.Context, string) (string, error) {
				return "/usr/sbin/ip\n", nil
			}},
			wantStatus: "ONLINE",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			det, err := New().Probe(context.Background(), tc.runner, linuxFacts())
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if det.Status != tc.wantStatus || det.Error != tc.wantError {
				t.Errorf("detection = %+v", det)
			}
			if tc.wantStatus == "ONLINE" != det.Detected {
				t.Errorf("Detected = %v for status %s", det.Detected, det.Status)
			}
		})
	}
}

func TestReadNilRunner(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, linuxFacts()); err == nil {
		t.Fatal("Read with a nil runner must fail")
	}
}

func TestReadFullInventory(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return ipNeighFixture, nil
		case lldpProbeCommand:
			return "/usr/sbin/lldpctl\n", nil
		case lldpCommand:
			return lldpFixture, nil
		default:
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if !inv.ReadOnly || inv.Source != source || inv.CollectedAt == "" {
		t.Errorf("inventory metadata = %+v", inv)
	}
	if len(inv.Warnings) != 0 {
		t.Errorf("warnings = %v", inv.Warnings)
	}

	if len(inv.Neighbors) != 3 {
		t.Fatalf("neighbors = %+v, want 3 unique rows", inv.Neighbors)
	}
	// Sorted by family, ip, mac, dev; the uppercase MAC is normalized and the
	// duplicate row collapsed.
	if inv.Neighbors[0].IP != "192.168.1.10" || inv.Neighbors[0].MAC != "aa:bb:cc:dd:ee:ff" ||
		inv.Neighbors[0].Family != "inet" || inv.Neighbors[0].State != "reachable" {
		t.Errorf("neighbors[0] = %+v", inv.Neighbors[0])
	}
	if inv.Neighbors[1].IP != "192.168.1.11" || inv.Neighbors[1].Family != "inet" || inv.Neighbors[1].State != "stale" {
		t.Errorf("neighbors[1] = %+v", inv.Neighbors[1])
	}
	if inv.Neighbors[2].IP != "fe80::1" || inv.Neighbors[2].Family != "inet6" || inv.Neighbors[2].State != "reachable,delay" {
		t.Errorf("neighbors[2] = %+v", inv.Neighbors[2])
	}

	if len(inv.LLDP) != 3 {
		t.Fatalf("lldp = %+v, want 3 rows", inv.LLDP)
	}
	if row := inv.LLDP[0]; row.LocalPort != "eth0" || row.SystemName != "" || row.ChassisID != "aa:bb:cc:dd:ee:02" ||
		row.PortID != "Gi0/2" || len(row.MgmtIPs) != 1 || row.MgmtIPs[0] != "10.0.0.4" {
		t.Errorf("lldp[0] = %+v", row)
	}
	if row := inv.LLDP[1]; row.LocalPort != "eth0" || row.SystemName != "switch1" || row.ChassisID != "AA:BB:CC:DD:EE:FF" ||
		row.PortID != "Gi0/1" || strings.Join(row.MgmtIPs, ",") != "10.0.0.2,10.0.0.3" {
		t.Errorf("lldp[1] = %+v", row)
	}
	if row := inv.LLDP[2]; row.LocalPort != "eth1" || row.ChassisID != "aa:bb:cc:dd:ee:03" {
		t.Errorf("lldp[2] = %+v", row)
	}

	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(string(raw), `"neighbors":[`) {
		t.Errorf("neighbors must serialize as an array: %s", raw)
	}
	if strings.Index(string(raw), `"neighbors"`) > strings.Index(string(raw), `"lldp"`) {
		t.Errorf("neighbors must be the first property: %s", raw)
	}
}

func TestReadWithoutLLDPCtlWarns(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return `[{"dst":"10.0.0.1","lladdr":"aa:bb:cc:dd:ee:01","dev":"eth0","family":"inet","state":["REACHABLE"]}]`, nil
		case lldpProbeCommand:
			return "", nil
		default:
			t.Errorf("unexpected command %q", cmd)
			return "", nil
		}
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Neighbors) != 1 || len(inv.LLDP) != 0 {
		t.Errorf("inventory = %+v", inv)
	}
	if len(inv.Warnings) != 1 || !strings.Contains(inv.Warnings[0], "lldpctl not installed") {
		t.Errorf("warnings = %v", inv.Warnings)
	}
	for _, call := range r.calls {
		if call == lldpCommand {
			t.Error("lldpctl must not run when it is not installed")
		}
	}
}

func TestReadMalformedNeighborsKeepsLLDP(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return `{not json`, nil
		case lldpProbeCommand:
			return "/usr/bin/lldpctl", nil
		case lldpCommand:
			return lldpFixture, nil
		}
		return "", nil
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Neighbors) != 0 {
		t.Errorf("neighbors = %+v, want none", inv.Neighbors)
	}
	if len(inv.LLDP) != 3 {
		t.Errorf("lldp = %+v, want the other section to still parse", inv.LLDP)
	}
	if len(inv.Warnings) != 1 || !strings.HasPrefix(inv.Warnings[0], "ip neigh:") {
		t.Errorf("warnings = %v", inv.Warnings)
	}
}

func TestReadMalformedLLDPWarns(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return `[]`, nil
		case lldpProbeCommand:
			return "/usr/bin/lldpctl", nil
		case lldpCommand:
			return `<xml>not json</xml>`, nil
		}
		return "", nil
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.LLDP) != 0 {
		t.Errorf("lldp = %+v, want none", inv.LLDP)
	}
	if len(inv.Warnings) != 1 || !strings.HasPrefix(inv.Warnings[0], "lldpctl:") {
		t.Errorf("warnings = %v", inv.Warnings)
	}
}

func TestReadNeighborsCommandFailureIsHonestPayload(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if cmd == neighborsCommand {
			return "", errors.New("ssh closed")
		}
		return "", nil
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read must return the honest payload, not an error: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Neighbors) != 0 || len(inv.LLDP) != 0 {
		t.Errorf("inventory = %+v, want empty lists", inv)
	}
	if len(inv.Warnings) == 0 || !strings.Contains(inv.Warnings[0], "ssh closed") {
		t.Errorf("warnings = %v", inv.Warnings)
	}
}

func TestReadUnexpectedLLDPShapeYieldsNoRows(t *testing.T) {
	for _, payload := range []string{
		`{"lldp":{"interface":"nope"}}`,
		`{"lldp":{"interface":{"eth0":42}}}`,
		`{"lldp":{"interface":{"eth0":[{"chassis":"flat"},{"port":[]}]}}}`,
		`{"lldp":[]}`,
		`[]`,
		`{}`,
	} {
		r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
			switch cmd {
			case neighborsCommand:
				return `[]`, nil
			case lldpProbeCommand:
				return "/usr/bin/lldpctl", nil
			case lldpCommand:
				return payload, nil
			}
			return "", nil
		}}
		got, err := New().Read(context.Background(), r, linuxFacts())
		if err != nil {
			t.Fatalf("Read(%s): %v", payload, err)
		}
		if inv := got.(Inventory); len(inv.LLDP) != 0 {
			t.Errorf("Read(%s) lldp = %+v, want none", payload, inv.LLDP)
		}
	}
}

func TestReadRespectsCallerContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := &fakeRunner{fn: func(ctx context.Context, _ string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", nil
	}}

	got, err := New().Read(ctx, r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Warnings) == 0 {
		t.Fatal("a cancelled caller context must be reported")
	}
	for _, warning := range inv.Warnings {
		if !strings.Contains(warning, "context canceled") {
			t.Errorf("warning = %q, want context canceled", warning)
		}
	}
}

func TestReadCommandsCarryTimeoutAndAreFixed(t *testing.T) {
	allowed := map[string]bool{neighborsCommand: true, lldpProbeCommand: true, lldpCommand: true}
	r := &fakeRunner{fn: func(ctx context.Context, cmd string) (string, error) {
		if !allowed[cmd] {
			t.Errorf("unexpected command %q", cmd)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("command %q ran without a deadline", cmd)
		}
		return "", nil
	}}

	if _, err := New().Read(context.Background(), r, linuxFacts()); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(r.calls) != 2 { // ip neigh + lldpctl probe; no lldpctl means no LLDP read
		t.Errorf("calls = %v", r.calls)
	}
}

func TestParseNeighborsTolerant(t *testing.T) {
	rows, truncated, err := parseNeighbors(ipNeighFixture)
	if err != nil || truncated || len(rows) != 3 {
		t.Fatalf("parseNeighbors = %+v, %v, %v", rows, truncated, err)
	}
	if got := rows[0].State; got != "reachable" {
		t.Errorf("array state = %q", got)
	}
	if got := rows[1].State; got != "stale" {
		t.Errorf("string state = %q", got)
	}

	if rows, _, err := parseNeighbors(""); len(rows) != 0 || err != nil {
		t.Errorf("empty = %+v, %v", rows, err)
	}
	if _, _, err := parseNeighbors(`{"dst":"x"}`); err == nil {
		t.Error("an object is not a neighbor list")
	}
}

func TestFamilyOf(t *testing.T) {
	if got := familyOf("192.168.1.1"); got != "inet" {
		t.Errorf("ipv4 = %q", got)
	}
	if got := familyOf("fe80::1%eth0"); got != "inet6" {
		t.Errorf("ipv6 zone = %q", got)
	}
	if got := familyOf("not-an-ip"); got != "" {
		t.Errorf("invalid = %q", got)
	}
}

func TestDedupeSortNeighborsCaps(t *testing.T) {
	rows := make([]Neighbor, 0, maxNeighborRows+10)
	for i := 0; i < maxNeighborRows+10; i++ {
		rows = append(rows, Neighbor{IP: fmt.Sprintf("10.0.%d.%d", i/250, i%250), MAC: "aa:bb:cc:dd:ee:ff", Family: "inet"})
	}
	got, truncated := dedupeSortNeighbors(rows)
	if !truncated || len(got) != maxNeighborRows {
		t.Fatalf("capped rows = %d, truncated = %v", len(got), truncated)
	}
	again, _ := dedupeSortNeighbors(rows)
	for i := range got {
		if got[i] != again[i] {
			t.Fatalf("not deterministic at %d: %+v vs %+v", i, got[i], again[i])
		}
	}
}

func TestDedupeSortLLDPCaps(t *testing.T) {
	rows := make([]LLDPNeighbor, 0, maxLLDPRows+5)
	for i := 0; i < maxLLDPRows+5; i++ {
		rows = append(rows, LLDPNeighbor{LocalPort: "eth0", SystemName: fmt.Sprintf("switch-%04d", i)})
	}
	got, truncated := dedupeSortLLDP(rows)
	if !truncated || len(got) != maxLLDPRows {
		t.Fatalf("capped rows = %d, truncated = %v", len(got), truncated)
	}
}

func TestParseLLDPObjectAndArrayShapes(t *testing.T) {
	raw := `{"lldp":{"interface":{"eth0":{"chassis":[{"id":{"value":"aa:bb:cc:dd:ee:01"}}],"port":{"id":"Gi1"}}}}}`
	rows, _, err := parseLLDP(raw)
	if err != nil {
		t.Fatalf("parseLLDP: %v", err)
	}
	if len(rows) != 1 || rows[0].ChassisID != "aa:bb:cc:dd:ee:01" || rows[0].PortID != "Gi1" {
		t.Errorf("rows = %+v", rows)
	}

	if rows, _, err := parseLLDP(""); len(rows) != 0 || err != nil {
		t.Errorf("empty = %+v, %v", rows, err)
	}
	if _, _, err := parseLLDP("{broken"); err == nil {
		t.Error("malformed JSON must error")
	}
}

func TestStringValues(t *testing.T) {
	got := stringValues("10.0.0.2", []any{"10.0.0.2", " 10.0.0.3 ", 42}, nil)
	if strings.Join(got, ",") != "10.0.0.2,10.0.0.3" {
		t.Errorf("stringValues = %v", got)
	}
	if got := stringValues(nil); len(got) != 0 {
		t.Errorf("empty = %v", got)
	}
}
