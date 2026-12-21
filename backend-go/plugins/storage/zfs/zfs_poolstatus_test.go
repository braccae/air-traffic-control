package zfs

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

// poolStatusRunner is a plugin.Runner that returns one canned command output.
type poolStatusRunner struct{ out string }

func (r poolStatusRunner) RunCommand(context.Context, string) (string, error) {
	return r.out, nil
}

func TestParseZpoolStatusEmptyInputs(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"empty", ""},
		{"whitespace", "  \n\t\n"},
		{"no zpool marker", "NO_ZPOOL"},
		{"no zpool marker padded", "  NO_ZPOOL  \n"},
		{"no pools available", "no pools available"},
		{"no pools available mixed case", "  No Pools Available  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pools, malformed := ParseZpoolStatus(tc.text)
			if len(pools) != 0 || malformed != 0 {
				t.Errorf("ParseZpoolStatus(%q) = %v, %d; want nil, 0", tc.text, pools, malformed)
			}
		})
	}
}

func TestParseZpoolStatusHealthyPool(t *testing.T) {
	text := `  pool: tank
 state: ONLINE
  scan: scrub repaired 0B in 00:12:34 with 0 errors on Sun Dec 21 01:23:45 2025
config:

	NAME        STATE     READ WRITE CKSUM
	tank        ONLINE       0     0     0
	  mirror-0  ONLINE       0     0     0
	    sda     ONLINE       0     0     0

errors: No known data errors
`
	pools, malformed := ParseZpoolStatus(text)
	if malformed != 0 {
		t.Fatalf("malformed = %d, want 0", malformed)
	}
	if len(pools) != 1 {
		t.Fatalf("got %d pools, want 1", len(pools))
	}
	got := pools[0]
	if got.Pool != "tank" || got.State != "ONLINE" {
		t.Errorf("unexpected identity/state: %+v", got)
	}
	if got.ScanKind != "scrub" || got.ScanInProgress || got.ScanCanceled {
		t.Errorf("unexpected scan flags: %+v", got)
	}
	if got.PercentDone != -1 {
		t.Errorf("PercentDone = %v, want -1 (no percentage in the text)", got.PercentDone)
	}
	wantScan := time.Date(2025, 12, 21, 1, 23, 45, 0, time.UTC)
	if !got.LastScan.Equal(wantScan) {
		t.Errorf("LastScan = %v, want %v", got.LastScan, wantScan)
	}
	if got.RepairedBytes != 0 || got.ScanErrors != 0 {
		t.Errorf("unexpected scan numbers: %+v", got)
	}
	if got.ReadErrors != 0 || got.WriteErrors != 0 || got.ChecksumErrors != 0 {
		t.Errorf("unexpected config counters: %+v", got)
	}
	if got.KnownDataErrors || got.DataErrors != 0 {
		t.Errorf("unexpected data errors: %+v", got)
	}
}

func TestParseZpoolStatusScrubInProgress(t *testing.T) {
	text := `  pool: tank
 state: ONLINE
  scan: scrub in progress since Sun Dec 21 12:00:00 2025
	1.2T scanned at 1.0G/s, 12.3% done, 02:30:00 to go
config:

	NAME  STATE  READ WRITE CKSUM
	tank  ONLINE    0     0     0

errors: No known data errors
`
	pools, malformed := ParseZpoolStatus(text)
	if malformed != 0 || len(pools) != 1 {
		t.Fatalf("pools/malformed = %d/%d, want 1/0", len(pools), malformed)
	}
	got := pools[0]
	if got.ScanKind != "scrub" || !got.ScanInProgress || got.ScanCanceled {
		t.Errorf("unexpected scan flags: %+v", got)
	}
	if got.PercentDone != 12.3 {
		t.Errorf("PercentDone = %v, want 12.3 from the continuation line", got.PercentDone)
	}
	wantScan := time.Date(2025, 12, 21, 12, 0, 0, 0, time.UTC)
	if !got.LastScan.Equal(wantScan) {
		t.Errorf("LastScan = %v, want the since date %v", got.LastScan, wantScan)
	}
}

