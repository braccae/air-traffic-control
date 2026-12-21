package zfs

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// poolStatusDateLayout is the timestamp format zpool prints in scan lines,
// for example "Sun Dec 21 01:23:45 2025".
const poolStatusDateLayout = "Mon Jan _2 15:04:05 2006"

// PoolStatus is one pool stanza of `zpool status` parsed into typed fields.
type PoolStatus struct {
	Pool            string    // pool name from the "pool:" line
	State           string    // "ONLINE", "DEGRADED", "FAULTED", "OFFLINE", "UNAVAIL", ...
	ScanKind        string    // "scrub", "resilver" or "none"
	ScanInProgress  bool      // scan line says "in progress"
	ScanCanceled    bool      // scan line says "canceled"
	PercentDone     float64   // 0..100; -1 when the text has no percentage
	LastScan        time.Time // zero when never scanned or the date is unparsable
	RepairedBytes   int64     // "repaired"/"resilvered" byte count, upper bound parse
	ScanErrors      int64     // "with N errors"
	ReadErrors      int64     // pool's own config row
	WriteErrors     int64     // pool's own config row
	ChecksumErrors  int64     // pool's own config row
	KnownDataErrors bool      // false when "errors: No known data errors"
	DataErrors      int64     // "errors: N data errors" (0 when the line is unparsable)
}

// PoolStateCount is one state word and how many pools reported it.
type PoolStateCount struct {
	State string
	Count int
}

// PoolStatusSummary aggregates every parsed pool.
type PoolStatusSummary struct {
	Pools         int
	ByState       []PoolStateCount // sorted by State
	Scrubbing     int
	Resilvering   int
	WithErrors    int       // union of scan/config/data errors > 0 or KnownDataErrors
	NeverScrubbed []string  // sorted pool names with no finished scrub
	LastScan      time.Time // newest LastScan, zero when none
	Malformed     int       // blocks/rows skipped by the parser
}

// ParseZpoolStatus parses the text of `zpool status` into one PoolStatus per
// pool block. A block starts at a "pool:" line and owns every following line
// until the next one, so config tables and status text never start a pool.
// The second result counts skipped blocks and unparsable rows; a pool block
// with an unparsable scan date is still returned.
func ParseZpoolStatus(text string) ([]PoolStatus, int) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || trimmed == "NO_ZPOOL" || strings.EqualFold(trimmed, "no pools available") {
		return nil, 0
	}

	var (
		pools       []PoolStatus
		current     *PoolStatus
		malformed   int
		inConfig    bool
		poolRowSeen bool
		lastLabel   string
		scanText    string
	)

	flush := func() {
		if current == nil {
			return
		}
		if current.State == "" {
			// A truncated block (no state line) is skipped, never returned
			// as a half-empty pool record.
			malformed++
			current = nil
			return
		}
		if scanText != "" {
			malformed += applyPoolScan(current, scanText)
		}
		if current.ScanKind == "" {
			current.ScanKind = "none"
		}
		pools = append(pools, *current)
		current = nil
	}

	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if name, ok := strings.CutPrefix(line, "pool:"); ok {
			flush()
			name = strings.TrimSpace(name)
			if name == "" {
				malformed++
				current = nil
			} else {
				current = &PoolStatus{Pool: name, PercentDone: -1}
			}
			inConfig = false
			poolRowSeen = false
			lastLabel = "pool"
			scanText = ""
			continue
		}
		if current == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "state:"):
			current.State = strings.TrimSpace(strings.TrimPrefix(line, "state:"))
			lastLabel = "state"
		case strings.HasPrefix(line, "scan:"):
			scanText = strings.TrimSpace(strings.TrimPrefix(line, "scan:"))
			lastLabel = "scan"
		case line == "config:":
			inConfig = true
			lastLabel = "config"
		case strings.HasPrefix(line, "errors:"):
			inConfig = false
			lastLabel = "errors"
			malformed += applyPoolErrors(current, strings.TrimSpace(strings.TrimPrefix(line, "errors:")))
		case isPoolStatusLabel(line):
			lastLabel = "other"
		case inConfig:
			applyPoolConfigRow(current, line, &poolRowSeen)
		case lastLabel == "scan":
			// Continuation line of the scan text, for example
			// "1.2T scanned at ..., 12.3% done, 02:30:00 to go".
			scanText += " " + line
		}
	}
	flush()
	return pools, malformed
}

