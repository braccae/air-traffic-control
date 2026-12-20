package readonlyapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// TestSectionRoutesOffline drives every cached-section route end to end through
// the mux: a live probe (fresh envelope + persistence), the cached read, and the
// refresh=true bypass.
func TestSectionRoutesOffline(t *testing.T) {
	fixtures := []struct {
		name    string
		path    string
		out     string
		wantKey []string
	}{
		{
			name: "storage",
			path: "/api/nodes/node-1/storage",
			out: `{"filesystems":[{"target":"/","fstype":"btrfs"}]}
===ZFS===
tank/data 1.2T 800G
===ZPOOL===
  pool: tank
 state: ONLINE
===ZPOOL_LIST===
tank	7.27T	3.14T	4.13T	43%	ONLINE
===BTRFS===
Label: none  uuid: abc`,
			wantKey: []string{"findmnt", "zfsList", "zpoolStatus", "zpoolList", "btrfs"},
		},
		{
			name: "shares",
			path: "/api/nodes/node-1/shares",
			out: `/data 192.168.1.0/24(rw,sync)
===SAMBA===
[share]
	path = /srv
===ZFS_SHARES===
tank/share /export
===NET_CONF===
zone public
===SERVICES===
nfs-server active
smb inactive`,
			wantKey: []string{"nfs", "samba", "zfsShares", "netConf", "services"},
		},
		{
			name: "interfaces",
			path: "/api/nodes/node-1/interfaces",
			out: `[{"ifname":"lo","addr_info":[{"family":"inet","local":"127.0.0.1","prefixlen":8}]},{"ifname":"tailscale0","addr_info":[{"family":"inet6","local":"fd7a::1","prefixlen":64}]},{"ifname":"eth0.10","addr_info":[]},{"ifname":"docker0","addr_info":[{"family":"inet","local":"172.17.0.1","prefixlen":16}]},{"ifname":"veth123","addr_info":[]},{"ifname":"enp1s0","addr_info":[]}]
===LINK===
[{"ifname":"lo","address":"00:00:00:00:00:00","mtu":65536,"operstate":"UNKNOWN","flags":["UP","LOOPBACK"],"stats64":{"rx":{"bytes":2048},"tx":{"bytes":1024}}},{"ifname":"tailscale0","address":"aa:bb","mtu":1280,"operstate":"UP","flags":["UP"],"stats64":{"rx":{"bytes":1572864},"tx":{"bytes":1073741824}}},{"ifname":"eth0.10","address":"cc:dd","mtu":1500,"operstate":"DOWN","flags":[]},{"ifname":"docker0","mtu":1500,"operstate":"UP","flags":["UP"]},{"ifname":"veth123","mtu":1500,"operstate":"DOWN","flags":[]},{"ifname":"enp1s0","mtu":0,"operstate":"UP","flags":[]}]`,
			wantKey: []string{"interfaces"},
		},
		{
			name: "vms",
			path: "/api/nodes/node-1/vms",
			out: `/usr/bin/virsh
===VIRSH_LIST===
 Id   Name   State
--------------------------
 1    web    running
 -    db     shut off
 x    weird  paused
===SERVICES===
active
===KVM===
kvm_amd 114688 0`,
			wantKey: []string{"hasVirsh", "hasKvm", "serviceStatus", "kvmModule", "hypervisor", "vms"},
		},
		{
			name: "firewall",
			path: "/api/nodes/node-1/firewall",
			out: `running
===ZONES===
public (active)
  target: default
  interfaces: eth0 tailscale0
trusted (active)
  interfaces: tailscale0
===LIST_ALL===
public (active)
  services: ssh dhcpv6-client
  ports: 8080/tcp 53/udp
  rich rules:
	rule family="ipv4" source address="10.0.0.0/8" port port="443" protocol="tcp" accept
	rule family="ipv4" protocol value="icmp" accept
	rule family="ipv4" source address="10.1.0.0/16" drop
===NFT===
table inet firewalld`,
			wantKey: []string{"status", "nftablesActive", "backend", "zones", "services", "ports", "rules"},
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{fn: func(string) (string, error) { return tc.out, nil }}
			api, _ := newHandlerAPI(t, runner)

			body := wantOK(t, doRequest(t, api, http.MethodGet, tc.path))
			if body["success"] != true || body["fromCache"] != false {
				t.Fatalf("live envelope = %v", body)
			}
			for _, k := range tc.wantKey {
				if _, ok := body[k]; !ok {
					t.Fatalf("missing key %q in %v", k, body)
				}
			}

			// The probe result was persisted, so the next read is a cache hit.
			body = wantOK(t, doRequest(t, api, http.MethodGet, tc.path))
			if body["fromCache"] != true {
				t.Fatalf("second read fromCache = %v, want true", body["fromCache"])
			}

			// refresh=true bypasses the still-fresh cache row.
			body = wantOK(t, doRequest(t, api, http.MethodGet, tc.path+"?refresh=true"))
			if body["fromCache"] != false {
				t.Fatalf("refresh read fromCache = %v, want false", body["fromCache"])
			}
		})
	}
}