func TestParseZpoolStatusResilver(t *testing.T) {
	cases := []struct {
		name         string
		scan         string
		wantProgress bool
		wantPercent  float64
		wantRepaired int64
	}{
		{
			name: "in progress",
			scan: "  scan: resilver in progress since Sun Dec 21 12:00:00 2025\n" +
				"\t1.2T / 2.4T scanned, 1.2T issued, 50.0% done, 01:00:00 to go",
			wantProgress: true,
			wantPercent:  50,
		},
		{
			name:         "finished",
			scan:         "  scan: resilvered 1.2T in 00:30:00 with 0 errors on Sun Dec 21 01:23:45 2025",
			wantPercent:  -1,
			wantRepaired: 1319413953331, // int64(1.2 * 2^40), truncated by the upper-bound parse
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := "  pool: tank\n state: ONLINE\n" + tc.scan + "\nerrors: No known data errors\n"
			pools, malformed := ParseZpoolStatus(text)
			if malformed != 0 || len(pools) != 1 {
				t.Fatalf("pools/malformed = %d/%d, want 1/0", len(pools), malformed)
			}
			got := pools[0]
			if got.ScanKind != "resilver" || got.ScanInProgress != tc.wantProgress {
				t.Errorf("unexpected scan flags: %+v", got)
			}
			if got.PercentDone != tc.wantPercent {
				t.Errorf("PercentDone = %v, want %v", got.PercentDone, tc.wantPercent)
			}
			if got.RepairedBytes != tc.wantRepaired {
				t.Errorf("RepairedBytes = %d, want %d", got.RepairedBytes, tc.wantRepaired)
			}
			if got.LastScan.IsZero() {
				t.Error("LastScan is zero, want the parsed date")
			}
		})
	}
}

func TestParseZpoolStatusCanceledScrub(t *testing.T) {
	text := `  pool: tank
 state: ONLINE
  scan: scrub canceled on Sun Dec 21 12:00:00 2025
errors: No known data errors
`
	pools, malformed := ParseZpoolStatus(text)
	if malformed != 0 || len(pools) != 1 {
		t.Fatalf("pools/malformed = %d/%d, want 1/0", len(pools), malformed)
	}
	got := pools[0]
	if got.ScanKind != "scrub" || got.ScanInProgress || !got.ScanCanceled {
		t.Errorf("unexpected scan flags: %+v", got)
	}
	wantScan := time.Date(2025, 12, 21, 12, 0, 0, 0, time.UTC)
	if !got.LastScan.Equal(wantScan) {
		t.Errorf("LastScan = %v, want %v", got.LastScan, wantScan)
	}
	if summary := SummarizePoolStatus(pools, malformed); summary.NeverScrubbed == nil || len(summary.NeverScrubbed) != 1 {
		t.Errorf("canceled scrub must not count as finished: %+v", summary.NeverScrubbed)
	}
}

func TestParseZpoolStatusNoScan(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{
			name: "none requested",
			text: "  pool: tank\n state: ONLINE\n  scan: none requested\nerrors: No known data errors\n",
		},
		{
			name: "no scan line at all",
			text: "  pool: tank\n state: ONLINE\nerrors: No known data errors\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pools, malformed := ParseZpoolStatus(tc.text)
			if malformed != 0 || len(pools) != 1 {
				t.Fatalf("pools/malformed = %d/%d, want 1/0", len(pools), malformed)
			}
			got := pools[0]
			if got.ScanKind != "none" || got.ScanInProgress || got.ScanCanceled {
				t.Errorf("unexpected scan flags: %+v", got)
			}
			if got.PercentDone != -1 || !got.LastScan.IsZero() {
				t.Errorf("unexpected scan values: %+v", got)
			}
		})
	}
}

func TestParseZpoolStatusDegradedPool(t *testing.T) {
	text := `  pool: tank
 state: DEGRADED
config:

	NAME  STATE     READ WRITE CKSUM
	tank  DEGRADED     2     3     4
	  sda  FAULTED      1     0     0

errors: 2 data errors, use '-v' for a list
`
	pools, malformed := ParseZpoolStatus(text)
	if malformed != 0 || len(pools) != 1 {
		t.Fatalf("pools/malformed = %d/%d, want 1/0", len(pools), malformed)
	}
	got := pools[0]
	if got.State != "DEGRADED" {
		t.Errorf("State = %q, want DEGRADED", got.State)
	}
	if got.ReadErrors != 2 || got.WriteErrors != 3 || got.ChecksumErrors != 4 {
		t.Errorf("counters = %d/%d/%d, want 2/3/4", got.ReadErrors, got.WriteErrors, got.ChecksumErrors)
	}
	if !got.KnownDataErrors || got.DataErrors != 2 {
		t.Errorf("data errors = %+v, want known with count 2", got)
	}
	summary := SummarizePoolStatus(pools, malformed)
	if summary.WithErrors != 1 {
		t.Errorf("WithErrors = %d, want 1", summary.WithErrors)
	}
}

