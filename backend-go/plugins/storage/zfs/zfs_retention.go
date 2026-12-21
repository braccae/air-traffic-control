package zfs

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Retention windows are capped so hostile stored settings can never make the
// planner walk an unbounded bucket space, and the advisory candidate list is
// capped so a read payload stays small.
const (
	maxRetentionWindow     = 1000
	maxRetentionCandidates = 200
)

// RetentionPolicy is a per-dataset generational policy. All zero keeps everything.
type RetentionPolicy struct {
	KeepLast    int // always keep the N newest snapshots of a dataset
	KeepDaily   int // keep the newest snapshot of each of the last N UTC days
	KeepWeekly  int // keep the newest snapshot of each of the last N ISO weeks
	KeepMonthly int // keep the newest snapshot of each of the last N calendar months
}

// DefaultRetentionPolicy is the datacenter default: the ten newest snapshots,
// then a week of dailies, a month of weeklies and half a year of monthlies.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{KeepLast: 10, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6}
}

// NormalizeRetentionPolicy clamps negative windows to zero and windows above
// maxRetentionWindow to that cap, so hostile stored values never panic the planner.
func NormalizeRetentionPolicy(p RetentionPolicy) RetentionPolicy {
	return RetentionPolicy{
		KeepLast:    clampRetentionWindow(p.KeepLast),
		KeepDaily:   clampRetentionWindow(p.KeepDaily),
		KeepWeekly:  clampRetentionWindow(p.KeepWeekly),
		KeepMonthly: clampRetentionWindow(p.KeepMonthly),
	}
}

func clampRetentionWindow(v int) int {
	if v < 0 {
		return 0
	}
	if v > maxRetentionWindow {
		return maxRetentionWindow
	}
	return v
}

// IsRetentionDisabled reports whether every normalized window is zero, in
// which case the planner keeps everything.
func IsRetentionDisabled(p RetentionPolicy) bool {
	n := NormalizeRetentionPolicy(p)
	return n.KeepLast == 0 && n.KeepDaily == 0 && n.KeepWeekly == 0 && n.KeepMonthly == 0
}

// RetentionCandidate is one snapshot the plan proposes to prune.
type RetentionCandidate struct {
	Dataset   string
	Name      string
	FullName  string
	CreatedAt time.Time
	UsedBytes int64
}

// DatasetRetention is one dataset's share of the plan.
type DatasetRetention struct {
	Dataset    string
	Total      int
	Keep       int
	Prune      int
	UsedBytes  int64
	PruneBytes int64
}

// RetentionPlan is a deterministic, advisory prune plan. It deletes nothing.
type RetentionPlan struct {
	Policy     RetentionPolicy
	Datasets   []DatasetRetention   // Dataset asc
	Candidates []RetentionCandidate // prune candidates, newest first, capped at 200
	Total      int
	Keep       int
	Prune      int
	PruneBytes int64  // sum of candidate UsedBytes: an UPPER BOUND, shared blocks are double counted
	PlanHash   string // 16 lowercase hex chars
}

// PlanRetention applies a generational policy to a snapshot inventory and
// returns an advisory prune plan. It never mutates or deletes anything.
//
// Snapshots are grouped per dataset and ordered newest first (CreatedAt desc,
// then FullName asc). Within each dataset the newest KeepLast rows are kept,
// then each enabled window keeps the newest row of every bucket it has not
// covered yet. A row is kept when ANY window keeps it; every other row becomes
// a prune candidate.
func PlanRetention(snaps []Snapshot, policy RetentionPolicy, now time.Time) RetentionPlan {
	policy = NormalizeRetentionPolicy(policy)
	plan := RetentionPlan{Policy: policy}

	groups := make(map[string][]Snapshot)
	for _, snap := range snaps {
		groups[snap.Dataset] = append(groups[snap.Dataset], snap)
	}
	datasets := make([]string, 0, len(groups))
	for dataset := range groups {
		datasets = append(datasets, dataset)
	}
	sort.Strings(datasets)

	var candidates []RetentionCandidate
	for _, dataset := range datasets {
		ordered := CapSnapshots(groups[dataset], 0) // CreatedAt desc, FullName asc
		keep := retentionKeepSet(ordered, policy, now)
		entry := DatasetRetention{Dataset: dataset, Total: len(ordered)}
		for i, snap := range ordered {
			entry.UsedBytes += snap.UsedBytes
			if keep[i] {
				entry.Keep++
				continue
			}
			entry.Prune++
			entry.PruneBytes += snap.UsedBytes
			candidates = append(candidates, RetentionCandidate{
				Dataset:   snap.Dataset,
				Name:      snap.Name,
				FullName:  snap.FullName,
				CreatedAt: snap.CreatedAt,
				UsedBytes: snap.UsedBytes,
			})
		}
		plan.Total += entry.Total
		plan.Keep += entry.Keep
		plan.Prune += entry.Prune
		plan.PruneBytes += entry.PruneBytes
		plan.Datasets = append(plan.Datasets, entry)
	}

	// Candidates are newest first across datasets, the same order the capped
	// snapshot list uses, so the advisory list is deterministic.
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].CreatedAt.After(candidates[j].CreatedAt)
		}
		return candidates[i].FullName < candidates[j].FullName
	})
	plan.PlanHash = retentionPlanHash(policy, candidates)
	plan.Candidates = CapRetentionCandidates(candidates, maxRetentionCandidates)
	return plan
}

