package interfaces_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/network/interfaces"
)

// readOutput assembles the combined `ip -j addr` / `ip -j -s link` payload the
// plugin expects on a single command call.
func readOutput(addrs, links string) string {
	return addrs + "\n===LINK===\n" + links
}

// addrJSON renders one entry of `ip -j addr` output.
func addrJSON(ifname string, infos ...string) string {
	return fmt.Sprintf(`{"ifname":%q,"addr_info":[%s]}`, ifname, strings.Join(infos, ","))
}

// addrInfoJSON renders one addr_info element.
func addrInfoJSON(family, local string, prefixLen int) string {
	return fmt.Sprintf(`{"family":%q,"local":%q,"prefixlen":%d}`, family, local, prefixLen)
}

// linkJSON renders one entry of `ip -j -s link` output.
func linkJSON(name, address, operState string, flags []string, mtu, rx, tx int) string {
	flagsRaw, err := json.Marshal(flags)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf(
		`{"ifname":%q,"address":%q,"operstate":%q,"flags":%s,"mtu":%d,"stats64":{"rx":{"bytes":%d},"tx":{"bytes":%d}}}`,
		name, address, operState, flagsRaw, mtu, rx, tx,
	)
}

func readData(t *testing.T, out string, runErr error) map[string]any {
	t.Helper()
	data, err := interfaces.New().Read(context.Background(), stubRunner(func(context.Context, string) (string, error) {
		return out, runErr
	}), plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("Read returned %T, want map[string]any", data)
	}
	return m
}

func readIfaces(t *testing.T, out string) []map[string]any {
	t.Helper()
	ifaces, ok := readData(t, out, nil)["interfaces"].([]map[string]any)
	if !ok {
		t.Fatalf("interfaces value is not []map[string]any")
	}
	return ifaces
}

func TestInterfacesPlugin_ReadNilRunnerAndCommandError(t *testing.T) {
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	if _, err := interfaces.New().Read(ctx, nil, facts); err == nil {
		t.Fatal("Read with nil runner: expected error, got nil")
	}

	boom := errors.New("ssh: connect to host: connection refused")
	_, err := interfaces.New().Read(ctx, stubRunner(func(context.Context, string) (string, error) {
		return "", boom
	}), facts)
	if !errors.Is(err, boom) {
		t.Fatalf("Read error = %v, want %v", err, boom)
	}
}

func TestInterfacesPlugin_ReadEmptyAndMalformedOutput(t *testing.T) {
	cases := []struct {
		name string
		out  string
	}{
		{name: "empty output", out: ""},
		{name: "missing link marker", out: `[{"ifname":"eth0","addr_info":[]}]`},
		{name: "malformed address and link", out: readOutput("not-json", "also-not-json")},
		{name: "json objects instead of arrays", out: readOutput(`{"ifname":"eth0"}`, `{"ifname":"eth0"}`)},
		{name: "empty arrays", out: readOutput("[]", "[]")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ifaces := readIfaces(t, tc.out)
			if len(ifaces) != 0 {
				t.Fatalf("expected no interfaces, got %+v", ifaces)
			}
		})
	}
}

func TestInterfacesPlugin_ReadInterfaceClassification(t *testing.T) {
	// The fixture has no ===SYSFS=== section, so every link honestly reports an
	// unknown speed; this test pins the type classification only.
	cases := []struct {
		name     string
		wantType string
	}{
		{name: "lo", wantType: "Loopback"},
		{name: "tailscale0", wantType: "WireGuard Tunnel"},
		{name: "eth0.100", wantType: "802.1Q VLAN"},
		{name: "docker0", wantType: "Container Bridge"},
		{name: "br-abc123", wantType: "Container Bridge"},
		{name: "podman0", wantType: "Container Bridge"},
		{name: "veth42", wantType: "Container veth peer"},
		{name: "eth0", wantType: "Physical Ethernet"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := readOutput("[]", "["+linkJSON(tc.name, "00:11:22:33:44:55", "UP", []string{"UP"}, 1500, 0, 0)+"]")
			ifaces := readIfaces(t, out)
			if len(ifaces) != 1 {
				t.Fatalf("expected 1 interface, got %d", len(ifaces))
			}
			if ifaces[0]["type"] != tc.wantType {
				t.Errorf("type = %v, want %q", ifaces[0]["type"], tc.wantType)
			}
			if ifaces[0]["speed"] != "unknown" {
				t.Errorf("speed = %v, want unknown without a sysfs section", ifaces[0]["speed"])
			}
		})
	}
}