// multiPoolStatus is one `zpool status` text with two pools: the first is
// healthy, the second is degraded and scrubbing, and each config tree names
// its own disks.
const multiPoolStatus = `  pool: alpha
 state: ONLINE
  scan: scrub repaired 0B in 00:12:34 with 0 errors on Sun Dec 21 01:23:45 2025
config:

	NAME        STATE     READ WRITE CKSUM
	alpha       ONLINE       0     0     0
	  mirror-0  ONLINE       0     0     0
	    sda     ONLINE       0     0     0
	    sdb     ONLINE       0     0     0
	logs
	  nvme0n1p1 ONLINE       0     0     0
	spares
	  sdc       AVAIL

errors: No known data errors

  pool: bravo
 state: DEGRADED
status: One or more devices could not be used because the label is missing or
	invalid.  Sufficient replicas exist for the pool to continue
	functioning in a degraded state.
action: Replace the device using 'zpool replace'.
   see: https://openzfs.github.io/openzfs-docs/msg/ZFS-8000-4J
  scan: scrub in progress since Sun Dec 21 12:00:00 2025
	1.2T scanned at 1.0G/s, 12.3% done, 02:30:00 to go
config:

	NAME        STATE     READ WRITE CKSUM
	bravo       DEGRADED     2     3     4
	  mirror-0  DEGRADED     2     3     4
	    sdd     ONLINE       0     0     0

errors: 2 data errors, use '-v' for a list
`

