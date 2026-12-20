package alertsapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// zfsSection wraps zpool status text in the cached zfs payload shape emitted
// by the storage/zfs plugin.
func zfsSection(zpoolStatus string) json.RawMessage {
	raw, err := json.Marshal(map[string]string{
		"findmnt":     "/mnt/tank/data zfs rw 0 0",
		"zfsList":     "tank/data\t/mnt/tank/data",
		"zpoolStatus": zpoolStatus,
		"zpoolList":   "tank\t1.8T\t1.2T\t33\t0\t-",
	})
	if err != nil {
		panic(err) // a map[string]string cannot fail to marshal
	}
	return raw
}

// zpoolStanza renders one `zpool status` pool stanza with the given config
// rows (indentation included) and errors line.
func zpoolStanza(name, state, errors string, config ...string) string {
	lines := []string{
		"  pool: " + name,
		" state: " + state,
		"status: One or more devices could not be used",
		"config:",
		"",
		"\tNAME        STATE     READ WRITE CKSUM",
	}
	lines = append(lines, config...)
	lines = append(lines, "errors: "+errors)
	return strings.Join(lines, "\n")
}

// zpoolPool renders one pool stanza whose config leaves are healthy, so the
// pool cases stay single-alert.
func zpoolPool(name, state, errors string) string {
	return zpoolStanza(name, state, errors,
		"\t"+name+"        "+state+"     0     0     0",
		"\t  mirror-0  ONLINE       0     0     0",
		"\t    sda     ONLINE       0     0     0",
		"\t    sdb     ONLINE       0     0     0",
	)
}

// checkZFS evaluates one zfs section and asserts the exact alert keys
// (severity/kind/source, in order), the warning count and, when set, that some
// message contains wantMsg.
func checkZFS(t *testing.T, raw json.RawMessage, wantAlerts []string, wantMsg string, wantWarn int) {
	t.Helper()
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionZFS: raw})
	if got := strings.Join(alertKeys(alerts), " "); got != strings.Join(wantAlerts, " ") {
		t.Fatalf("alerts = %q, want %q", got, strings.Join(wantAlerts, " "))
	}
	if len(warnings) != wantWarn {
		t.Fatalf("warnings = %v, want %d", warnings, wantWarn)
	}
	if wantMsg == "" {
		return
	}
	messages := make([]string, 0, len(alerts))
	for _, alert := range alerts {
		messages = append(messages, alert.Message)
	}
	if joined := strings.Join(messages, " | "); !strings.Contains(joined, wantMsg) {
		t.Fatalf("messages = %q, want %q", joined, wantMsg)
	}
}

