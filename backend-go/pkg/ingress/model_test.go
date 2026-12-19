package ingress

import (
	"testing"
	"time"
)

func TestAggregateDedupesCertificatesAndKeepsHosts(t *testing.T) {
	soon := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
	later := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	shared := Certificate{Fingerprint: "aa", SubjectCN: "shared.example.com", NotAfter: soon, SANs: []string{"shared.example.com"}}

	overview := Aggregate([]HostOverview{
		{
			Host:         "beta",
			Certificates: []Certificate{shared, {Fingerprint: "bb", SubjectCN: "beta.example.com", NotAfter: later}},
			Routes:       []Route{{Proxy: "nginx", SourceFile: "/etc/nginx/site.conf", Hosts: []string{"beta.example.com"}}},
			Warnings:     []string{"unreadable file", "unreadable file"},
		},
		{
			Host:         "alpha",
			Certificates: []Certificate{shared},
			Routes:       []Route{{Proxy: "caddy", SourceFile: "/etc/caddy/Caddyfile", Hosts: []string{"alpha.example.com"}}},
			Warnings:     []string{"/etc/caddy/Caddyfile: unclosed site block"},
		},
	})

	if len(overview.Hosts) != 2 || overview.Hosts[0].Host != "alpha" || overview.Hosts[1].Host != "beta" {
		t.Fatalf("hosts = %+v, want sorted alpha, beta", overview.Hosts)
	}
	if len(overview.Certificates) != 2 {
		t.Fatalf("certificates = %+v, want 2 after fingerprint dedupe", overview.Certificates)
	}
	// Sorted by expiry: the shared certificate is the soonest.
	if got := overview.Certificates[0]; got.Fingerprint != "aa" || len(got.Hosts) != 2 || got.Hosts[0] != "alpha" || got.Hosts[1] != "beta" {
		t.Fatalf("merged certificate = %+v, want hosts [alpha beta]", got)
	}
	if len(overview.Routes) != 2 || overview.Routes[0].Proxy != "caddy" {
		t.Fatalf("routes = %+v, want both routes sorted", overview.Routes)
	}
	if len(overview.Warnings) != 2 {
		t.Fatalf("warnings = %v, want one per host", overview.Warnings)
	}
}

func TestAggregateEmpty(t *testing.T) {
	overview := Aggregate(nil)
	if overview.Hosts == nil || overview.Certificates == nil || overview.Routes == nil || overview.Warnings == nil {
		t.Fatalf("empty overview must have non-nil slices: %+v", overview)
	}
	if len(overview.Hosts) != 0 || len(overview.Certificates) != 0 {
		t.Fatalf("empty overview = %+v", overview)
	}
}

func TestNormalizeStrings(t *testing.T) {
	got := NormalizeStrings([]string{" b ", "a", "", "b", "a"})
	want := []string{"a", "b"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("NormalizeStrings = %v, want %v", got, want)
	}
}