// TestSectionRoutesMethodAndResolveErrors pins the non-GET and resolver-failure
// branches shared by every cached-section handler.
func TestSectionRoutesMethodAndResolveErrors(t *testing.T) {
	paths := []string{
		"/api/nodes/node-1/storage", "/api/nodes/node-1/shares",
		"/api/nodes/node-1/interfaces", "/api/nodes/node-1/vms",
		"/api/nodes/node-1/firewall", "/api/nodes/node-1/disks",
		"/api/nodes/node-1/users", "/api/nodes/node-1/system-logs",
		"/api/nodes/node-1/containers", "/api/nodes/node-1/telemetry/glances",
	}

	api, _ := newHandlerAPI(t, &fakeRunner{})
	for _, path := range paths {
		if rr := doRequest(t, api, http.MethodPost, path); rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s status = %d, want 405", path, rr.Code)
		}
	}

	api.resolver = fakeNodeResolver{err: errors.New("dial 100.64.0.10:22: connection refused")}
	for _, path := range paths {
		rr := doRequest(t, api, http.MethodGet, path)
		if rr.Code != http.StatusOK && rr.Code != http.StatusInternalServerError && rr.Code != http.StatusBadGateway {
			t.Errorf("GET %s status = %d", path, rr.Code)
		}
		if rr.Code == http.StatusOK {
			body := decodeBody(t, rr)
			if body["success"] != false {
				t.Errorf("GET %s success = %v, want false on resolve error", path, body["success"])
			}
		}
	}
}

