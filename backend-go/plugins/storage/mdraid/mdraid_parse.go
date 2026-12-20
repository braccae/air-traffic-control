package mdraid

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxArrays and maxMembers bound the payload for hosts with many arrays.
	maxArrays  = 16
	maxMembers = 64
)

var (
	// deviceNamePattern is the allowlist for member device names. Device names
	// are never interpolated into a command, but rejecting shell
	// metacharacters keeps the payload trustworthy.
	deviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// levelPattern matches the array-level tokens of an mdstat header.
	levelPattern = regexp.MustCompile(`^(raid[0-9]+|linear|multipath)$`)
	// deviceTokenPattern splits "sdb1[1](F)" into name, slot and flag suffix.
	deviceTokenPattern = regexp.MustCompile(`^(.+)\[([0-9]+)\]((?:\([FSR]\))*)$`)
	// pairPattern matches the "[n/m]" raid/working device pair.
	pairPattern = regexp.MustCompile(`\[([0-9]+)/([0-9]+)\]`)
	// mapPattern matches the "[UU_]" per-slot up/down map.
	mapPattern = regexp.MustCompile(`\[([U_]+)\]`)
	// progressPattern matches a resync/recovery/reshape/check/repair line.
	progressPattern = regexp.MustCompile(`\b(resync|recovery|reshape|check|repair)\s*=\s*([0-9.]+)?%?`)
	finishPattern   = regexp.MustCompile(`finish=([0-9.]+)min`)
	speedPattern    = regexp.MustCompile(`speed=(\S+)`)
)

// parseMdstat parses /proc/mdstat output into deterministic array entries.
// Malformed values are dropped with a warning, never a panic. The format is
// documented in docs/mdraid.md.
func parseMdstat(out string) ([]Array, []string) {
	arrays := make([]Array, 0)
	warnings := make([]string, 0)
	current := -1
	truncated := false

	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, " \t\r")
		if strings.TrimSpace(line) == "" {
			current = -1
			continue
		}
		if line == strings.TrimLeft(line, " \t") {
			// Column-zero line: an array header or a non-array stanza.
			name, rest, ok := strings.Cut(line, ":")
			name = strings.TrimSpace(name)
			if !ok || isIgnoredHeader(name) {
				current = -1
				continue
			}
			if len(arrays) >= maxArrays {
				if !truncated {
					warnings = append(warnings, fmt.Sprintf("array list truncated to %d entries", maxArrays))
					truncated = true
				}
				current = -1
				continue
			}
			arrays = append(arrays, Array{Name: name, State: []string{}, Devices: []Member{}})
			current = len(arrays) - 1
			parseArrayHeader(rest, &arrays[current], &warnings)
			continue
		}
		if current < 0 {
			continue // continuation line of an ignored or truncated stanza
		}
		parseArrayDetail(line, &arrays[current], &warnings)
	}

	for i := range arrays {
		finalizeArray(&arrays[i])
	}
	sort.SliceStable(arrays, func(i, j int) bool { return arrays[i].Name < arrays[j].Name })
	return arrays, warnings
}

// isIgnoredHeader reports whether a column-zero stanza is not an md array.
func isIgnoredHeader(name string) bool {
	return name == "Personalities" || name == "bitmap" || name == "Events" ||
		strings.HasPrefix(name, "unused devices")
}

// parseArrayHeader reads the tokens after "md0 :": level, members and state
// words such as "active" or "(auto-read-only)".
func parseArrayHeader(rest string, arr *Array, warnings *[]string) {
	for _, token := range strings.Fields(rest) {
		switch {
		case levelPattern.MatchString(token):
			arr.Level = token
		case deviceTokenPattern.MatchString(token):
			parseMember(token, arr, warnings)
		default:
			arr.State = append(arr.State, token)
		}
	}
}

