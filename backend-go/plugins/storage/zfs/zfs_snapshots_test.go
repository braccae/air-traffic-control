package zfs_test

import (
	"fmt"
	"testing"
	"time"

	"air-traffic-control/backend/plugins/storage/zfs"
)

// summarySnap builds a Snapshot the way ParseSnapshots would.
func summarySnap(dataset, name string, used int64, created time.Time) zfs.Snapshot {
	return zfs.Snapshot{
		Dataset:   dataset,
		Name:      name,
		FullName:  dataset + "@" + name,
		UsedBytes: used,
		CreatedAt: created,
		Auto:      zfs.IsAutoSnapshot(name),
	}
}

func TestParseSnapshots(t *testing.T) {
	raw := "tank/data@auto-2026-12-21\t1024\t2048\t1700000000\n" +
		"tank/data@manual\t0\t100\t1700000100\n"
	snaps, malformed := zfs.ParseSnapshots(raw)
	if malformed != 0 {
		t.Fatalf("malformed = %d, want 0", malformed)
	}
	if len(snaps) != 2 {
		t.Fatalf("got %d snapshots, want 2", len(snaps))
	}
	first := snaps[0]
	if first.Dataset != "tank/data" || first.Name != "auto-2026-12-21" || first.FullName != "tank/data@auto-2026-12-21" {
		t.Errorf("unexpected first snapshot identity: %+v", first)
	}
	if first.UsedBytes != 1024 || first.ReferencedBytes != 2048 {
		t.Errorf("unexpected first snapshot sizes: %+v", first)
	}
	if !first.CreatedAt.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("CreatedAt = %v, want unix 1700000000", first.CreatedAt)
	}
	if !first.Auto {
		t.Error("expected auto-2026-12-21 to be auto")
	}
	if snaps[1].Auto {
		t.Error("expected manual snapshot not to be auto")
	}
}

func TestParseSnapshotsEmptyInputs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"whitespace", "  \n\t\n  "},
		{"no snapshots marker", "NO_SNAPSHOTS"},
		{"no snapshots marker padded", "  NO_SNAPSHOTS  \n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snaps, malformed := zfs.ParseSnapshots(tc.raw)
			if len(snaps) != 0 || malformed != 0 {
				t.Errorf("ParseSnapshots(%q) = %v, %d; want nil, 0", tc.raw, snaps, malformed)
			}
		})
	}
}

func TestParseSnapshotsMalformedRows(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"no at", "tank/data 1 2 1700000000"},
		{"two at", "tank/data@a@b 1 2 1700000000"},
		{"empty dataset", "@snap 1 2 1700000000"},
		{"empty snapshot", "tank/data@ 1 2 1700000000"},
		{"bad used", "tank/data@s - 2 1700000000"},
		{"bad refer", "tank/data@s 1 nope 1700000000"},
		{"bad creation", "tank/data@s 1 2 nope"},
		{"zero creation", "tank/data@s 1 2 0"},
		{"negative creation", "tank/data@s 1 2 -5"},
		{"short line", "tank/data@s 1 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snaps, malformed := zfs.ParseSnapshots(tc.line)
			if len(snaps) != 0 {
				t.Errorf("expected no snapshots, got %+v", snaps)
			}
			if malformed != 1 {
				t.Errorf("malformed = %d, want 1", malformed)
			}
		})
	}
}

func TestParseSnapshotsTolerantFormatting(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"crlf", "tank/data@s 1 2 1700000000\r\n"},
		{"extra column", "tank/data@s 1 2 1700000000 extra\n"},
		{"spaces", "tank/data@s    1   2   1700000000\n"},
		{"surrounding whitespace", "  \n  tank/data@s 1 2 1700000000  \n\n"},
		{"blank line between rows", "tank/data@s1 1 2 1700000000\n\n\ntank/data@s2 1 2 1700000001\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snaps, malformed := zfs.ParseSnapshots(tc.raw)
			if malformed != 0 {
				t.Errorf("malformed = %d, want 0", malformed)
			}
			if len(snaps) == 0 {
				t.Fatal("expected at least one snapshot")
			}
		})
	}
}

func TestParseSnapshotsKeepsValidRowsAmongMalformed(t *testing.T) {
	raw := "tank/data@good 10 20 1700000000\n" +
		"broken-row\n" +
		"tank/data@bad 1 2 nope\n" +
		"tank/other@good2 30 40 1700000100\n"
	snaps, malformed := zfs.ParseSnapshots(raw)
	if malformed != 2 {
		t.Errorf("malformed = %d, want 2", malformed)
	}
	if len(snaps) != 2 {
		t.Fatalf("got %d snapshots, want 2", len(snaps))
	}
	if snaps[0].FullName != "tank/data@good" || snaps[1].FullName != "tank/other@good2" {
		t.Errorf("unexpected surviving snapshots: %+v", snaps)
	}
}