func TestEvaluateZFS(t *testing.T) {
	cases := []struct {
		name       string
		raw        json.RawMessage
		wantAlerts []string
		wantWarn   int
		wantMsg    string
	}{
		{
			name:       "degraded pool is a warning",
			raw:        zfsSection(zpoolPool("tank", "DEGRADED", "No known data errors")),
			wantAlerts: []string{"warning/zfs_pool_degraded/tank"},
			wantMsg:    "ZFS pool tank is DEGRADED",
		},
		{
			name:       "faulted pool is critical",
			raw:        zfsSection(zpoolPool("tank", "FAULTED", "No known data errors")),
			wantAlerts: []string{"critical/zfs_pool_failed/tank"},
			wantMsg:    "ZFS pool tank is FAULTED",
		},
		{
			name:       "unavail pool is critical",
			raw:        zfsSection(zpoolPool("tank", "UNAVAIL", "No known data errors")),
			wantAlerts: []string{"critical/zfs_pool_failed/tank"},
		},
		{
			name:       "removed pool is critical",
			raw:        zfsSection(zpoolPool("tank", "REMOVED", "No known data errors")),
			wantAlerts: []string{"critical/zfs_pool_failed/tank"},
		},
		{
			name:       "suspended pool is critical",
			raw:        zfsSection(zpoolPool("tank", "SUSPENDED", "No known data errors")),
			wantAlerts: []string{"critical/zfs_pool_failed/tank"},
		},
		{
			name:       "offline pool is a warning",
			raw:        zfsSection(zpoolPool("tank", "OFFLINE", "No known data errors")),
			wantAlerts: []string{"warning/zfs_pool_degraded/tank"},
			wantMsg:    "ZFS pool tank is OFFLINE",
		},
		{
			name:       "data errors are critical even when online",
			raw:        zfsSection(zpoolPool("tank", "ONLINE", "3 data errors")),
			wantAlerts: []string{"critical/zfs_pool_failed/tank"},
			wantMsg:    "ZFS pool tank is ONLINE: 3 data errors",
		},
		{
			name: "healthy pool is quiet",
			raw:  zfsSection(zpoolPool("tank", "ONLINE", "No known data errors")),
		},
		{
			name: "two pools alert only for the bad one",
			raw: zfsSection(strings.Join([]string{
				zpoolPool("tank", "DEGRADED", "No known data errors"),
				zpoolPool("backup", "ONLINE", "No known data errors"),
			}, "\n")),
			wantAlerts: []string{"warning/zfs_pool_degraded/tank"},
			wantMsg:    "ZFS pool tank is DEGRADED",
		},
		{
			name:       "unknown state is a warning naming the raw state",
			raw:        zfsSection(zpoolPool("tank", "WEIRD", "No known data errors")),
			wantAlerts: []string{"warning/zfs_pool_degraded/tank"},
			wantMsg:    "ZFS pool tank is WEIRD",
		},
		{
			name:     "NO_ZPOOL is a warning, never a fake alert",
			raw:      zfsSection("NO_ZPOOL"),
			wantWarn: 1,
		},
		{
			name:     "empty zpoolStatus is a warning",
			raw:      zfsSection(""),
			wantWarn: 1,
		},
		{
			name:     "missing zpoolStatus is a warning",
			raw:      json.RawMessage(`{"findmnt":"/mnt zfs rw 0 0","zfsList":"tank/data"}`),
			wantWarn: 1,
		},
		{
			name:     "wrong zpoolStatus type is a warning",
			raw:      json.RawMessage(`{"zpoolStatus":42}`),
			wantWarn: 1,
		},
		{
			name:     "malformed JSON is a warning",
			raw:      json.RawMessage(`{not json`),
			wantWarn: 1,
		},
		{
			name:     "null section is a warning",
			raw:      json.RawMessage(`null`),
			wantWarn: 1,
		},
		{
			name:     "array section is a warning",
			raw:      json.RawMessage(`[]`),
			wantWarn: 1,
		},
		{
			name:     "empty section is a warning",
			raw:      json.RawMessage(``),
			wantWarn: 1,
		},
		{
			name:     "pool without a state is skipped with a warning",
			raw:      zfsSection("  pool: tank\nerrors: No known data errors"),
			wantWarn: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkZFS(t, tc.raw, tc.wantAlerts, tc.wantMsg, tc.wantWarn)
		})
	}
}

func TestEvaluateZFSAbsentSection(t *testing.T) {
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{
		sectionStorage: storageJSON(t, "", ""),
	})
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want nothing without a zfs section", alerts, warnings)
	}
}