func TestParseZpoolStatusMultiPoolGolden(t *testing.T) {
	pools, malformed := ParseZpoolStatus(multiPoolStatus)
	if malformed != 0 {
		t.Fatalf("malformed = %d, want 0", malformed)
	}
	if len(pools) != 2 {
		t.Fatalf("got %d pools, want exactly one record per pool (2)", len(pools))
	}

	alpha := pools[0]
	if alpha.Pool != "alpha" || alpha.State != "ONLINE" {
		t.Errorf("first pool = %+v, want alpha ONLINE", alpha)
	}
	wantScan := time.Date(2025, 12, 21, 1, 23, 45, 0, time.UTC)
	if !alpha.LastScan.Equal(wantScan) {
		t.Errorf("alpha LastScan = %v, want %v", alpha.LastScan, wantScan)
	}
	if alpha.ReadErrors != 0 || alpha.WriteErrors != 0 || alpha.ChecksumErrors != 0 {
		t.Errorf("alpha counters = %d/%d/%d, want 0/0/0 (bravo's config must not leak)",
			alpha.ReadErrors, alpha.WriteErrors, alpha.ChecksumErrors)
	}
	if alpha.KnownDataErrors || alpha.DataErrors != 0 {
		t.Errorf("alpha data errors = %+v, want clean", alpha)
	}

	bravo := pools[1]
	if bravo.Pool != "bravo" || bravo.State != "DEGRADED" {
		t.Errorf("second pool = %+v, want bravo DEGRADED", bravo)
	}
	if bravo.ReadErrors != 2 || bravo.WriteErrors != 3 || bravo.ChecksumErrors != 4 {
		t.Errorf("bravo counters = %d/%d/%d, want 2/3/4",
			bravo.ReadErrors, bravo.WriteErrors, bravo.ChecksumErrors)
	}
	if bravo.PercentDone != 12.3 || !bravo.ScanInProgress {
		t.Errorf("bravo scan = %+v, want in progress at 12.3%%", bravo)
	}
	if !bravo.KnownDataErrors || bravo.DataErrors != 2 {
		t.Errorf("bravo data errors = %+v, want known count 2", bravo)
	}

	summary := SummarizePoolStatus(pools, malformed)
	if summary.Pools != 2 || summary.Scrubbing != 1 || summary.Resilvering != 0 {
		t.Errorf("unexpected summary: %+v", summary)
	}
	wantByState := []PoolStateCount{{State: "DEGRADED", Count: 1}, {State: "ONLINE", Count: 1}}
	if !reflect.DeepEqual(summary.ByState, wantByState) {
		t.Errorf("ByState = %+v, want %+v", summary.ByState, wantByState)
	}
	if summary.WithErrors != 1 {
		t.Errorf("WithErrors = %d, want 1 (bravo)", summary.WithErrors)
	}
	if want := []string{"bravo"}; !reflect.DeepEqual(summary.NeverScrubbed, want) {
		t.Errorf("NeverScrubbed = %v, want %v", summary.NeverScrubbed, want)
	}
	if !summary.LastScan.Equal(time.Date(2025, 12, 21, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("LastScan = %v, want the newest scan start", summary.LastScan)
	}
}

func TestParseZpoolStatusMalformed(t *testing.T) {
	text := `  pool: good
 state: ONLINE
  scan: scrub repaired 0B in 00:01:00 with 0 errors on Sun Dec 21 01:23:45 2025
errors: No known data errors

  pool: baddate
 state: ONLINE
  scan: scrub repaired 0B in 00:01:00 with 0 errors on Sun Dec 99 99:99:99 2025
errors: No known data errors

  pool: shortdate
 state: ONLINE
  scan: scrub in progress since Sun Dec 21

  pool: truncated
  scan: scrub in progress since Sun Dec 21 12:00:00 2025

  pool:
 state: ONLINE
`
	pools, malformed := ParseZpoolStatus(text)
	if len(pools) != 3 {
		t.Fatalf("got %d pools, want 3 (good, baddate, shortdate)", len(pools))
	}
	if malformed != 4 {
		t.Errorf("malformed = %d, want 4 (bad date, short date, truncated block, empty pool name)", malformed)
	}
	if pools[0].Pool != "good" || pools[1].Pool != "baddate" || pools[2].Pool != "shortdate" {
		t.Errorf("unexpected surviving pools: %+v", pools)
	}
	if !pools[1].LastScan.IsZero() || !pools[2].LastScan.IsZero() {
		t.Errorf("unparsable dates must stay zero: %+v", pools)
	}
	if pools[1].ScanKind != "scrub" {
		t.Errorf("a bad date must not drop the pool: %+v", pools[1])
	}
}

func TestParseZpoolStatusErrorsLineEdges(t *testing.T) {
	cases := []struct {
		name    string
		errors  string
		cleaned bool
	}{
		{"unrecognized text", "errors: something odd", false},
		{"non-numeric data errors", "errors: many data errors, use '-v'", false},
		{"empty line", "errors:", false},
		{"clean with odd spacing", "errors:   No Known Data Errors  ", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := "  pool: tank\n state: ONLINE\n" + tc.errors + "\n"
			pools, malformed := ParseZpoolStatus(text)
			if len(pools) != 1 {
				t.Fatalf("got %d pools, want 1", len(pools))
			}
			if tc.cleaned {
				if malformed != 0 || pools[0].KnownDataErrors {
					t.Errorf("clean sentinel: malformed = %d, pool = %+v; want 0, clean", malformed, pools[0])
				}
				return
			}
			if malformed != 1 {
				t.Errorf("malformed = %d, want 1 for %q", malformed, tc.errors)
			}
			if !pools[0].KnownDataErrors || pools[0].DataErrors != 0 {
				t.Errorf("uncertain errors line = %+v, want flagged with 0 count", pools[0])
			}
		})
	}
}