func TestDisksRouteOffline(t *testing.T) {
	lsblk := `{"blockdevices":[` +
		`{"name":"nvme0n1","size":2000398934016,"type":"disk","rota":false,"model":"Sabrent","tran":"","mountpoints":["/","/boot"],` +
		`"children":[{"name":"nvme0n1p1","size":536870912,"type":"part","fstype":"vfat","mountpoints":["/boot/efi"]}]},` +
		`{"name":"sda","size":1000,"type":"disk","mountpoint":null,"children":[]}]}`
	runner := &fakeRunner{fn: func(string) (string, error) {
		return lsblk + "\n===SMART===\n/dev/nvme0n1 -d nvme -T 0\n", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks"))
	if body["smartAvailable"] != true {
		t.Fatalf("smartAvailable = %v", body["smartAvailable"])
	}
	disks, _ := body["disks"].([]any)
	if len(disks) != 2 {
		t.Fatalf("disks = %d, want 2", len(disks))
	}
	first, _ := disks[0].(map[string]any)
	if first["tran"] != "nvme" {
		t.Errorf("nvme tran fallback = %v", first["tran"])
	}
	// smartctl is present but the fake host answers no health verdict for the
	// per-device -H query, so the honest status is UNKNOWN (not PASSED).
	if first["mountpoint"] != "/, /boot" || first["smartStatus"] != "UNKNOWN" {
		t.Errorf("first disk = %v", first)
	}
	if summary, _ := body["smartHealth"].(map[string]any); summary["unknown"] != float64(2) {
		t.Errorf("smartHealth = %v, want 2 unknown", body["smartHealth"])
	}
	children, _ := first["children"].([]any)
	if len(children) != 1 {
		t.Fatalf("children = %v", children)
	}
	if child, _ := children[0].(map[string]any); child["size"] != "512.0 MB" {
		t.Errorf("child size = %v", child["size"])
	}
	second, _ := disks[1].(map[string]any)
	if second["size"] != "1000 B" || second["mountpoint"] != nil {
		t.Errorf("second disk = %v", second)
	}

	// No smartctl: keep the kernel-sysfs status and surface the warning.
	runner.fn = func(string) (string, error) { return lsblk + "\n===SMART===\nNO_SMART\n", nil }
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks?refresh=true"))
	if body["smartAvailable"] != false {
		t.Fatalf("smartAvailable = %v, want false", body["smartAvailable"])
	}
	if _, ok := body["smartWarning"]; !ok {
		t.Fatalf("missing smartWarning in %v", body)
	}
	disks, _ = body["disks"].([]any)
	first, _ = disks[0].(map[string]any)
	if first["smartStatus"] != "Kernel sysfs: Live" {
		t.Errorf("smartStatus without smartctl = %v, want kernel sysfs fallback", first["smartStatus"])
	}
}

func TestDisksRouteSMARTHealthOffline(t *testing.T) {
	cases := []struct {
		name      string
		device    string
		smart     string
		err       error
		status    string
		wantCalls int
	}{
		{"ATA passed", "sda", "SMART overall-health self-assessment test result: PASSED", nil, "PASSED", 1},
		{"ATA failed", "sda", "SMART overall-health self-assessment test result: FAILED", nil, "FAILED", 1},
		{"ATA other wording", "sda", "SMART overall-health self-assessment test result: UNKNOWN", nil, "UNKNOWN", 1},
		{"NVMe ok", "sda", "SMART Health Status: OK", nil, "PASSED", 1},
		{"NVMe failed", "sda", "SMART Health Status: FAILED!", nil, "FAILED", 1},
		{"NVMe other wording", "sda", "SMART Health Status: WARNING", nil, "UNKNOWN", 1},
		{"no health text", "sda", "smartctl 7.4 2023-08-01 r5530", nil, "UNKNOWN", 1},
		{"query error", "sda", "Unknown USB bridge", errors.New("exit status 2"), "UNKNOWN", 1},
		{"unsafe device name", "sda;rm", "SMART overall-health self-assessment test result: PASSED", nil, "UNKNOWN", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lsblk := `{"blockdevices":[{"name":"` + tc.device + `","size":1024,"type":"disk"}]}`
			runner := &fakeRunner{fn: func(cmd string) (string, error) {
				switch {
				case strings.Contains(cmd, "===SMART==="):
					return lsblk + "\n===SMART===\n/dev/x -d scsi", nil
				case cmd == "smartctl -H /dev/"+tc.device:
					return tc.smart, tc.err
				}
				return "", nil
			}}
			api, _ := newHandlerAPI(t, runner)

			body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks"))
			disks, _ := body["disks"].([]any)
			if len(disks) != 1 {
				t.Fatalf("disks = %d, want 1", len(disks))
			}
			first, _ := disks[0].(map[string]any)
			if first["smartStatus"] != tc.status {
				t.Errorf("smartStatus = %v, want %s", first["smartStatus"], tc.status)
			}
			calls := 0
			for _, cmd := range runner.commands() {
				if strings.Contains(cmd, "smartctl -H") {
					calls++
				}
			}
			if calls != tc.wantCalls {
				t.Errorf("-H calls = %d, want %d", calls, tc.wantCalls)
			}
			if summary, _ := body["smartHealth"].(map[string]any); summary[strings.ToLower(tc.status)] != float64(1) {
				t.Errorf("smartHealth = %v, want one %s", body["smartHealth"], tc.status)
			}
		})
	}
}

func TestDisksRouteSMARTHealthQueryCapOffline(t *testing.T) {
	const total = 40
	var b strings.Builder
	b.WriteString(`{"blockdevices":[`)
	for i := 0; i < total; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"name":"d`)
		b.WriteString(strconv.Itoa(i))
		b.WriteString(`","size":1024,"type":"disk"}`)
	}
	b.WriteString(`]}`)

	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "===SMART==="):
			return b.String() + "\n===SMART===\nscan", nil
		case strings.HasPrefix(cmd, "smartctl -H "):
			return "SMART overall-health self-assessment test result: PASSED", nil
		}
		return "", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks"))
	calls := 0
	for _, cmd := range runner.commands() {
		if strings.Contains(cmd, "smartctl -H") {
			calls++
		}
	}
	if calls != 32 {
		t.Fatalf("-H calls = %d, want 32", calls)
	}
	disks, _ := body["disks"].([]any)
	if last, _ := disks[total-1].(map[string]any); last["smartStatus"] != "UNKNOWN" {
		t.Errorf("disk past the cap = %v, want UNKNOWN", disks[total-1])
	}
	summary, _ := body["smartHealth"].(map[string]any)
	if summary["passed"] != float64(32) || summary["unknown"] != float64(total-32) {
		t.Errorf("smartHealth = %v, want passed=32 unknown=8", body["smartHealth"])
	}
	if warning, _ := body["smartWarning"].(string); !strings.Contains(warning, "capped at 32") {
		t.Errorf("smartWarning = %q, want the cap warning", warning)
	}
}

