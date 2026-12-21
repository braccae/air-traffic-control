package zfs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
)

// retentionHash restates the documented canonical hash input independently of
// the implementation so the format is pinned by the test.
func retentionHash(canonical string) string {
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])[:16]
}

// retentionInventory builds count snapshots of one dataset, newest first, one
// every two days, with used bytes i+1 for the i-th newest row.
func retentionInventory(count int, now time.Time) []zfs.Snapshot {
	snaps := make([]zfs.Snapshot, count)
	for i := range snaps {
		snaps[i] = summarySnap("tank/data", fmt.Sprintf("s%03d", i), int64(i+1), now.Add(-time.Duration(i)*48*time.Hour))
	}
	return snaps
}

func TestDefaultRetentionPolicy(t *testing.T) {
	want := zfs.RetentionPolicy{KeepLast: 10, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6}
	if got := zfs.DefaultRetentionPolicy(); got != want {
		t.Fatalf("DefaultRetentionPolicy() = %+v, want %+v", got, want)
	}
}

func TestNormalizeRetentionPolicy(t *testing.T) {
	cases := []struct {
		name string
		in   zfs.RetentionPolicy
		want zfs.RetentionPolicy
	}{
		{"zero", zfs.RetentionPolicy{}, zfs.RetentionPolicy{}},
		{
			"in range",
			zfs.RetentionPolicy{KeepLast: 1, KeepDaily: 2, KeepWeekly: 3, KeepMonthly: 4},
			zfs.RetentionPolicy{KeepLast: 1, KeepDaily: 2, KeepWeekly: 3, KeepMonthly: 4},
		},
		{"negative", zfs.RetentionPolicy{KeepLast: -1, KeepDaily: -2, KeepWeekly: -3, KeepMonthly: -4}, zfs.RetentionPolicy{}},
		{
			"above cap",
			zfs.RetentionPolicy{KeepLast: 1001, KeepDaily: 2000, KeepWeekly: 5000, KeepMonthly: 999999},
			zfs.RetentionPolicy{KeepLast: 1000, KeepDaily: 1000, KeepWeekly: 1000, KeepMonthly: 1000},
		},
		{
			"mixed",
			zfs.RetentionPolicy{KeepLast: -5, KeepDaily: 5, KeepWeekly: 1001, KeepMonthly: 0},
			zfs.RetentionPolicy{KeepLast: 0, KeepDaily: 5, KeepWeekly: 1000, KeepMonthly: 0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := zfs.NormalizeRetentionPolicy(tc.in); got != tc.want {
				t.Errorf("NormalizeRetentionPolicy(%+v) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsRetentionDisabled(t *testing.T) {
	if !zfs.IsRetentionDisabled(zfs.RetentionPolicy{}) {
		t.Error("zero policy must be disabled")
	}
	if !zfs.IsRetentionDisabled(zfs.RetentionPolicy{KeepLast: -1, KeepMonthly: -2}) {
		t.Error("negative-only policy must be disabled after normalization")
	}
	if zfs.IsRetentionDisabled(zfs.DefaultRetentionPolicy()) {
		t.Error("default policy must be enabled")
	}
	for _, p := range []zfs.RetentionPolicy{
		{KeepLast: 1},
		{KeepDaily: 1},
		{KeepWeekly: 1},
		{KeepMonthly: 1},
	} {
		if zfs.IsRetentionDisabled(p) {
			t.Errorf("policy %+v must be enabled", p)
		}
	}
}

func TestPlanRetentionEmpty(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	plan := zfs.PlanRetention(nil, zfs.DefaultRetentionPolicy(), now)

	if plan.Total != 0 || plan.Keep != 0 || plan.Prune != 0 || plan.PruneBytes != 0 {
		t.Errorf("expected zero plan, got %+v", plan)
	}
	if plan.Datasets != nil || plan.Candidates != nil {
		t.Errorf("expected nil datasets and candidates, got %+v", plan)
	}
	if plan.Policy != zfs.DefaultRetentionPolicy() {
		t.Errorf("Policy = %+v, want the normalized input", plan.Policy)
	}
	if want := retentionHash("10\n7\n4\n6\n"); plan.PlanHash != want {
		t.Errorf("PlanHash = %q, want the policy-only hash %q", plan.PlanHash, want)
	}
}

func TestPlanRetentionDisabledKeepsEverything(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := []zfs.Snapshot{
		summarySnap("tank/a", "a1", 10, now.Add(-time.Hour)),
		summarySnap("tank/a", "a2", 20, now.Add(-48*time.Hour)),
		summarySnap("tank/b", "b1", 30, now.Add(-100*24*time.Hour)),
	}
	for _, policy := range []zfs.RetentionPolicy{
		{},
		{KeepLast: -1, KeepDaily: -1, KeepWeekly: -1, KeepMonthly: -1},
	} {
		plan := zfs.PlanRetention(snaps, policy, now)
		if plan.Keep != len(snaps) || plan.Prune != 0 || plan.PruneBytes != 0 || len(plan.Candidates) != 0 {
			t.Errorf("policy %+v: expected everything kept, got %+v", policy, plan)
		}
		for _, ds := range plan.Datasets {
			if ds.Keep != ds.Total || ds.Prune != 0 {
				t.Errorf("policy %+v: dataset %+v not fully kept", policy, ds)
			}
		}
	}
}

func TestPlanRetentionKeepLast(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := []zfs.Snapshot{
		summarySnap("tank/data", "s1", 10, now.Add(-3*time.Hour)),
		summarySnap("tank/data", "s2", 20, now.Add(-2*time.Hour)),
		summarySnap("tank/data", "s3", 30, now.Add(-time.Hour)),
	}

	plan := zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 3}, now)
	if plan.Prune != 0 || len(plan.Candidates) != 0 || plan.Datasets[0].Keep != 3 {
		t.Errorf("KeepLast equal to count must keep all, got %+v", plan)
	}

	plan = zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 5}, now)
	if plan.Prune != 0 {
		t.Errorf("KeepLast above count must keep all, got %+v", plan)
	}

	plan = zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 1}, now)
	if plan.Keep != 1 || plan.Prune != 2 || plan.PruneBytes != 30 {
		t.Fatalf("KeepLast 1: unexpected counts %+v", plan)
	}
	if plan.Datasets[0].UsedBytes != 60 || plan.Datasets[0].PruneBytes != 30 {
		t.Errorf("dataset bytes = %+v, want used 60 prune 30", plan.Datasets[0])
	}
	if len(plan.Candidates) != 2 || plan.Candidates[0].Name != "s2" || plan.Candidates[1].Name != "s1" {
		t.Errorf("candidates = %+v, want s2 then s1 (newest first)", plan.Candidates)
	}
}

func TestPlanRetentionWindowBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		policy    zfs.RetentionPolicy
		created   time.Time
		wantPrune int
	}{
		{"daily exactly 7 days old is pruned", zfs.RetentionPolicy{KeepDaily: 7}, now.AddDate(0, 0, -7), 1},
		{"daily 7 days old is kept with 8", zfs.RetentionPolicy{KeepDaily: 8}, now.AddDate(0, 0, -7), 0},
		{"weekly previous week is pruned", zfs.RetentionPolicy{KeepWeekly: 1}, now.AddDate(0, 0, -7), 1},
		{"weekly previous week is kept with 2", zfs.RetentionPolicy{KeepWeekly: 2}, now.AddDate(0, 0, -7), 0},
		{"monthly 12 months old is pruned", zfs.RetentionPolicy{KeepMonthly: 12}, now.AddDate(0, -12, 0), 1},
		{"monthly 12 months old is kept with 13", zfs.RetentionPolicy{KeepMonthly: 13}, now.AddDate(0, -12, 0), 0},
		{"future is the current bucket", zfs.RetentionPolicy{KeepDaily: 1}, now.Add(48 * time.Hour), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := zfs.PlanRetention([]zfs.Snapshot{summarySnap("tank/data", "s", 10, tc.created)}, tc.policy, now)
			if plan.Prune != tc.wantPrune {
				t.Errorf("Prune = %d, want %d (plan %+v)", plan.Prune, tc.wantPrune, plan)
			}
		})
	}
}