func TestParseZpoolStatusScanLineEdges(t *testing.T) {
	text := `  pool: bare
 state: ONLINE
  scan: scrub
  pool: weirdpercent
 state: ONLINE
  scan: scrub in progress since Sun Dec 21 12:00:00 2025
	garbage% done
  pool: badscanerrors
 state: ONLINE
  scan: scrub in progress since Sun Dec 21 12:00:00 2025 with nope errors
  pool: withtail
 state: ONLINE
  scan: scrub in progress since Sun Dec 21 12:00:00 2025 with
  pool: withdisks
 state: ONLINE
  scan: scrub in progress since Sun Dec 21 12:00:00 2025 with 2 disks
  pool: unknown
 state: ONLINE
  scan: something unrecognized
`
	pools, malformed := ParseZpoolStatus(text)
	if malformed != 0 {
		t.Errorf("malformed = %d, want 0", malformed)
	}
	if len(pools) != 6 {
		t.Fatalf("got %d pools, want 6", len(pools))
	}
	for _, got := range pools {
		if got.PercentDone != -1 && got.Pool != "weirdpercent" {
			t.Errorf("%s PercentDone = %v, want -1", got.Pool, got.PercentDone)
		}
		if got.ScanErrors != 0 {
			t.Errorf("%s ScanErrors = %d, want 0", got.Pool, got.ScanErrors)
		}
	}
	if pools[0].ScanKind != "scrub" {
		t.Errorf("bare scrub ScanKind = %q, want scrub with no extra fields", pools[0].ScanKind)
	}
	if !pools[0].LastScan.IsZero() || pools[0].PercentDone != -1 {
		t.Errorf("bare scrub = %+v, want zero date and no percentage", pools[0])
	}
	if pools[5].ScanKind != "none" {
		t.Errorf("unknown scan ScanKind = %q, want none", pools[5].ScanKind)
	}
	if pools[1].PercentDone != -1 {
		t.Errorf("weirdpercent PercentDone = %v, want -1", pools[1].PercentDone)
	}
}

func TestParseZpoolStatusConfigRowEdges(t *testing.T) {
	text := `  pool: short
 state: ONLINE
config:

	NAME   STATE  READ WRITE CKSUM
	short  ONLINE

  pool: badcols
 state: ONLINE
config:

	badcols  ONLINE  -  -  -

  pool: orphan
 state: ONLINE
config:

	NAME      STATE  READ WRITE CKSUM
	mirror-0  ONLINE    0     0     0

  pool: valid
 state: ONLINE
config:

	valid  ONLINE  1  2  3

errors: No known data errors
`
	pools, malformed := ParseZpoolStatus(text)
	if malformed != 0 {
		t.Errorf("malformed = %d, want 0 (bad config rows are skipped, not malformed)", malformed)
	}
	if len(pools) != 4 {
		t.Fatalf("got %d pools, want 4", len(pools))
	}
	if pools[0].ReadErrors != 0 || pools[0].WriteErrors != 0 || pools[0].ChecksumErrors != 0 {
		t.Errorf("short pool row = %+v, want zero counters", pools[0])
	}
	if pools[1].ReadErrors != 0 || pools[1].WriteErrors != 0 || pools[1].ChecksumErrors != 0 {
		t.Errorf("non-integer pool row = %+v, want zero counters", pools[1])
	}
	if pools[2].ReadErrors != 0 || pools[2].WriteErrors != 0 || pools[2].ChecksumErrors != 0 {
		t.Errorf("orphan pool without its own row = %+v, want zero counters", pools[2])
	}
	if pools[3].ReadErrors != 1 || pools[3].WriteErrors != 2 || pools[3].ChecksumErrors != 3 {
		t.Errorf("valid pool row = %+v, want 1/2/3", pools[3])
	}
}