func TestUsersRouteOffline(t *testing.T) {
	out := "root:x:0:0:root:/root:/bin/bash\n" +
		"core:x:1000:1000:Core:/home/core:/bin/bash\n" +
		"svc:x:2900:2900::/srv:/sbin/nologin\n" +
		"===SUBUID===\ncore:655360:65536\n"
	api, _ := newHandlerAPI(t, &fakeRunner{fn: func(string) (string, error) { return out, nil }})

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/users"))
	users, _ := body["users"].([]any)
	all, _ := body["allUsers"].([]any)
	if len(users) != 2 || len(all) != 3 {
		t.Fatalf("users = %d, allUsers = %d", len(users), len(all))
	}
}

func TestPodmanLogsRouteOffline(t *testing.T) {
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		if strings.Contains(cmd, "journalctl") {
			return "journal line\n", nil
		}
		return "container line\n", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	cases := []struct {
		path    string
		wantCmd string
	}{
		{"/api/podman/logs?target=web", "podman logs --tail 100 web"},
		{"/api/podman/logs?target=kernel", "journalctl -n 100"},
		{"/api/podman/logs?target=audit", "journalctl -u sshd"},
		{"/api/podman/logs?target=web&user=core&uid=1234", "--user core"},
	}
	for _, tc := range cases {
		body := wantOK(t, doRequest(t, api, http.MethodGet, tc.path))
		if body["success"] != true {
			t.Fatalf("%s success = %v", tc.path, body["success"])
		}
		cmds := runner.commands()
		if last := cmds[len(cmds)-1]; !strings.Contains(last, tc.wantCmd) {
			t.Errorf("%s command = %q, want %q", tc.path, last, tc.wantCmd)
		}
	}
	if last := runner.commands()[len(runner.commands())-1]; !strings.Contains(last, "/run/user/1234") {
		t.Errorf("uid query not honoured: %q", last)
	}

	runner.fn = func(string) (string, error) { return " \n\n", nil }
	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/podman/logs?target=web"))
	if body["success"] != false || !strings.Contains(body["error"].(string), "No logs available") {
		t.Fatalf("empty logs envelope = %v", body)
	}

	runner.fn = func(string) (string, error) { return "", errors.New("ssh: command failed") }
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/podman/logs?target=web"))
	if body["success"] != false || body["error"] != "ssh: command failed" {
		t.Fatalf("runner error envelope = %v", body)
	}

	emptyStore := openEmptyStore(t)
	body = wantOK(t, doRequest(t, &API{store: emptyStore}, http.MethodGet, "/api/podman/logs?target=web"))
	if body["success"] != false || body["error"] != "Failed to fetch logs for web" {
		t.Fatalf("no-host envelope = %v", body)
	}
}