// linkWithCounters renders one `ip -j -s link` entry with stats64 counters.
func linkWithCounters(name string, rxErrors, txErrors, rxDropped, txDropped int) string {
	return fmt.Sprintf(
		`{"ifname":%q,"operstate":"UP","flags":["UP"],"mtu":1500,"stats64":{"rx":{"bytes":2048,"errors":%d,"dropped":%d},"tx":{"bytes":1024,"errors":%d,"dropped":%d}}}`,
		name, rxErrors, rxDropped, txErrors, txDropped,
	)
}

// readOutputWithSysfs appends the optional `===SYSFS===` section. An empty sysfs
// string omits it, matching legacy fixtures and old hosts.
func readOutputWithSysfs(links, sysfs string) string {
	out := readOutput("[]", links)
	if sysfs != "" {
		out += "\n===SYSFS===\n" + sysfs
	}
	return out
}

func TestInterfacesPlugin_ReadLinkSpeedAndCounters(t *testing.T) {
	cases := []struct {
		name       string
		out        string
		wantSpeed  string
		wantRXErr  int64
		wantTXErr  int64
		wantRXDrop int64
		wantTXDrop int64
		wantRX     string
	}{
		{
			name:       "negotiated speed duplex and counters",
			out:        readOutputWithSysfs("["+linkWithCounters("eth0", 3, 1, 0, 2)+"]", "eth0\t2500\tfull\n"),
			wantSpeed:  "2500 Mbps (Full Duplex)",
			wantRXErr:  3,
			wantTXErr:  1,
			wantTXDrop: 2,
			wantRX:     "2 KiB",
		},
		{
			name:      "kernel reports no speed",
			out:       readOutputWithSysfs("["+linkWithCounters("eth1", 0, 0, 0, 0)+"]", "eth1\t-1\tunknown\n"),
			wantSpeed: "unknown",
			wantRX:    "2 KiB",
		},
		{
			name:      "empty duplex keeps the speed",
			out:       readOutputWithSysfs("["+linkWithCounters("eth2", 0, 0, 0, 0)+"]", "eth2\t100\t\n"),
			wantSpeed: "100 Mbps",
			wantRX:    "2 KiB",
		},
		{
			name:      "empty speed and duplex",
			out:       readOutputWithSysfs("["+linkWithCounters("eth3", 0, 0, 0, 0)+"]", "eth3\t\t\n"),
			wantSpeed: "unknown",
			wantRX:    "2 KiB",
		},
		{
			name:      "half duplex",
			out:       readOutputWithSysfs("["+linkWithCounters("eth4", 0, 0, 0, 0)+"]", "eth4\t1000\thalf\n"),
			wantSpeed: "1000 Mbps (Half Duplex)",
			wantRX:    "2 KiB",
		},
		{
			name:       "missing sysfs section still reads counters",
			out:        readOutputWithSysfs("["+linkWithCounters("eth0", 5, 0, 1, 7)+"]", ""),
			wantSpeed:  "unknown",
			wantRXErr:  5,
			wantRXDrop: 1,
			wantTXDrop: 7,
			wantRX:     "2 KiB",
		},
		{
			name:      "absent stats64 yields zero counters and bytes",
			out:       readOutputWithSysfs(`[{"ifname":"eth0","operstate":"UP","flags":["UP"],"mtu":1500}]`, "eth0\t1000\tfull\n"),
			wantSpeed: "1000 Mbps (Full Duplex)",
			wantRX:    "0 B",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ifaces := readIfaces(t, tc.out)
			if len(ifaces) != 1 {
				t.Fatalf("expected 1 interface, got %d", len(ifaces))
			}
			iface := ifaces[0]
			if iface["speed"] != tc.wantSpeed {
				t.Errorf("speed = %v, want %q", iface["speed"], tc.wantSpeed)
			}
			for key, want := range map[string]int64{
				"rxErrors": tc.wantRXErr, "txErrors": tc.wantTXErr,
				"rxDropped": tc.wantRXDrop, "txDropped": tc.wantTXDrop,
			} {
				if iface[key] != want {
					t.Errorf("%s = %v, want %d", key, iface[key], want)
				}
			}
			if iface["rx"] != tc.wantRX {
				t.Errorf("rx = %v, want %q", iface["rx"], tc.wantRX)
			}
		})
	}
}

