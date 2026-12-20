package readonlyapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// ifaceLink renders one `ip -j -s link` entry. An empty stats string omits
// stats64 entirely, as `ip` does for some virtual devices.
func ifaceLink(name, stats string) string {
	if stats == "" {
		return fmt.Sprintf(`{"ifname":%q,"mtu":1500,"operstate":"UP","flags":["UP"]}`, name)
	}
	return fmt.Sprintf(`{"ifname":%q,"mtu":1500,"operstate":"UP","flags":["UP"],"stats64":%s}`, name, stats)
}

// ifaceOut assembles the combined address/link/sysfs payload. An empty sysfs
// string omits the `===SYSFS===` section, matching legacy fixtures and old hosts.
func ifaceOut(links, sysfs string) string {
	out := "[]\n===LINK===\n" + links
	if sysfs != "" {
		out += "\n===SYSFS===\n" + sysfs
	}
	return out
}

type ifaceWant struct {
	speed     string
	rxErrors  int64
	txErrors  int64
	rxDropped int64
	txDropped int64
	rx        string
	tx        string
}

// TestInterfacesLinkSpeedAndCounters pins the honest speed/duplex projection and
// the stats64 error/drop counters for every kernel edge case.
func TestInterfacesLinkSpeedAndCounters(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want []ifaceWant
	}{
		{
			name: "negotiated speed, duplex and counters",
			out: ifaceOut(
				`[`+ifaceLink("eth0", `{"rx":{"bytes":2048,"errors":3,"dropped":1},"tx":{"bytes":1024,"errors":0,"dropped":2}}`)+`]`,
				"eth0\t2500\tfull\n",
			),
			want: []ifaceWant{{speed: "2500 Mbps (Full Duplex)", rxErrors: 3, rxDropped: 1, txDropped: 2, rx: "2 KiB", tx: "1 KiB"}},
		},
		{
			name: "kernel reports no speed",
			out:  ifaceOut(`[`+ifaceLink("eth1", "")+`]`, "eth1\t-1\tunknown\n"),
			want: []ifaceWant{{speed: "unknown", rx: "0 B", tx: "0 B"}},
		},
		{
			name: "empty duplex keeps the speed",
			out:  ifaceOut(`[`+ifaceLink("eth2", "")+`]`, "eth2\t100\t\n"),
			want: []ifaceWant{{speed: "100 Mbps", rx: "0 B", tx: "0 B"}},
		},
		{
			name: "empty speed and duplex",
			out:  ifaceOut(`[`+ifaceLink("eth3", "")+`]`, "eth3\t\t\n"),
			want: []ifaceWant{{speed: "unknown", rx: "0 B", tx: "0 B"}},
		},
		{
			name: "half duplex",
			out:  ifaceOut(`[`+ifaceLink("eth4", "")+`]`, "eth4\t1000\thalf\n"),
			want: []ifaceWant{{speed: "1000 Mbps (Half Duplex)", rx: "0 B", tx: "0 B"}},
		},
		{
			name: "missing sysfs section still reads counters",
			out: ifaceOut(
				`[`+ifaceLink("eth0", `{"rx":{"bytes":10,"errors":5},"tx":{"bytes":20,"dropped":7}}`)+`]`,
				"",
			),
			want: []ifaceWant{{speed: "unknown", rxErrors: 5, txDropped: 7, rx: "10 B", tx: "20 B"}},
		},
		{
			name: "absent stats64 yields zero counters",
			out:  ifaceOut(`[`+ifaceLink("eth0", "")+`]`, "eth0\t1000\tfull\n"),
			want: []ifaceWant{{speed: "1000 Mbps (Full Duplex)", rx: "0 B", tx: "0 B"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{fn: func(string) (string, error) { return tc.out, nil }}
			api, _ := newHandlerAPI(t, runner)

			body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/interfaces?refresh=true"))
			raw, err := json.Marshal(body["interfaces"])
			if err != nil {
				t.Fatalf("marshal interfaces: %v", err)
			}
			var got []InterfaceItem
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal interfaces: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("interfaces = %+v, want %d", got, len(tc.want))
			}
			for i, w := range tc.want {
				g := got[i]
				if g.Speed != w.speed {
					t.Errorf("interface %d speed = %q, want %q", i, g.Speed, w.speed)
				}
				if g.RxErrors != w.rxErrors || g.TxErrors != w.txErrors || g.RxDropped != w.rxDropped || g.TxDropped != w.txDropped {
					t.Errorf("interface %d counters = %d/%d/%d/%d, want %d/%d/%d/%d", i,
						g.RxErrors, g.TxErrors, g.RxDropped, g.TxDropped,
						w.rxErrors, w.txErrors, w.rxDropped, w.txDropped)
				}
				if g.Rx != w.rx || g.Tx != w.tx {
					t.Errorf("interface %d bytes = %q/%q, want %q/%q", i, g.Rx, g.Tx, w.rx, w.tx)
				}
			}
		})
	}
}

// TestParseSysfsLink pins the defensive parser: malformed and short lines are
// skipped, non-positive/non-numeric speeds become unknown, and the last entry wins.
func TestParseSysfsLink(t *testing.T) {
	got := parseSysfsLink("eth0\t2500\tfull\neth1\t-1\tunknown\neth2\tabc\thalf\nbroken line\n\t100\tfull\neth3\t100\neth0\t1000\thalf\n")
	want := map[string]ifaceSysfs{
		"eth0": {speed: 1000, duplex: "half"},
		"eth1": {speed: 0, duplex: "unknown"},
		"eth2": {speed: 0, duplex: "half"},
	}
	if len(got) != len(want) {
		t.Fatalf("parseSysfsLink = %+v, want %+v", got, want)
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %+v, want %+v", name, got[name], w)
		}
	}
}