// parseMember validates and stores one "sdb1[1](F)" member token.
func parseMember(token string, arr *Array, warnings *[]string) {
	if len(arr.Devices) >= maxMembers {
		return
	}
	m := deviceTokenPattern.FindStringSubmatch(token)
	if !deviceNamePattern.MatchString(m[1]) {
		*warnings = append(*warnings, fmt.Sprintf("%s: skipping member %q: device name contains unsupported characters", arr.Name, token))
		return
	}
	slot, err := strconv.Atoi(m[2])
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: skipping member %q: invalid slot: %v", arr.Name, token, err))
		return
	}
	arr.Devices = append(arr.Devices, Member{
		Device:      m[1],
		Slot:        slot,
		Failed:      strings.Contains(m[3], "(F)"),
		Spare:       strings.Contains(m[3], "(S)"),
		Replacement: strings.Contains(m[3], "(R)"),
	})
}

// parseArrayDetail reads one indented continuation line: block count, the
// "[n/m]" pair, the "[UU_]" map and rebuild progress.
func parseArrayDetail(line string, arr *Array, warnings *[]string) {
	fields := strings.Fields(line)
	for i, field := range fields {
		if field != "blocks" || i == 0 {
			continue
		}
		size, err := strconv.ParseInt(fields[i-1], 10, 64)
		if err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: ignoring malformed block count %q", arr.Name, fields[i-1]))
			continue
		}
		arr.SizeBlocks = size
	}

	if m := pairPattern.FindStringSubmatch(line); m != nil {
		raid, errRaid := strconv.Atoi(m[1])
		working, errWorking := strconv.Atoi(m[2])
		if errRaid != nil || errWorking != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: ignoring malformed redundancy pair %q", arr.Name, m[0]))
		} else {
			arr.RaidDevices, arr.WorkingDevices = raid, working
		}
	}
	if m := mapPattern.FindStringSubmatch(line); m != nil && strings.Contains(m[1], "_") {
		arr.Degraded = true
	}

	m := progressPattern.FindStringSubmatch(line)
	if m == nil {
		return
	}
	rebuild := &Rebuild{Action: m[1]}
	if m[2] != "" {
		percent, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: ignoring malformed progress percent %q", arr.Name, m[2]))
		} else {
			rebuild.Percent = percent
		}
	}
	if f := finishPattern.FindStringSubmatch(line); f != nil {
		minutes, err := strconv.ParseFloat(f[1], 64)
		if err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: ignoring malformed finish time %q", arr.Name, f[1]))
		} else {
			rebuild.FinishMinutes = minutes
		}
	}
	if s := speedPattern.FindStringSubmatch(line); s != nil {
		rebuild.Speed = s[1]
	}
	arr.Rebuild = rebuild
}

// finalizeArray fills counts, defaults a missing "[n/m]" pair from the member
// list, derives Degraded and sorts members by slot.
func finalizeArray(arr *Array) {
	if arr.RaidDevices == 0 && arr.WorkingDevices == 0 {
		raid, working := 0, 0
		for _, member := range arr.Devices {
			if member.Spare {
				continue
			}
			raid++
			if !member.Failed {
				working++
			}
		}
		arr.RaidDevices, arr.WorkingDevices = raid, working
	}
	for _, member := range arr.Devices {
		if member.Failed {
			arr.FailedDevices++
		}
		if member.Spare {
			arr.SpareDevices++
		}
	}
	if arr.WorkingDevices < arr.RaidDevices || arr.FailedDevices > 0 {
		arr.Degraded = true
	}
	sort.SliceStable(arr.Devices, func(i, j int) bool {
		if arr.Devices[i].Slot != arr.Devices[j].Slot {
			return arr.Devices[i].Slot < arr.Devices[j].Slot
		}
		return arr.Devices[i].Device < arr.Devices[j].Device
	})
}

// summarize aggregates the (already capped) array list.
func summarize(arrays []Array) Summary {
	summary := Summary{Arrays: len(arrays)}
	for _, arr := range arrays {
		if arr.Degraded {
			summary.Degraded++
		}
		if arr.Rebuild != nil {
			summary.Rebuilding++
		}
		summary.FailedDevices += arr.FailedDevices
	}
	return summary
}