func TestInterfacesPlugin_ReadAddressSelection(t *testing.T) {
	cases := []struct {
		name  string
		addrs string
		want  string
	}{
		{
			name:  "ipv6 fallback when no ipv4 is present",
			addrs: "[" + addrJSON("eth0", addrInfoJSON("inet6", "fe80::1", 64)) + "]",
			want:  "fe80::1/64",
		},
		{
			name: "ipv4 preferred over ipv6 regardless of order",
			addrs: "[" + addrJSON("eth0",
				addrInfoJSON("inet6", "fe80::1", 64),
				addrInfoJSON("inet", "10.0.0.5", 24),
			) + "]",
			want: "10.0.0.5/24",
		},
		{
			name:  "no addresses for the link",
			addrs: "[" + addrJSON("eth0") + "]",
			want:  "No IP assigned",
		},
		{
			name:  "addresses belong to another interface",
			addrs: "[" + addrJSON("wg0", addrInfoJSON("inet", "10.9.9.9", 32)) + "]",
			want:  "No IP assigned",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := readOutput(tc.addrs, "["+linkJSON("eth0", "aa:bb:cc:dd:ee:ff", "UP", []string{"UP"}, 1500, 0, 0)+"]")
			ifaces := readIfaces(t, out)
			if len(ifaces) != 1 {
				t.Fatalf("expected 1 interface, got %d", len(ifaces))
			}
			if ifaces[0]["ip"] != tc.want {
				t.Errorf("ip = %v, want %q", ifaces[0]["ip"], tc.want)
			}
		})
	}
}

func TestInterfacesPlugin_ReadLinkStateAndFallbacks(t *testing.T) {
	cases := []struct {
		name       string
		link       string
		wantStatus string
		wantMAC    string
		wantMTU    int
		wantRX     string
		wantTX     string
	}{
		{
			name:       "up flag without carrier",
			link:       linkJSON("eth0", "", "DOWN", []string{"UP"}, 1500, 0, 0),
			wantStatus: "UP / NO-CARRIER",
			wantMAC:    "N/A",
			wantMTU:    1500,
			wantRX:     "0 B",
			wantTX:     "0 B",
		},
		{
			name:       "carrier but no up flag",
			link:       linkJSON("eth0", "aa:bb:cc:dd:ee:ff", "UP", nil, 1500, 0, 0),
			wantStatus: "DOWN",
			wantMAC:    "aa:bb:cc:dd:ee:ff",
			wantMTU:    1500,
			wantRX:     "0 B",
			wantTX:     "0 B",
		},
		{
			name:       "up flag with unknown carrier",
			link:       linkJSON("eth0", "aa:bb:cc:dd:ee:ff", "UNKNOWN", []string{"BROADCAST", "UP"}, 1400, 0, 0),
			wantStatus: "UP / CARRIER",
			wantMAC:    "aa:bb:cc:dd:ee:ff",
			wantMTU:    1400,
			wantRX:     "0 B",
			wantTX:     "0 B",
		},
		{
			name:       "zero mtu falls back to default and stats are humanized",
			link:       linkJSON("eth0", "", "DOWN", nil, 0, 1024, 1048576),
			wantStatus: "DOWN",
			wantMAC:    "N/A",
			wantMTU:    1500,
			wantRX:     "1 KiB",
			wantTX:     "1.0 MiB",
		},
		{
			name:       "gib stats",
			link:       linkJSON("eth0", "aa:bb:cc:dd:ee:ff", "UP", []string{"UP"}, 9000, 1073741824, 500),
			wantStatus: "UP / CARRIER",
			wantMAC:    "aa:bb:cc:dd:ee:ff",
			wantMTU:    9000,
			wantRX:     "1.00 GiB",
			wantTX:     "500 B",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ifaces := readIfaces(t, readOutput("[]", "["+tc.link+"]"))
			if len(ifaces) != 1 {
				t.Fatalf("expected 1 interface, got %d", len(ifaces))
			}
			iface := ifaces[0]
			if iface["status"] != tc.wantStatus {
				t.Errorf("status = %v, want %q", iface["status"], tc.wantStatus)
			}
			if iface["mac"] != tc.wantMAC {
				t.Errorf("mac = %v, want %q", iface["mac"], tc.wantMAC)
			}
			if iface["mtu"] != tc.wantMTU {
				t.Errorf("mtu = %v, want %d", iface["mtu"], tc.wantMTU)
			}
			if iface["rx"] != tc.wantRX {
				t.Errorf("rx = %v, want %q", iface["rx"], tc.wantRX)
			}
			if iface["tx"] != tc.wantTX {
				t.Errorf("tx = %v, want %q", iface["tx"], tc.wantTX)
			}
		})
	}
}
