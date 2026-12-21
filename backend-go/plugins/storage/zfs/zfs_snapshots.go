package zfs

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Snapshot is one row of `zfs list -H -p -t snapshot`.
type Snapshot struct {
	Dataset         string    // "tank/data"
	Name            string    // "auto-2026-12-21"
	FullName        string    // "tank/data@auto-2026-12-21"
	UsedBytes       int64     // space charged to this snapshot
	ReferencedBytes int64     // space referenced
	CreatedAt       time.Time // creation property, unix seconds
	Auto            bool      // naming-convention heuristic
}

// DatasetSnapshots is one dataset's share of the inventory.
type DatasetSnapshots struct {
	Dataset   string
	Count     int
	UsedBytes int64
}

// SnapshotSummary describes every parsed snapshot, not only the capped list.
type SnapshotSummary struct {
	Total          int
	TotalUsedBytes int64 // sum of per-snapshot used: an UPPER BOUND, shared blocks are double counted, never call it reclaimable
	Datasets       int
	AutoCount      int
	ManualCount    int
	Oldest         time.Time // zero when Total == 0
	Newest         time.Time
	Last24h        int                // age < 24h; a future CreatedAt counts here
	Days7          int                // 24h <= age < 7d
	Days30         int                // 7d <= age < 30d
	Older          int                // age >= 30d
	Malformed      int                // rows ParseSnapshots skipped; the caller copies its count here
	TopDatasets    []DatasetSnapshots // up to 10, UsedBytes desc then Dataset asc
}

// autoSnapshotPrefixes are the naming conventions IsAutoSnapshot treats as
// automatic.
var autoSnapshotPrefixes = []string{
	"auto-", "autosnap", "zfs-auto-snap", "sanoid_",
	"hourly-", "daily-", "weekly-", "monthly-",
}

// ParseSnapshots parses the output of
// `zfs list -H -p -t snapshot -o name,used,refer,creation`.
//
// It tolerates any run of spaces or tabs between columns, extra columns, CRLF
// line endings and surrounding whitespace. A row is malformed when it has
// fewer than four columns, when the name is not `dataset@snapshot` with both
// parts non-empty and exactly one `@`, when used/refer are not integers, or
// when creation is not a positive integer. Malformed rows are skipped and
// counted, never returned as zero records.
func ParseSnapshots(raw string) (snaps []Snapshot, malformed int) {
	text := strings.TrimSpace(raw)
	if text == "" || text == "NO_SNAPSHOTS" {
		return nil, 0
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			malformed++
			continue
		}
		fullName := fields[0]
		at := strings.IndexByte(fullName, '@')
		if at <= 0 || at == len(fullName)-1 || strings.Count(fullName, "@") != 1 {
			malformed++
			continue
		}
		used, usedErr := strconv.ParseInt(fields[1], 10, 64)
		refer, referErr := strconv.ParseInt(fields[2], 10, 64)
		created, createdErr := strconv.ParseInt(fields[3], 10, 64)
		if usedErr != nil || referErr != nil || createdErr != nil || created <= 0 {
			malformed++
			continue
		}
		snaps = append(snaps, Snapshot{
			Dataset:         fullName[:at],
			Name:            fullName[at+1:],
			FullName:        fullName,
			UsedBytes:       used,
			ReferencedBytes: refer,
			CreatedAt:       time.Unix(created, 0).UTC(),
			Auto:            IsAutoSnapshot(fullName[at+1:]),
		})
	}
	return snaps, malformed
}

// IsAutoSnapshot reports whether a snapshot name follows a well-known automatic
// naming convention. It is a heuristic, not a ZFS property: the snapshot part
// (after `@`) is lowercased and matched against autoSnapshotPrefixes, and any
// name containing `zfs-auto-snap` is automatic.
func IsAutoSnapshot(name string) bool {
	snap := name
	if at := strings.IndexByte(name, '@'); at >= 0 {
		snap = name[at+1:]
	}
	lower := strings.ToLower(snap)
	if strings.Contains(lower, "zfs-auto-snap") {
		return true
	}
	for _, prefix := range autoSnapshotPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// SummarizeSnapshots aggregates every snapshot, using now as the anchor for
// the mutually exclusive age buckets (a future CreatedAt counts as Last24h).
func SummarizeSnapshots(snaps []Snapshot, now time.Time) SnapshotSummary {
	var summary SnapshotSummary
	if len(snaps) == 0 {
		return summary
	}
	perDataset := make(map[string]*DatasetSnapshots, len(snaps))
	for _, snap := range snaps {
		summary.Total++
		summary.TotalUsedBytes += snap.UsedBytes
		if snap.Auto {
			summary.AutoCount++
		} else {
			summary.ManualCount++
		}
		if summary.Oldest.IsZero() || snap.CreatedAt.Before(summary.Oldest) {
			summary.Oldest = snap.CreatedAt
		}
		if summary.Newest.IsZero() || snap.CreatedAt.After(summary.Newest) {
			summary.Newest = snap.CreatedAt
		}
		switch age := now.Sub(snap.CreatedAt); {
		case age < 24*time.Hour:
			summary.Last24h++
		case age < 7*24*time.Hour:
			summary.Days7++
		case age < 30*24*time.Hour:
			summary.Days30++
		default:
			summary.Older++
		}
		entry := perDataset[snap.Dataset]
		if entry == nil {
			entry = &DatasetSnapshots{Dataset: snap.Dataset}
			perDataset[snap.Dataset] = entry
		}
		entry.Count++
		entry.UsedBytes += snap.UsedBytes
	}
	summary.Datasets = len(perDataset)
	top := make([]DatasetSnapshots, 0, len(perDataset))
	for _, entry := range perDataset {
		top = append(top, *entry)
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].UsedBytes != top[j].UsedBytes {
			return top[i].UsedBytes > top[j].UsedBytes
		}
		return top[i].Dataset < top[j].Dataset
	})
	if len(top) > 10 {
		top = top[:10]
	}
	summary.TopDatasets = top
	return summary
}

// CapSnapshots returns snapshots sorted newest first (CreatedAt desc, then
// FullName asc) and truncated to limit. A limit <= 0 means no cap.
func CapSnapshots(snaps []Snapshot, limit int) []Snapshot {
	if len(snaps) == 0 {
		return nil
	}
	ordered := append([]Snapshot(nil), snaps...)
	sort.Slice(ordered, func(i, j int) bool {
		if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].CreatedAt.After(ordered[j].CreatedAt)
		}
		return ordered[i].FullName < ordered[j].FullName
	})
	if limit > 0 && len(ordered) > limit {
		ordered = ordered[:limit]
	}
	return ordered
}