func TestIsAutoSnapshot(t *testing.T) {
	auto := []string{
		"auto-2026-12-21",
		"autosnap_2026-12-21",
		"zfs-auto-snap_hourly",
		"sanoid_daily",
		"hourly-1",
		"daily-1",
		"weekly-1",
		"monthly-1",
		"prefix-zfs-auto-snap-suffix",
		"tank/data@auto-2026-12-21",
		"AUTO-2026-12-21",
		"Sanoid_Daily",
	}
	for _, name := range auto {
		if !zfs.IsAutoSnapshot(name) {
			t.Errorf("IsAutoSnapshot(%q) = false, want true", name)
		}
	}
	manual := []string{
		"",
		"manual-2026-12-21",
		"before-upgrade",
		"tank/data@manual",
	}
	for _, name := range manual {
		if zfs.IsAutoSnapshot(name) {
			t.Errorf("IsAutoSnapshot(%q) = true, want false", name)
		}
	}
}

func TestSummarizeSnapshotsEmpty(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	summary := zfs.SummarizeSnapshots(nil, now)
	if summary.Total != 0 || summary.TotalUsedBytes != 0 || summary.Datasets != 0 {
		t.Errorf("expected zero summary, got %+v", summary)
	}
	if !summary.Oldest.IsZero() || !summary.Newest.IsZero() {
		t.Errorf("expected zero oldest/newest, got %+v", summary)
	}
	if summary.TopDatasets != nil {
		t.Errorf("expected nil TopDatasets, got %+v", summary.TopDatasets)
	}
	for _, bucket := range []int{summary.Last24h, summary.Days7, summary.Days30, summary.Older, summary.Malformed} {
		if bucket != 0 {
			t.Errorf("expected zero buckets, got %+v", summary)
		}
	}
}

func TestSummarizeSnapshotsAgeBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		name    string
		created time.Time
	}{
		{"future", now.Add(2 * time.Hour)},
		{"24h-1s", now.Add(-(24*time.Hour - time.Second))},
		{"24h", now.Add(-24 * time.Hour)},
		{"7d-1s", now.Add(-(7*24*time.Hour - time.Second))},
		{"7d", now.Add(-7 * 24 * time.Hour)},
		{"30d-1s", now.Add(-(30*24*time.Hour - time.Second))},
		{"30d", now.Add(-30 * 24 * time.Hour)},
	}
	snaps := make([]zfs.Snapshot, 0, len(rows))
	for _, row := range rows {
		snaps = append(snaps, summarySnap("tank/data", row.name, 1, row.created))
	}
	summary := zfs.SummarizeSnapshots(snaps, now)
	if summary.Total != len(rows) {
		t.Errorf("Total = %d, want %d", summary.Total, len(rows))
	}
	if summary.Last24h != 2 {
		t.Errorf("Last24h = %d, want 2 (future and 24h-1s)", summary.Last24h)
	}
	if summary.Days7 != 2 {
		t.Errorf("Days7 = %d, want 2 (24h and 7d-1s)", summary.Days7)
	}
	if summary.Days30 != 2 {
		t.Errorf("Days30 = %d, want 2 (7d and 30d-1s)", summary.Days30)
	}
	if summary.Older != 1 {
		t.Errorf("Older = %d, want 1 (30d)", summary.Older)
	}
	if sum := summary.Last24h + summary.Days7 + summary.Days30 + summary.Older; sum != summary.Total {
		t.Errorf("buckets sum to %d, want Total %d", sum, summary.Total)
	}
}

func TestSummarizeSnapshotsTotals(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	oldest := now.Add(-40 * 24 * time.Hour)
	newest := now.Add(-time.Hour)
	snaps := []zfs.Snapshot{
		summarySnap("tank/data", "auto-a", 100, oldest),
		summarySnap("tank/data", "manual-b", 50, now.Add(-10*24*time.Hour)),
		summarySnap("tank/other", "auto-c", 25, newest),
	}
	summary := zfs.SummarizeSnapshots(snaps, now)
	if summary.Total != 3 {
		t.Errorf("Total = %d, want 3", summary.Total)
	}
	if summary.TotalUsedBytes != 175 {
		t.Errorf("TotalUsedBytes = %d, want 175", summary.TotalUsedBytes)
	}
	if summary.Datasets != 2 {
		t.Errorf("Datasets = %d, want 2", summary.Datasets)
	}
	if summary.AutoCount != 2 || summary.ManualCount != 1 {
		t.Errorf("auto/manual = %d/%d, want 2/1", summary.AutoCount, summary.ManualCount)
	}
	if !summary.Oldest.Equal(oldest) {
		t.Errorf("Oldest = %v, want %v", summary.Oldest, oldest)
	}
	if !summary.Newest.Equal(newest) {
		t.Errorf("Newest = %v, want %v", summary.Newest, newest)
	}
}