// retentionKeepSet marks the snapshots ordered newest first that the policy
// keeps. A disabled policy keeps everything.
func retentionKeepSet(ordered []Snapshot, policy RetentionPolicy, now time.Time) []bool {
	keep := make([]bool, len(ordered))
	if IsRetentionDisabled(policy) {
		for i := range keep {
			keep[i] = true
		}
		return keep
	}

	if policy.KeepLast > 0 {
		last := policy.KeepLast
		if last > len(ordered) {
			last = len(ordered)
		}
		for i := 0; i < last; i++ {
			keep[i] = true
		}
	}

	nowDay := utcDay(now)
	nowWeek := isoWeekStart(now)
	nowMonth := monthIndex(now)
	seenDays := make(map[time.Time]bool)
	seenWeeks := make(map[time.Time]bool)
	seenMonths := make(map[int]bool)
	for i, snap := range ordered {
		// Buckets are consumed by the newest row even when KeepLast already
		// kept it, so each window really keeps the newest row of its bucket.
		if policy.KeepDaily > 0 {
			day := utcDay(snap.CreatedAt)
			if daysAgo := clampAgo(int(nowDay.Sub(day).Hours() / 24)); daysAgo < policy.KeepDaily && !seenDays[day] {
				seenDays[day] = true
				keep[i] = true
			}
		}
		if policy.KeepWeekly > 0 {
			week := isoWeekStart(snap.CreatedAt)
			if weeksAgo := clampAgo(int(nowWeek.Sub(week).Hours() / (7 * 24))); weeksAgo < policy.KeepWeekly && !seenWeeks[week] {
				seenWeeks[week] = true
				keep[i] = true
			}
		}
		if policy.KeepMonthly > 0 {
			month := monthIndex(snap.CreatedAt)
			if monthsAgo := clampAgo(nowMonth - month); monthsAgo < policy.KeepMonthly && !seenMonths[month] {
				seenMonths[month] = true
				keep[i] = true
			}
		}
	}
	return keep
}

// utcDay truncates t to midnight UTC, the day bucket key.
func utcDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// isoWeekStart returns the UTC Monday that starts t's ISO week, so week
// distances stay exact across a year boundary.
func isoWeekStart(t time.Time) time.Time {
	u := t.UTC()
	year, week := u.ISOWeek()
	jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC) // always in ISO week 1
	monday := jan4.AddDate(0, 0, -((int(jan4.Weekday()) + 6) % 7))
	return monday.AddDate(0, 0, (week-1)*7)
}

// monthIndex maps t to a monotonic calendar-month index, the month bucket key.
func monthIndex(t time.Time) int {
	u := t.UTC()
	return u.Year()*12 + int(u.Month()) - 1
}

// clampAgo treats a future timestamp as the current bucket, matching
// SummarizeSnapshots, which counts a future time as the newest age bucket.
func clampAgo(ago int) int {
	if ago < 0 {
		return 0
	}
	return ago
}

// CapRetentionCandidates returns at most limit candidates, preserving the
// newest-first order. A limit <= 0 means no cap.
func CapRetentionCandidates(candidates []RetentionCandidate, limit int) []RetentionCandidate {
	if len(candidates) == 0 {
		return nil
	}
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	capped := make([]RetentionCandidate, len(candidates))
	copy(capped, candidates)
	return capped
}

// retentionPlanHash is the first 16 hex chars of sha256 over the normalized
// policy and every candidate (not only the capped list), sorted by FullName.
// It is an advisory token for a future confirmation flow, not a security control.
func retentionPlanHash(policy RetentionPolicy, candidates []RetentionCandidate) string {
	var b strings.Builder
	for _, window := range []int{policy.KeepLast, policy.KeepDaily, policy.KeepWeekly, policy.KeepMonthly} {
		b.WriteString(strconv.Itoa(window))
		b.WriteByte('\n')
	}
	ordered := append([]RetentionCandidate(nil), candidates...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].FullName < ordered[j].FullName })
	for _, candidate := range ordered {
		b.WriteString(candidate.FullName)
		b.WriteByte(0)
		b.WriteString(strconv.FormatInt(candidate.UsedBytes, 10))
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])[:16]
}