func TestPlanRetentionNewestPerBucket(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := []zfs.Snapshot{
		summarySnap("tank/data", "old", 5, time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)),
		summarySnap("tank/data", "new", 7, time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)),
	}

	plan := zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepDaily: 1}, now)
	if plan.Keep != 1 || plan.Prune != 1 || len(plan.Candidates) != 1 || plan.Candidates[0].Name != "old" {
		t.Errorf("same day must keep only the newest, got %+v", plan)
	}

	// KeepLast already kept the newest row of the day; the daily window must
	// not keep a second row from the same day.
	plan = zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 1, KeepDaily: 1}, now)
	if plan.Keep != 1 || plan.Prune != 1 {
		t.Errorf("KeepLast + daily must not double-keep the day, got %+v", plan)
	}
}

func TestPlanRetentionTieBreaksByFullName(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	same := now.Add(-time.Hour)
	snaps := []zfs.Snapshot{
		summarySnap("tank/data", "c", 3, same),
		summarySnap("tank/data", "a", 1, same),
		summarySnap("tank/data", "b", 2, same),
	}

	plan := zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 1}, now)
	if plan.Keep != 1 || plan.Prune != 2 {
		t.Fatalf("unexpected counts %+v", plan)
	}
	if len(plan.Candidates) != 2 || plan.Candidates[0].Name != "b" || plan.Candidates[1].Name != "c" {
		t.Errorf("candidates = %+v, want b then c (FullName asc on a tie)", plan.Candidates)
	}
}

func TestPlanRetentionPerDataset(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := []zfs.Snapshot{
		summarySnap("tank/b", "b2", 20, now.Add(-time.Hour)),
		summarySnap("tank/a", "a1", 5, now.Add(-2*time.Hour)),
		summarySnap("tank/b", "b1", 10, now.Add(-3*time.Hour)),
		summarySnap("tank/a", "a2", 7, now.Add(-4*time.Hour)),
	}

	plan := zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 1}, now)
	if len(plan.Datasets) != 2 {
		t.Fatalf("Datasets = %+v, want 2 entries", plan.Datasets)
	}
	if plan.Datasets[0].Dataset != "tank/a" || plan.Datasets[1].Dataset != "tank/b" {
		t.Errorf("datasets not sorted asc: %+v", plan.Datasets)
	}
	wantA := zfs.DatasetRetention{Dataset: "tank/a", Total: 2, Keep: 1, Prune: 1, UsedBytes: 12, PruneBytes: 7}
	if plan.Datasets[0] != wantA {
		t.Errorf("tank/a = %+v, want %+v", plan.Datasets[0], wantA)
	}
	if plan.Total != 4 || plan.Keep != 2 || plan.Prune != 2 || plan.PruneBytes != 17 {
		t.Errorf("totals = %+v, want 4/2/2 bytes 17", plan)
	}
}

func TestPlanRetentionCapsCandidates(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := retentionInventory(250, now)

	plan := zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 1}, now)
	if plan.Keep != 1 || plan.Prune != 249 {
		t.Fatalf("counts = keep %d prune %d, want 1/249", plan.Keep, plan.Prune)
	}
	if len(plan.Candidates) != 200 {
		t.Fatalf("Candidates = %d, want the 200 cap", len(plan.Candidates))
	}
	if plan.Candidates[0].Name != "s001" || plan.Candidates[199].Name != "s200" {
		t.Errorf("capped range = %q..%q, want s001..s200", plan.Candidates[0].Name, plan.Candidates[199].Name)
	}
	var wantBytes int64
	for i := 1; i < len(snaps); i++ {
		wantBytes += int64(i + 1)
	}
	if plan.PruneBytes != wantBytes {
		t.Errorf("PruneBytes = %d, want %d (sum of all candidates, not only the capped list)", plan.PruneBytes, wantBytes)
	}
}

