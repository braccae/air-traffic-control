package dhcpdns

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

// shellQuote wraps s in single quotes for a POSIX shell so a configured file
// path can never break out of its argument. It is only used for read commands;
// mutations never build a shell string.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// readSnapshot aggregates every configured source into one normalized
// snapshot. A source that fails keeps its own error in Sources and never hides
// the other source's data; an error is returned only when every configured
// source failed (or nothing is configured at all).
func readSnapshot(ctx context.Context, r plugin.Runner, cfg settings, httpClient *http.Client) (any, error) {
	snapshot := Snapshot{
		Leases:  []Lease{},
		Records: []Record{},
		Sources: []SourceStatus{},
	}
	configured := 0
	healthy := 0
	failures := make([]string, 0, 2)

	if strings.TrimSpace(cfg.dnsmasqLeaseFile) != "" {
		configured++
		status := SourceStatus{Name: SourceDnsmasq}
		switch {
		case r == nil:
			status.Error = "runner is nil"
		default:
			raw, err := r.RunCommand(ctx, "cat -- "+shellQuote(cfg.dnsmasqLeaseFile))
			if err != nil {
				status.Error = fmt.Sprintf("read %s: %v", cfg.dnsmasqLeaseFile, err)
				break
			}
			leases, stats := parseDnsmasqLeases(raw, time.Now())
			snapshot.Leases = append(snapshot.Leases, leases...)
			status.OK = true
			status.Leases = len(leases)
			status.Skipped = stats.Skipped()
		}
		if status.OK {
			healthy++
		} else {
			failures = append(failures, SourceDnsmasq+": "+status.Error)
		}
		snapshot.Sources = append(snapshot.Sources, status)
	}

	if strings.TrimSpace(cfg.piholeBaseURL) != "" {
		configured++
		status := SourceStatus{Name: SourcePiHole}
		client, err := newPiHoleClient(cfg.piholeBaseURL, cfg.piholeToken, httpClient)
		if err != nil {
			status.Error = err.Error()
		} else {
			result := readPiHole(ctx, client)
			snapshot.Leases = append(snapshot.Leases, result.leases...)
			snapshot.Records = append(snapshot.Records, result.records...)
			if result.blocklist != nil {
				snapshot.Blocklist = result.blocklist
			}
			status.OK = result.ok
			status.Leases = len(result.leases)
			status.Records = len(result.records)
			status.Error = strings.Join(result.errs, "; ")
		}
		if status.OK {
			healthy++
		} else {
			failures = append(failures, SourcePiHole+": "+status.Error)
		}
		snapshot.Sources = append(snapshot.Sources, status)
	}

	if configured == 0 {
		return nil, fmt.Errorf("no DHCP/DNS source configured: set a dnsmasq leases file or a Pi-hole base URL in Datacenter Settings -> DHCP & DNS")
	}
	if healthy == 0 {
		return nil, fmt.Errorf("all DHCP/DNS sources failed: %s", strings.Join(failures, "; "))
	}
	return snapshot, nil
}

// piHoleReadResult is one Pi-hole source attempt: whatever succeeded, whatever
// failed, and the blocklist summary when it could be read.
type piHoleReadResult struct {
	leases    []Lease
	records   []Record
	blocklist *Blocklist
	errs      []string
	ok        bool
}

// readPiHole logs in once and then reads leases, local DNS records and the
// blocking summary. A failing endpoint is recorded without discarding the
// endpoints that did succeed.
func readPiHole(ctx context.Context, client *piHoleClient) piHoleReadResult {
	var result piHoleReadResult

	if err := client.login(ctx); err != nil {
		result.errs = append(result.errs, err.Error())
		return result
	}

	if leases, err := client.leases(ctx); err != nil {
		result.errs = append(result.errs, err.Error())
	} else {
		result.leases = leases
		result.ok = true
	}

	if records, err := client.localHosts(ctx); err != nil {
		result.errs = append(result.errs, err.Error())
	} else {
		result.records = records
		result.ok = true
	}

	if enabled, err := client.blocking(ctx); err != nil {
		result.errs = append(result.errs, err.Error())
	} else {
		result.ok = true
		blocklist := &Blocklist{Enabled: enabled}
		// The gravity summary is optional: a failure keeps the real blocking
		// state and simply omits the domain count and update time.
		if domains, updatedAt, gerr := client.gravity(ctx); gerr == nil {
			blocklist.Domains = domains
			blocklist.UpdatedAt = updatedAt
		}
		result.blocklist = blocklist
	}

	return result
}