func TestParseZpoolBytes(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"", 0},
		{"0B", 0},
		{"512", 512},
		{"1K", 1 << 10},
		{"1M", 1 << 20},
		{"1G", 1 << 30},
		{"1T", 1 << 40},
		{"1P", 1 << 50},
		{"1E", 1 << 60},
		{"1.5K", 1536},
		{"nope", 0},
		{"B", 0},
	}
	for _, tc := range cases {
		if got := parseZpoolBytes(tc.in); got != tc.want {
			t.Errorf("parseZpoolBytes(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestSummarizePoolStatus(t *testing.T) {
	older := time.Date(2025, 12, 20, 1, 0, 0, 0, time.UTC)
	newer := older.Add(24 * time.Hour)
	pools := []PoolStatus{
		{Pool: "alpha", State: "ONLINE", ScanKind: "scrub", LastScan: older},
		{Pool: "bravo", State: "DEGRADED", ScanKind: "scrub", ScanInProgress: true},
		{Pool: "charlie", State: "FAULTED", ScanKind: "resilver", ScanInProgress: true, ScanErrors: 1},
		{Pool: "delta", State: "ONLINE", ScanKind: "none"},
		{Pool: "echo", State: "ONLINE", ScanKind: "scrub", ScanCanceled: true},
		{Pool: "foxtrot", State: "ONLINE", ScanKind: "resilver"},
		{Pool: "golf", State: "ONLINE", ScanKind: "scrub", LastScan: newer, DataErrors: 2, KnownDataErrors: true},
	}
	summary := SummarizePoolStatus(pools, 3)

	if summary.Pools != 7 || summary.Malformed != 3 {
		t.Errorf("Pools/Malformed = %d/%d, want 7/3", summary.Pools, summary.Malformed)
	}
	wantByState := []PoolStateCount{
		{State: "DEGRADED", Count: 1},
		{State: "FAULTED", Count: 1},
		{State: "ONLINE", Count: 5},
	}
	if !reflect.DeepEqual(summary.ByState, wantByState) {
		t.Errorf("ByState = %+v, want %+v", summary.ByState, wantByState)
	}
	if summary.Scrubbing != 1 || summary.Resilvering != 1 {
		t.Errorf("Scrubbing/Resilvering = %d/%d, want 1/1", summary.Scrubbing, summary.Resilvering)
	}
	if summary.WithErrors != 2 {
		t.Errorf("WithErrors = %d, want 2 (charlie and golf)", summary.WithErrors)
	}
	wantNever := []string{"bravo", "charlie", "delta", "echo", "foxtrot"}
	if !reflect.DeepEqual(summary.NeverScrubbed, wantNever) {
		t.Errorf("NeverScrubbed = %v, want %v", summary.NeverScrubbed, wantNever)
	}
	if !summary.LastScan.Equal(newer) {
		t.Errorf("LastScan = %v, want the newest %v", summary.LastScan, newer)
	}
}

func TestSummarizePoolStatusEmpty(t *testing.T) {
	summary := SummarizePoolStatus(nil, 2)
	if summary.Pools != 0 || summary.Malformed != 2 {
		t.Errorf("Pools/Malformed = %d/%d, want 0/2", summary.Pools, summary.Malformed)
	}
	if summary.ByState != nil || summary.NeverScrubbed != nil {
		t.Errorf("expected nil slices, got %+v", summary)
	}
	if !summary.LastScan.IsZero() {
		t.Errorf("LastScan = %v, want zero", summary.LastScan)
	}
}

func TestZFSPlugin_ReadPoolStatusPayload(t *testing.T) {
	raw := `  pool: tank
 state: ONLINE
  scan: scrub repaired 0B in 00:12:34 with 0 errors on Sun Dec 21 01:23:45 2025
config:

	NAME  STATE  READ WRITE CKSUM
	tank  ONLINE    0     0     0

errors: No known data errors`
	out := "{\"filesystems\": []}\n===ZFS===\ntank/data\n===ZPOOL===\n" + raw +
		"\n===ZPOOL_LIST===\ntank\t100G\n===SNAPSHOTS===\nNO_SNAPSHOTS"

	data, err := New().Read(context.Background(), poolStatusRunner{out: out}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	m := data.(map[string]any)

	if got := m["zpoolStatus"]; got != strings.TrimSpace(raw) {
		t.Errorf("raw zpoolStatus changed:\n got %q\nwant %q", got, strings.TrimSpace(raw))
	}

	pools, ok := m["poolStatus"].([]PoolStatus)
	if !ok {
		t.Fatalf("poolStatus has type %T, want []PoolStatus", m["poolStatus"])
	}
	if len(pools) != 1 || pools[0].Pool != "tank" || pools[0].ScanKind != "scrub" {
		t.Errorf("poolStatus = %+v, want one parsed tank scrub", pools)
	}

	summary, ok := m["poolStatusSummary"].(PoolStatusSummary)
	if !ok {
		t.Fatalf("poolStatusSummary has type %T, want PoolStatusSummary", m["poolStatusSummary"])
	}
	if summary.Pools != 1 || summary.Malformed != 0 {
		t.Errorf("unexpected summary: %+v", summary)
	}
	if want := []PoolStateCount{{State: "ONLINE", Count: 1}}; !reflect.DeepEqual(summary.ByState, want) {
		t.Errorf("ByState = %+v, want %+v", summary.ByState, want)
	}
}