// isPoolStatusLabel reports whether a trimmed line opens a zpool status label
// whose text (and continuations) must not be read as scan or config data.
func isPoolStatusLabel(line string) bool {
	for _, label := range []string{"status:", "action:", "see:", "remove:", "checkpoint:"} {
		if strings.HasPrefix(line, label) {
			return true
		}
	}
	return false
}

// applyPoolScan fills the scan fields of one pool from its scan text. It
// returns 1 when a scan date clause is present but unparsable, and 0 otherwise.
func applyPoolScan(pool *PoolStatus, text string) int {
	lower := strings.ToLower(text)
	switch {
	case strings.HasPrefix(lower, "none requested"):
		pool.ScanKind = "none"
		return 0
	case strings.HasPrefix(lower, "scrub"):
		pool.ScanKind = "scrub"
	case strings.HasPrefix(lower, "resilver"):
		pool.ScanKind = "resilver"
	default:
		return 0
	}
	pool.ScanInProgress = strings.Contains(lower, "in progress")
	pool.ScanCanceled = strings.Contains(lower, "canceled") || strings.Contains(lower, "cancelled")
	pool.RepairedBytes = parsePoolRepairedBytes(text)
	pool.ScanErrors = parsePoolScanErrors(text)
	pool.PercentDone = parsePoolPercentDone(text)
	lastScan, malformed := parsePoolScanDate(text)
	pool.LastScan = lastScan
	return malformed
}

// parsePoolScanDate reads the date after "since" (in-progress scan start) or
// "on" (finished or canceled scan). Only the five date tokens are consumed so
// an appended continuation line cannot break the parse. It returns 1 when a
// date clause exists but does not parse, and 0 when it parses or is absent.
func parsePoolScanDate(text string) (time.Time, int) {
	lower := strings.ToLower(text)
	idx := strings.Index(lower, " since ")
	if idx >= 0 {
		idx += len(" since ")
	} else if idx = strings.Index(lower, " on "); idx >= 0 {
		idx += len(" on ")
	} else {
		return time.Time{}, 0
	}
	fields := strings.Fields(text[idx:])
	if len(fields) < 5 {
		return time.Time{}, 1
	}
	parsed, err := time.Parse(poolStatusDateLayout, strings.Join(fields[:5], " "))
	if err != nil {
		return time.Time{}, 1
	}
	return parsed, 0
}

// parsePoolPercentDone extracts the "12.3% done" percentage, or -1 when the
// text carries none (finished scans and "none requested" have no percentage).
func parsePoolPercentDone(text string) float64 {
	idx := strings.Index(text, "% done")
	if idx < 0 {
		return -1
	}
	start := idx
	for start > 0 {
		c := text[start-1]
		if (c < '0' || c > '9') && c != '.' {
			break
		}
		start--
	}
	percent, err := strconv.ParseFloat(text[start:idx], 64)
	if err != nil {
		return -1
	}
	return percent
}

// parsePoolRepairedBytes reads the byte count after "repaired" or "resilvered".
func parsePoolRepairedBytes(text string) int64 {
	fields := strings.Fields(text)
	for i, field := range fields {
		lower := strings.ToLower(field)
		if (lower == "repaired" || lower == "resilvered") && i+1 < len(fields) {
			return parseZpoolBytes(fields[i+1])
		}
	}
	return 0
}

// zpoolByteUnits maps zpool's abbreviated byte suffixes onto binary powers.
var zpoolByteUnits = map[byte]float64{
	'B': 1,
	'K': 1 << 10,
	'M': 1 << 20,
	'G': 1 << 30,
	'T': 1 << 40,
	'P': 1 << 50,
	'E': 1 << 60,
}

// parseZpoolBytes parses zpool's abbreviated byte form ("0B", "1.2T").
// zpool prints binary powers, and the float multiply truncates, so the result
// is an approximate upper bound, never an exact accounting.
func parseZpoolBytes(s string) int64 {
	if s == "" {
		return 0
	}
	mult := float64(1)
	num := s
	if unit, ok := zpoolByteUnits[s[len(s)-1]]; ok {
		mult = unit
		num = s[:len(s)-1]
	}
	value, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0
	}
	return int64(value * mult)
}