func TestSystemLogsRouteOffline(t *testing.T) {
	runner := &fakeRunner{fn: func(string) (string, error) {
		return "line one\n\nline two  \r\n", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet,
		"/api/system/logs?source=journald&unit=nginx&user=core&priority=err&since=1h&grep=it's&lines=50"))
	filter, _ := body["filter"].(map[string]any)
	if filter["source"] != "journald" || filter["unit"] != "nginx" || filter["user"] != "core" ||
		filter["priority"] != "err" || filter["since"] != "1 hour ago" || filter["lines"] != float64(50) {
		t.Fatalf("filter = %v", filter)
	}
	if lines, _ := body["lines"].([]any); len(lines) != 2 || lines[0] != "line one" || lines[1] != "line two" {
		t.Fatalf("lines = %v", body["lines"])
	}
	if cmd := runner.commands()[0]; !strings.Contains(cmd, `-g 'it'\''s'`) || !strings.Contains(cmd, "_UID=1000") {
		t.Fatalf("journalctl command = %q", cmd)
	}

	// Node-scoped route through the path value, and the dmesg source branch.
	doRequest(t, api, http.MethodGet, "/api/nodes/node-1/system-logs?source=dmesg")
	if cmd := runner.commands()[1]; !strings.Contains(cmd, "(journalctl") || !strings.Contains(cmd, "dmesg -T") {
		t.Fatalf("dmesg command = %q", cmd)
	}

	runner.fn = func(string) (string, error) { return "", errors.New("journalctl: permission denied") }
	rr := doRequest(t, api, http.MethodGet, "/api/system/logs")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("runner error status = %d", rr.Code)
	}

	emptyStore := openEmptyStore(t)
	body = wantOK(t, doRequest(t, &API{store: emptyStore}, http.MethodGet, "/api/system/logs"))
	if body["success"] != false || body["error"] != "Failed to retrieve system logs from node" {
		t.Fatalf("no-host envelope = %v", body)
	}
}

func TestSanitizeLogFilterAndCommand(t *testing.T) {
	f := sanitizeLogFilter(map[string]string{
		"lines": "0", "source": " SSHD ", "unit": "bad unit", "user": "bad user",
		"priority": "warning", "since": "1d", "grep": "  foo\x00bar\nbaz  ",
	})
	if f.Lines != 1 || f.Source != "sshd" || f.Unit != "" || f.User != "" ||
		f.Priority != "warning" || f.Since != "24 hours ago" || f.Grep != "foobarbaz" {
		t.Fatalf("filter = %+v", f)
	}
	if f := sanitizeLogFilter(map[string]string{"lines": "5000"}); f.Lines != 1000 {
		t.Errorf("lines clamp = %d, want 1000", f.Lines)
	}
	if f := sanitizeLogFilter(map[string]string{"lines": "abc", "priority": "all", "since": "all"}); f.Lines != 100 || f.Priority != "" || f.Since != "" {
		t.Errorf("defaults = %+v", f)
	}
	if f := sanitizeLogFilter(map[string]string{"since": "a;rm -rf /"}); f.Since != "" {
		t.Errorf("unsafe since accepted: %q", f.Since)
	}
	if got := escapeShellSingleQuote("it's"); got != `it'\''s` {
		t.Errorf("escape = %q", got)
	}

	cmd := buildJournalctlCommand(logFilter{Source: "journald", Unit: "nginx", User: "root", Priority: "crit", Since: "1 hour ago", Lines: 10})
	for _, want := range []string{"-n 10", "-u nginx", "_UID=0", "-p crit", `--since="1 hour ago"`} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command %q missing %q", cmd, want)
		}
	}
	if cmd := buildJournalctlCommand(logFilter{Source: "audit", Unit: "ignored", User: "4242", Lines: 5}); !strings.Contains(cmd, "-u sshd") || !strings.Contains(cmd, "_UID=4242") {
		t.Errorf("audit command = %q", cmd)
	}
	if cmd := buildJournalctlCommand(logFilter{Source: "journald", User: "someone", Lines: 5}); !strings.Contains(cmd, "$(id -u someone") {
		t.Errorf("named user command = %q", cmd)
	}
}