func TestPlanRetentionPlanHash(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snaps := []zfs.Snapshot{
		summarySnap("tank/data", "a", 10, now.Add(-time.Hour)),
		summarySnap("tank/data", "b", 20, now.Add(-48*time.Hour)),
		summarySnap("tank/data", "c", 30, now.Add(-96*time.Hour)),
	}
	policy := zfs.RetentionPolicy{KeepLast: 1}

	first := zfs.PlanRetention(snaps, policy, now)
	if second := zfs.PlanRetention(snaps, policy, now); first.PlanHash != second.PlanHash {
		t.Errorf("same input gave different hashes: %q vs %q", first.PlanHash, second.PlanHash)
	}
	shuffled := []zfs.Snapshot{snaps[2], snaps[0], snaps[1]}
	if got := zfs.PlanRetention(shuffled, policy, now).PlanHash; got != first.PlanHash {
		t.Errorf("input order changed the hash: %q vs %q", got, first.PlanHash)
	}

	changed := append([]zfs.Snapshot(nil), snaps...)
	changed[1].UsedBytes++
	if got := zfs.PlanRetention(changed, policy, now).PlanHash; got == first.PlanHash {
		t.Error("changing one candidate UsedBytes must change the hash")
	}
	if got := zfs.PlanRetention(snaps, zfs.RetentionPolicy{KeepLast: 2}, now).PlanHash; got == first.PlanHash {
		t.Error("changing the policy must change the hash")
	}

	// The hash must cover every candidate, including rows beyond the 200 cap.
	many := retentionInventory(250, now)
	base := zfs.PlanRetention(many, policy, now)
	oldest := append([]zfs.Snapshot(nil), many...)
	oldest[len(oldest)-1].UsedBytes++
	if got := zfs.PlanRetention(oldest, policy, now).PlanHash; got == base.PlanHash {
		t.Error("a candidate beyond the cap must still change the hash")
	}
}

func TestCapRetentionCandidates(t *testing.T) {
	if got := zfs.CapRetentionCandidates(nil, 10); got != nil {
		t.Errorf("empty input = %+v, want nil", got)
	}
	if got := zfs.CapRetentionCandidates([]zfs.RetentionCandidate{}, 10); got != nil {
		t.Errorf("empty slice = %+v, want nil", got)
	}

	base := []zfs.RetentionCandidate{
		{Dataset: "d", Name: "a", FullName: "d@a"},
		{Dataset: "d", Name: "b", FullName: "d@b"},
		{Dataset: "d", Name: "c", FullName: "d@c"},
	}
	capped := zfs.CapRetentionCandidates(base, 2)
	if len(capped) != 2 || capped[0].FullName != "d@a" || capped[1].FullName != "d@b" {
		t.Errorf("capped = %+v, want d@a, d@b", capped)
	}
	capped[0].FullName = "mutated"
	if base[0].FullName != "d@a" {
		t.Error("CapRetentionCandidates must return a copy")
	}

	for _, limit := range []int{0, -1, 5} {
		if got := zfs.CapRetentionCandidates(base, limit); len(got) != len(base) {
			t.Errorf("limit %d: got %d candidates, want %d", limit, len(got), len(base))
		}
	}
}

func TestRetentionPolicyFromSettings(t *testing.T) {
	previous := plugin.GlobalSettingsStore()
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(previous) })
	plugin.SetGlobalSettingsStore(nil)

	if got := zfs.RetentionPolicyFromSettings(); got != zfs.DefaultRetentionPolicy() {
		t.Fatalf("defaults = %+v, want %+v", got, zfs.DefaultRetentionPolicy())
	}

	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("open settings store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	plugin.SetGlobalSettingsStore(store)

	if err := store.Save(zfs.SettingsPageID, map[string]any{
		zfs.FieldSnapshotKeepLast:    "not-a-number",
		zfs.FieldSnapshotKeepDaily:   -2,
		zfs.FieldSnapshotKeepWeekly:  1001,
		zfs.FieldSnapshotKeepMonthly: 0,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	want := zfs.RetentionPolicy{KeepLast: 10, KeepDaily: 0, KeepWeekly: 1000, KeepMonthly: 0}
	if got := zfs.RetentionPolicyFromSettings(); got != want {
		t.Errorf("RetentionPolicyFromSettings() = %+v, want %+v", got, want)
	}
}