// TestEvaluateZFSVdevs covers the per-vdev rule end to end: one table row per
// reachability case, each with fake zpool text and the exact alert keys.
func TestEvaluateZFSVdevs(t *testing.T) {
	cases := []struct {
		name       string
		zpool      string
		wantAlerts []string
		wantMsg    string
		wantWarn   int
	}{
		{
			name: "healthy online mirror has no vdev alert",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     ONLINE       0     0     0",
				"\t    sdb     ONLINE       0     0     0",
			),
		},
		{
			name: "faulted disk under a degraded pool alerts twice",
			zpool: zpoolStanza("tank", "DEGRADED", "No known data errors",
				"\ttank        DEGRADED     0     0     0",
				"\t  mirror-0  DEGRADED     0     0     0",
				"\t    sda     ONLINE       0     0     0",
				"\t    sdb     FAULTED      3     1     7  too many errors",
			),
			wantAlerts: []string{
				"critical/zfs_pool_failed/tank/mirror-0/sdb",
				"warning/zfs_pool_degraded/tank",
			},
			wantMsg: "ZFS vdev sdb in pool tank is FAULTED (read 3, write 1, cksum 7): too many errors",
		},
		{
			name: "checksum errors on an online pool are critical",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     ONLINE       0     0    12",
				"\t    sdb     ONLINE       0     0     0",
			),
			wantAlerts: []string{"critical/zfs_pool_failed/tank/mirror-0/sda"},
			wantMsg:    "ZFS vdev sda in pool tank is ONLINE (cksum 12)",
		},
		{
			name: "offline leaf is a warning",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     ONLINE       0     0     0",
				"\t    sdb     OFFLINE      0     0     0",
			),
			wantAlerts: []string{"warning/zfs_pool_degraded/tank/mirror-0/sdb"},
			wantMsg:    "ZFS vdev sdb in pool tank is OFFLINE",
		},
		{
			name: "spares are skipped",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     ONLINE       0     0     0",
				"\tspares",
				"\t  sdc       AVAIL",
				"\t  sdd       INUSE",
			),
		},
		{
			name: "faulted log device under an online pool",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     ONLINE       0     0     0",
				"\t  logs",
				"\t    nvme0n1p1  FAULTED     0     0     0",
			),
			wantAlerts: []string{"critical/zfs_pool_failed/tank/logs/nvme0n1p1"},
			wantMsg:    "ZFS vdev nvme0n1p1 in pool tank is FAULTED",
		},
		{
			name: "three-level path joins its ancestors",
			zpool: zpoolStanza("tank", "DEGRADED", "No known data errors",
				"\ttank        DEGRADED     0     0     0",
				"\t  mirror-0  DEGRADED     0     0     0",
				"\t    sdb     FAULTED      0     0     0",
			),
			wantAlerts: []string{
				"critical/zfs_pool_failed/tank/mirror-0/sdb",
				"warning/zfs_pool_degraded/tank",
			},
			wantMsg: "ZFS vdev sdb in pool tank is FAULTED",
		},
		{
			name: "childless cache group is quiet",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     ONLINE       0     0     0",
				"\tcache",
			),
		},
		{
			name: "unparsable count warns and keeps the row",
			zpool: zpoolStanza("tank", "DEGRADED", "No known data errors",
				"\ttank        DEGRADED     0     0     0",
				"\t  mirror-0  DEGRADED     0     0     0",
				"\t    sdb     FAULTED      abc     0     0",
			),
			wantAlerts: []string{
				"critical/zfs_pool_failed/tank/mirror-0/sdb",
				"warning/zfs_pool_degraded/tank",
			},
			wantMsg:  "ZFS vdev sdb in pool tank is FAULTED",
			wantWarn: 1,
		},
		{
			name: "numeric state skips the row",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sda     5     0     0",
			),
			wantWarn: 1,
		},
		{
			name: "suffixed count is 1024-based",
			zpool: zpoolStanza("tank", "ONLINE", "No known data errors",
				"\ttank        ONLINE       0     0     0",
				"\t  mirror-0  ONLINE       0     0     0",
				"\t    sdb     ONLINE       0     0     1.5K",
			),
			wantAlerts: []string{"critical/zfs_pool_failed/tank/mirror-0/sdb"},
			wantMsg:    "ZFS vdev sdb in pool tank is ONLINE (cksum 1536)",
		},
		{
			name:  "empty config has no vdevs and no warning",
			zpool: "  pool: tank\n state: ONLINE\nconfig:\n\nerrors: No known data errors",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkZFS(t, zfsSection(tc.zpool), tc.wantAlerts, tc.wantMsg, tc.wantWarn)
		})
	}
}

// TestParseZpoolStatusVdevTree parses the documented sample: the root row is
// not a vdev, paths follow the indentation and only childless rows are leaves.
func TestParseZpoolStatusVdevTree(t *testing.T) {
	status := strings.Join([]string{
		"  pool: tank",
		" state: DEGRADED",
		"  scan: scrub repaired 0B in 0 days 00:01:12 with 0 errors on Sun Dec 20 21:00:00 2026",
		"config:",
		"",
		"\tNAME        STATE     READ WRITE CKSUM",
		"\ttank        DEGRADED     0     0     0",
		"\t  mirror-0  DEGRADED     0     0     0",
		"\t    sda     ONLINE       0     0     0",
		"\t    sdb     FAULTED      3     1     7  too many errors",
		"\t  logs",
		"\t    nvme0n1p1  ONLINE     0     0     0",
		"\t  cache",
		"\t    nvme0n1p2  FAULTED    0     0     0",
		"\tspares",
		"\t  sdc       AVAIL",
		"",
		"errors: No known data errors",
	}, "\n")

	pools, warnings := parseZpoolStatus(status)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	if len(pools) != 1 {
		t.Fatalf("pools = %d, want 1", len(pools))
	}
	pool := pools[0]
	if pool.Name != "tank" || pool.State != "DEGRADED" || pool.Errors != "No known data errors" {
		t.Fatalf("pool = %+v, want tank DEGRADED with its errors line", pool)
	}
	want := []zfsVdev{
		{Name: "mirror-0", State: "DEGRADED", Path: []string{"mirror-0"}},
		{Name: "sda", State: "ONLINE", Path: []string{"mirror-0", "sda"}, Leaf: true},
		{Name: "sdb", State: "FAULTED", Note: "too many errors", Read: 3, Write: 1, Cksum: 7, Path: []string{"mirror-0", "sdb"}, Leaf: true},
		{Name: "logs", Path: []string{"logs"}},
		{Name: "nvme0n1p1", State: "ONLINE", Path: []string{"logs", "nvme0n1p1"}, Leaf: true},
		{Name: "cache", Path: []string{"cache"}},
		{Name: "nvme0n1p2", State: "FAULTED", Path: []string{"cache", "nvme0n1p2"}, Leaf: true},
		{Name: "spares", Path: []string{"spares"}},
		{Name: "sdc", State: "AVAIL", Path: []string{"spares", "sdc"}, Leaf: true},
	}
	if !reflect.DeepEqual(pool.Vdevs, want) {
		t.Fatalf("vdevs = %#v, want %#v", pool.Vdevs, want)
	}
}