func TestSummarizeSnapshotsTopDatasets(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("sorted and capped at ten", func(t *testing.T) {
		var snaps []zfs.Snapshot
		for i := 1; i <= 11; i++ {
			snaps = append(snaps, summarySnap(fmt.Sprintf("ds%02d", i), "s", int64(i)*100, now))
		}
		summary := zfs.SummarizeSnapshots(snaps, now)
		if len(summary.TopDatasets) != 10 {
			t.Fatalf("TopDatasets length = %d, want 10", len(summary.TopDatasets))
		}
		if summary.TopDatasets[0].Dataset != "ds11" {
			t.Errorf("first dataset = %q, want ds11", summary.TopDatasets[0].Dataset)
		}
		if summary.TopDatasets[9].Dataset != "ds02" {
			t.Errorf("last dataset = %q, want ds02 (ds01 dropped)", summary.TopDatasets[9].Dataset)
		}
	})

	t.Run("used bytes tie broken by dataset name", func(t *testing.T) {
		snaps := []zfs.Snapshot{
			summarySnap("zeta", "s", 500, now),
			summarySnap("alpha", "s", 500, now),
			summarySnap("mid", "s", 700, now),
		}
		summary := zfs.SummarizeSnapshots(snaps, now)
		got := []string{summary.TopDatasets[0].Dataset, summary.TopDatasets[1].Dataset, summary.TopDatasets[2].Dataset}
		want := []string{"mid", "alpha", "zeta"}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("TopDatasets order = %v, want %v", got, want)
			}
		}
	})

	t.Run("groups per dataset", func(t *testing.T) {
		snaps := []zfs.Snapshot{
			summarySnap("tank/data", "a", 10, now),
			summarySnap("tank/data", "b", 20, now),
			summarySnap("tank/other", "c", 5, now),
		}
		summary := zfs.SummarizeSnapshots(snaps, now)
		if summary.TopDatasets[0].Dataset != "tank/data" {
			t.Fatalf("first dataset = %q, want tank/data", summary.TopDatasets[0].Dataset)
		}
		if summary.TopDatasets[0].Count != 2 || summary.TopDatasets[0].UsedBytes != 30 {
			t.Errorf("tank/data = %+v, want count 2 used 30", summary.TopDatasets[0])
		}
	})
}

func TestCapSnapshots(t *testing.T) {
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := make([]zfs.Snapshot, 201)
	for i := range snaps {
		snaps[i] = summarySnap("tank/data", fmt.Sprintf("s%03d", i), 1, base.Add(time.Duration(i)*time.Minute))
	}

	if got := zfs.CapSnapshots(nil, 10); len(got) != 0 {
		t.Errorf("expected empty cap for empty input, got %d", len(got))
	}

	for _, limit := range []int{0, -5} {
		got := zfs.CapSnapshots(snaps, limit)
		if len(got) != len(snaps) {
			t.Fatalf("limit %d: got %d snapshots, want %d", limit, len(got), len(snaps))
		}
		if got[0].Name != "s200" || got[len(got)-1].Name != "s000" {
			t.Errorf("limit %d: unexpected order %q..%q", limit, got[0].Name, got[len(got)-1].Name)
		}
	}

	if got := zfs.CapSnapshots(snaps[:200], 200); len(got) != 200 {
		t.Errorf("exactly 200: got %d, want 200", len(got))
	}
	capped := zfs.CapSnapshots(snaps, 200)
	if len(capped) != 200 {
		t.Fatalf("201 capped: got %d, want 200", len(capped))
	}
	if capped[0].Name != "s200" || capped[len(capped)-1].Name != "s001" {
		t.Errorf("201 capped: unexpected range %q..%q", capped[0].Name, capped[len(capped)-1].Name)
	}

	shuffled := make([]zfs.Snapshot, len(snaps))
	for i := range snaps {
		shuffled[i] = snaps[len(snaps)-1-i]
	}
	a := zfs.CapSnapshots(snaps, 0)
	b := zfs.CapSnapshots(shuffled, 0)
	for i := range a {
		if a[i].FullName != b[i].FullName {
			t.Fatalf("order differs at %d: %q vs %q", i, a[i].FullName, b[i].FullName)
		}
	}

	tied := []zfs.Snapshot{
		summarySnap("tank/data", "b", 1, base),
		summarySnap("tank/data", "a", 1, base),
	}
	got := zfs.CapSnapshots(tied, 0)
	if got[0].Name != "a" || got[1].Name != "b" {
		t.Errorf("tie order = %q, %q; want a, b", got[0].Name, got[1].Name)
	}
}
