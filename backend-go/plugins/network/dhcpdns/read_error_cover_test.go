package dhcpdns

// Snapshot aggregation arms: a source that fails on its own must stay a
// per-source error while the surviving sources keep their real data.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReadSnapshotNilRunnerIsASourceError(t *testing.T) {
	_, err := readSnapshot(context.Background(), nil, settings{dnsmasqLeaseFile: "/x"}, &http.Client{})
	if err == nil || !strings.Contains(err.Error(), "dnsmasq: runner is nil") {
		t.Fatalf("readSnapshot = %v, want the nil-runner source error", err)
	}
}

func TestReadSnapshotInvalidPiHoleURLIsASourceError(t *testing.T) {
	_, err := readSnapshot(context.Background(), &fakeRunner{}, settings{piholeBaseURL: "not a url"}, &http.Client{})
	if err == nil || !strings.Contains(err.Error(), "pihole: Pi-hole base URL") {
		t.Fatalf("readSnapshot = %v, want the invalid base URL source error", err)
	}
}

func TestReadPiHoleKeepsSucceedingEndpoints(t *testing.T) {
	endpoints := []string{"/api/dhcp/leases", "/api/config/dns/hosts", "/api/dns/blocking"}
	for _, broken := range endpoints {
		t.Run(broken, func(t *testing.T) {
			srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/auth":
					authOK(w, r)
				case broken:
					writeJSON(w, http.StatusInternalServerError, `{"error":{"key":"internal","message":"boom","hint":null}}`)
				case "/api/dhcp/leases":
					writeJSON(w, http.StatusOK, `{"leases":[]}`)
				case "/api/config/dns/hosts":
					writeJSON(w, http.StatusOK, `{"config":{"dns":{"hosts":["192.168.1.20 nas.lan"]}}}`)
				case "/api/dns/blocking":
					writeJSON(w, http.StatusOK, `{"blocking":"enabled"}`)
				case "/api/stats/summary":
					writeJSON(w, http.StatusOK, `{"gravity":{"domains_being_blocked":7,"last_update":0}}`)
				default:
					http.NotFound(w, r)
				}
			})

			result := readPiHole(context.Background(), newTestClient(t, srv.URL, "test-token"))
			if !result.ok {
				t.Fatalf("result = %+v, want ok from the surviving endpoints", result)
			}
			if len(result.errs) != 1 || !strings.Contains(result.errs[0], "boom") {
				t.Fatalf("errs = %v, want exactly the failing endpoint", result.errs)
			}
			switch broken {
			case "/api/dhcp/leases":
				if len(result.leases) != 0 || len(result.records) != 1 || result.blocklist == nil {
					t.Errorf("result = %+v, want records and blocklist kept", result)
				}
			case "/api/config/dns/hosts":
				if len(result.records) != 0 || result.blocklist == nil {
					t.Errorf("result = %+v, want blocklist kept", result)
				}
			case "/api/dns/blocking":
				if result.blocklist != nil {
					t.Errorf("blocklist = %+v, want nil when blocking could not be read", result.blocklist)
				}
			}
		})
	}
}

// TestParseDnsmasqLeasesDuplicateKey pins the duplicate-MAC arm: the last line
// wins and the replaced entry is counted, so no lease is silently doubled.
func TestParseDnsmasqLeasesDuplicateKey(t *testing.T) {
	leases, stats := parseDnsmasqLeases(
		"0 aa:bb:cc:dd:ee:01 192.168.1.10 first *\n"+
			"0 aa:bb:cc:dd:ee:01 192.168.1.11 second *\n",
		time.Unix(1_600_000_000, 0),
	)
	if len(leases) != 1 || leases[0].IP != "192.168.1.11" || leases[0].Hostname != "second" {
		t.Fatalf("leases = %+v, want only the last line", leases)
	}
	if stats.Duplicate != 1 || stats.Parsed != 1 {
		t.Errorf("stats = %+v, want one duplicate and one parsed lease", stats)
	}
}