// parsePoolScanErrors reads the N of "with N errors".
func parsePoolScanErrors(text string) int64 {
	fields := strings.Fields(text)
	for i, field := range fields {
		if !strings.EqualFold(field, "with") || i+2 >= len(fields) {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(fields[i+2]), "error") {
			continue
		}
		n, err := strconv.ParseInt(fields[i+1], 10, 64)
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

// applyPoolErrors fills the data error fields from the errors line. "No known
// data errors" is the clean sentinel (KnownDataErrors stays false); "N data
// errors" sets both fields. Any other text is uncertain, so it is flagged as
// KnownDataErrors with 0 parsed count and returned as malformed (1) rather
// than silently reported as clean. An empty line is treated the same way.
func applyPoolErrors(pool *PoolStatus, text string) int {
	if strings.EqualFold(text, "no known data errors") {
		pool.KnownDataErrors = false
		pool.DataErrors = 0
		return 0
	}
	fields := strings.Fields(text)
	if len(fields) > 0 && strings.Contains(strings.ToLower(text), "data errors") {
		if n, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
			pool.KnownDataErrors = true
			pool.DataErrors = n
			return 0
		}
	}
	pool.KnownDataErrors = true
	pool.DataErrors = 0
	return 1
}

// applyPoolConfigRow reads one config table row. Only the pool's own row (the
// first non-header row named like the pool) contributes READ/WRITE/CKSUM;
// group rows, the header and rows with non-integer columns are skipped and
// never counted as malformed.
func applyPoolConfigRow(pool *PoolStatus, line string, poolRowSeen *bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 || *poolRowSeen {
		return
	}
	if fields[0] == "NAME" && fields[1] == "STATE" {
		return
	}
	if fields[0] != pool.Pool {
		return
	}
	*poolRowSeen = true
	if len(fields) < 5 {
		return
	}
	read, readErr := strconv.ParseInt(fields[2], 10, 64)
	write, writeErr := strconv.ParseInt(fields[3], 10, 64)
	cksum, cksumErr := strconv.ParseInt(fields[4], 10, 64)
	if readErr != nil || writeErr != nil || cksumErr != nil {
		return
	}
	pool.ReadErrors = read
	pool.WriteErrors = write
	pool.ChecksumErrors = cksum
}

// SummarizePoolStatus aggregates parsed pools into state counts, active scan
// counts, an error union, the never-scrubbed names and the newest scan time.
// malformed is copied from the parser so the summary carries the full picture.
func SummarizePoolStatus(pools []PoolStatus, malformed int) PoolStatusSummary {
	summary := PoolStatusSummary{Malformed: malformed}
	if len(pools) == 0 {
		return summary
	}
	summary.Pools = len(pools)
	counts := make(map[string]int, len(pools))
	for _, pool := range pools {
		counts[pool.State]++
		if pool.ScanInProgress {
			switch pool.ScanKind {
			case "scrub":
				summary.Scrubbing++
			case "resilver":
				summary.Resilvering++
			}
		}
		// KnownDataErrors is true when the pool reports data errors or an
		// unrecognized errors line; the clean sentinel leaves it false.
		if pool.ScanErrors > 0 || pool.ReadErrors > 0 || pool.WriteErrors > 0 ||
			pool.ChecksumErrors > 0 || pool.DataErrors > 0 || pool.KnownDataErrors {
			summary.WithErrors++
		}
		if !poolHasFinishedScrub(pool) {
			summary.NeverScrubbed = append(summary.NeverScrubbed, pool.Pool)
		}
		if summary.LastScan.IsZero() || pool.LastScan.After(summary.LastScan) {
			summary.LastScan = pool.LastScan
		}
	}
	summary.ByState = make([]PoolStateCount, 0, len(counts))
	for state, count := range counts {
		summary.ByState = append(summary.ByState, PoolStateCount{State: state, Count: count})
	}
	sort.Slice(summary.ByState, func(i, j int) bool { return summary.ByState[i].State < summary.ByState[j].State })
	sort.Strings(summary.NeverScrubbed)
	return summary
}

// poolHasFinishedScrub reports whether the pool's last scan was a completed,
// non-canceled scrub.
func poolHasFinishedScrub(pool PoolStatus) bool {
	return pool.ScanKind == "scrub" && !pool.ScanInProgress && !pool.ScanCanceled
}