// TestParseZpoolStatusVdevRows covers the tolerant row forms and their
// warnings one table row at a time.
func TestParseZpoolStatusVdevRows(t *testing.T) {
	cases := []struct {
		name      string
		config    []string
		wantVdevs []zfsVdev
		wantWarn  []string
	}{
		{
			name:      "empty config",
			wantVdevs: []zfsVdev{},
			wantWarn:  []string{},
		},
		{
			name: "numeric state is skipped with a warning",
			config: []string{
				"\ttank     ONLINE  0  0  0",
				"\t  sda    5  0  0",
			},
			wantVdevs: []zfsVdev{},
			wantWarn:  []string{`zfs pool tank: malformed vdev row "sda    5  0  0", skipped`},
		},
		{
			name: "unparsable count is zero with a warning",
			config: []string{
				"\ttank     ONLINE  0  0  0",
				"\t  sda    ONLINE  abc  0  0",
			},
			wantVdevs: []zfsVdev{{Name: "sda", State: "ONLINE", Path: []string{"sda"}, Leaf: true}},
			wantWarn:  []string{`zfs vdev sda: unparsable read count "abc", treated as 0`},
		},
		{
			name: "missing counts default to zero",
			config: []string{
				"\ttank     ONLINE  0  0  0",
				"\t  sda    ONLINE",
			},
			wantVdevs: []zfsVdev{{Name: "sda", State: "ONLINE", Path: []string{"sda"}, Leaf: true}},
			wantWarn:  []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pools, warnings := parseZpoolStatus(zpoolStanza("tank", "ONLINE", "No known data errors", tc.config...))
			if !reflect.DeepEqual(warnings, tc.wantWarn) {
				t.Fatalf("warnings = %#v, want %#v", warnings, tc.wantWarn)
			}
			if len(pools) != 1 {
				t.Fatalf("pools = %d, want 1", len(pools))
			}
			if !reflect.DeepEqual(pools[0].Vdevs, tc.wantVdevs) {
				t.Fatalf("vdevs = %#v, want %#v", pools[0].Vdevs, tc.wantVdevs)
			}
		})
	}
}

// TestParseZpoolStatusOrphans covers pool-less lines: they are ignored (or a
// missing pool name is a warning) instead of panicking.
func TestParseZpoolStatusOrphans(t *testing.T) {
	pools, warnings := parseZpoolStatus(strings.Join([]string{
		" state: ONLINE",
		"errors: No known data errors",
		"config:",
		"\tNAME STATE READ WRITE CKSUM",
		"\ttank ONLINE 0 0 0",
		"  pool:",
	}, "\n"))
	if len(pools) != 0 {
		t.Fatalf("pools = %v, want none", pools)
	}
	want := []string{"zfs pool: missing name, skipped"}
	if !reflect.DeepEqual(warnings, want) {
		t.Fatalf("warnings = %#v, want %#v", warnings, want)
	}
}

func TestParseZFSCount(t *testing.T) {
	cases := []struct {
		value string
		want  int64
		ok    bool
	}{
		{value: "12", want: 12, ok: true},
		{value: "1.5K", want: 1536, ok: true},
		{value: "2m", want: 2 << 20, ok: true},
		{value: "0G", want: 0, ok: true},
		{value: "abc", ok: false},
		{value: "", ok: false},
	}
	for _, tc := range cases {
		got, ok := parseZFSCount(tc.value)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("parseZFSCount(%q) = %d, %v; want %d, %v", tc.value, got, ok, tc.want, tc.ok)
		}
	}
}

func TestVdevIndent(t *testing.T) {
	cases := []struct {
		line string
		want int
	}{
		{line: "", want: 0},
		{line: "abc", want: 0},
		{line: "  \t x", want: 4},
	}
	for _, tc := range cases {
		if got := vdevIndent(tc.line); got != tc.want {
			t.Fatalf("vdevIndent(%q) = %d, want %d", tc.line, got, tc.want)
		}
	}
}
