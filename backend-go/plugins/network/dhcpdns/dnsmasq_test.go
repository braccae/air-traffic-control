package dhcpdns

import (
	"testing"
	"time"
)

func TestParseDnsmasqLeases(t *testing.T) {
	now := time.Unix(1_600_000_000, 0).UTC()

	tests := []struct {
		name        string
		content     string
		want        []Lease
		wantStats   LeaseParseStats
		wantSkipped int
	}{
		{
			name:    "empty file",
			content: "",
		},
		{
			name:    "blank lines only",
			content: "\n   \n\t\n",
		},
		{
			name:    "active lease with hostname",
			content: "1700000000 aa:bb:cc:dd:ee:01 192.168.1.10 laptop 01:aa:bb:cc\n",
			want: []Lease{{
				IP:        "192.168.1.10",
				MAC:       "aa:bb:cc:dd:ee:01",
				Hostname:  "laptop",
				ExpiresAt: time.Unix(1_700_000_000, 0).UTC().Format(time.RFC3339),
				Source:    SourceDnsmasq,
			}},
			wantStats: LeaseParseStats{Lines: 1, Parsed: 1},
		},
		{
			name:    "infinite lease and star hostname",
			content: "0 aa:bb:cc:dd:ee:02 192.168.1.11 * *\n",
			want: []Lease{{
				IP:     "192.168.1.11",
				MAC:    "aa:bb:cc:dd:ee:02",
				Source: SourceDnsmasq,
			}},
			wantStats: LeaseParseStats{Lines: 1, Parsed: 1},
		},
		{
			name:    "partial three field line is accepted",
			content: "1700000000 aa:bb:cc:dd:ee:03 192.168.1.12\n",
			want: []Lease{{
				IP:        "192.168.1.12",
				MAC:       "aa:bb:cc:dd:ee:03",
				ExpiresAt: time.Unix(1_700_000_000, 0).UTC().Format(time.RFC3339),
				Source:    SourceDnsmasq,
			}},
			wantStats: LeaseParseStats{Lines: 1, Parsed: 1},
		},
		{
			name:        "expired lease is skipped",
			content:     "1500000000 aa:bb:cc:dd:ee:04 192.168.1.13 old *\n",
			wantStats:   LeaseParseStats{Lines: 1, Expired: 1},
			wantSkipped: 1,
		},
		{
			name:        "malformed lines are skipped",
			content:     "not-an-expiry aa:bb:cc:dd:ee:05 192.168.1.14 x *\n1700000000 aa:bb:cc:dd:ee:06 not-an-ip x *\n1700000000 zz:zz:zz:zz:zz:zz 192.168.1.15 x *\ntoo-short\n",
			wantStats:   LeaseParseStats{Lines: 4, Malformed: 4},
			wantSkipped: 4,
		},
		{
			name:    "duplicate mac keeps the last line",
			content: "1700000000 aa:bb:cc:dd:ee:07 192.168.1.16 first *\n1700000001 aa:bb:cc:dd:ee:07 192.168.1.17 last *\n",
			want: []Lease{{
				IP:        "192.168.1.17",
				MAC:       "aa:bb:cc:dd:ee:07",
				Hostname:  "last",
				ExpiresAt: time.Unix(1_700_000_001, 0).UTC().Format(time.RFC3339),
				Source:    SourceDnsmasq,
			}},
			wantStats:   LeaseParseStats{Lines: 2, Parsed: 1, Duplicate: 1},
			wantSkipped: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			leases, stats := parseDnsmasqLeases(tc.content, now)

			if len(leases) != len(tc.want) {
				t.Fatalf("leases = %+v, want %+v", leases, tc.want)
			}
			for i := range tc.want {
				if leases[i] != tc.want[i] {
					t.Errorf("lease[%d] = %+v, want %+v", i, leases[i], tc.want[i])
				}
			}
			if stats != tc.wantStats {
				t.Errorf("stats = %+v, want %+v", stats, tc.wantStats)
			}
			if got := stats.Skipped(); got != tc.wantSkipped {
				t.Errorf("Skipped() = %d, want %d", got, tc.wantSkipped)
			}
		})
	}
}

func TestParseDnsmasqLeases_CombinedFileCountsEverySkip(t *testing.T) {
	now := time.Unix(1_600_000_000, 0).UTC()
	content := `1700000000 aa:bb:cc:dd:ee:01 192.168.1.10 laptop 01:aa:bb
0 aa:bb:cc:dd:ee:02 192.168.1.11 nas *
1500000000 aa:bb:cc:dd:ee:03 192.168.1.12 old 03:cc

not-an-expiry aa:bb:cc:dd:ee:04 192.168.1.13 broken *
1700000100 aa:bb:cc:dd:ee:05 not-an-ip bad *
1700000100 zz:zz:zz:zz:zz:zz 192.168.1.15 badmac *
1700000000 aa:bb:cc:dd:ee:01 192.168.1.20 laptop-renamed *
too-short
`

	leases, stats := parseDnsmasqLeases(content, now)
	if len(leases) != 2 {
		t.Fatalf("leases = %+v, want 2 entries", leases)
	}
	if leases[0].IP != "192.168.1.20" || leases[0].Hostname != "laptop-renamed" {
		t.Errorf("duplicate should keep the last line, got %+v", leases[0])
	}
	want := LeaseParseStats{Lines: 8, Parsed: 2, Expired: 1, Malformed: 4, Duplicate: 1}
	if stats != want {
		t.Errorf("stats = %+v, want %+v", stats, want)
	}
}
