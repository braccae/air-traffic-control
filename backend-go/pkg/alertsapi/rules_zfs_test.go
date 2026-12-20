package alertsapi

import (
	"encoding/json"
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

// zpoolPool renders one `zpool status` pool stanza with a config tree and an
// errors line.
func zpoolPool(name, state, errors string) string {
	return "  pool: " + name + "\n" +
		" state: " + state + "\n" +
		"status: One or more devices could not be used\n" +
		"config:\n\n" +
		"\tNAME        STATE     READ WRITE CKSUM\n" +
		"\t" + name + "        " + state + "     0     0     0\n" +
		"\t  mirror-0  " + state + "     0     0     0\n" +
		"\t    sda     ONLINE       0     0     0\n" +
		"\t    sdb     FAULTED      3     0     0\n" +
		"errors: " + errors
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
			alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionZFS: tc.raw})
			if got := strings.Join(alertKeys(alerts), " "); got != strings.Join(tc.wantAlerts, " ") {
				t.Fatalf("alerts = %q, want %q", got, strings.Join(tc.wantAlerts, " "))
			}
			if len(warnings) != tc.wantWarn {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarn)
			}
			if tc.wantMsg != "" {
				messages := make([]string, 0, len(alerts))
				for _, alert := range alerts {
					messages = append(messages, alert.Message)
				}
				if joined := strings.Join(messages, " | "); !strings.Contains(joined, tc.wantMsg) {
					t.Fatalf("messages = %q, want %q", joined, tc.wantMsg)
				}
			}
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
