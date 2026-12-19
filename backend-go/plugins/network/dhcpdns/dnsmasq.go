package dhcpdns

import (
	"net"
	"strconv"
	"strings"
	"time"
)

// LeaseParseStats counts what a leases file actually contained. Skipped is the
// sum of expired, malformed and duplicate entries, so the read payload can show
// how much data was discarded instead of silently dropping it.
type LeaseParseStats struct {
	Lines     int `json:"lines"`
	Parsed    int `json:"parsed"`
	Expired   int `json:"expired"`
	Malformed int `json:"malformed"`
	Duplicate int `json:"duplicate"`
}

// Skipped returns the number of non-blank lease lines that did not become a
// lease in the result.
func (s LeaseParseStats) Skipped() int {
	return s.Expired + s.Malformed + s.Duplicate
}

// parseDnsmasqLeases parses the dnsmasq leases file format:
//
//	<expiry-epoch> <mac> <ip> <hostname> <client-id>
//
// Blank lines are ignored. Lines with fewer than the three mandatory fields, an
// unparsable expiry, an invalid MAC or an invalid IP are counted as malformed.
// Expired leases (expiry != 0 && expiry <= now) are counted as expired. When
// the same MAC appears more than once the last line wins and the earlier one is
// counted as a duplicate, matching dnsmasq's own last-write-wins behaviour.
// Nothing is invented: every returned lease comes from one parsed line.
func parseDnsmasqLeases(content string, now time.Time) ([]Lease, LeaseParseStats) {
	var stats LeaseParseStats
	leases := make([]Lease, 0)
	seen := make(map[string]int) // MAC (or IP) -> index in leases
	nowUnix := now.Unix()

	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		stats.Lines++

		fields := strings.Fields(line)
		if len(fields) < 3 {
			stats.Malformed++
			continue
		}

		expiry, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || expiry < 0 {
			stats.Malformed++
			continue
		}
		mac, err := net.ParseMAC(fields[1])
		if err != nil {
			stats.Malformed++
			continue
		}
		ip := net.ParseIP(fields[2])
		if ip == nil {
			stats.Malformed++
			continue
		}

		hostname := ""
		if len(fields) > 3 && fields[3] != "*" {
			hostname = fields[3]
		}

		if expiry != 0 && expiry <= nowUnix {
			stats.Expired++
			continue
		}

		lease := Lease{
			IP:       ip.String(),
			MAC:      mac.String(),
			Hostname: hostname,
			Source:   SourceDnsmasq,
		}
		if expiry != 0 {
			lease.ExpiresAt = time.Unix(expiry, 0).UTC().Format(time.RFC3339)
		}

		key := lease.MAC
		if key == "" {
			key = lease.IP
		}
		if idx, ok := seen[key]; ok {
			leases[idx] = lease
			stats.Duplicate++
			continue
		}
		seen[key] = len(leases)
		leases = append(leases, lease)
	}

	stats.Parsed = len(leases)
	return leases, stats
}
