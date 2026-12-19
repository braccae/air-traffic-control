// Package ingress parses ACME/X.509 certificates and reverse-proxy
// configuration (nginx, Caddy, Traefik) into one normalized, read-only
// inventory.
//
// Everything here is pure: no disk, network, subprocess or clock access. Every
// entry point takes file text or bytes plus a caller-supplied time, so tests are
// deterministic and the host collector decides what may be read.
package ingress

import (
	"sort"
	"strings"
	"time"
)

// Hard caps shared by the host collector and its callers. They bound how much
// one host can make the daemon read and parse in a single collection.
const (
	// MaxFiles caps the number of files read per host collection.
	MaxFiles = 200
	// MaxFileBytes caps the size of each file read from a host (1 MiB).
	MaxFileBytes = 1 << 20
	// MaxIncludeDepth caps nested nginx/Caddy include expansion.
	MaxIncludeDepth = 8
	// MaxEntries caps the number of certificates plus routes kept per host.
	MaxEntries = 2000
	// ExpiringSoonDays is the threshold for the "expiring soon" badge.
	ExpiringSoonDays = 30
)

// Certificate is one public X.509 certificate. Private material is never
// represented: parsers ignore key blocks entirely.
type Certificate struct {
	Path          string    `json:"path"`
	SubjectCN     string    `json:"subjectCn"`
	SANs          []string  `json:"sans"`
	Issuer        string    `json:"issuer"`
	NotBefore     time.Time `json:"notBefore"`
	NotAfter      time.Time `json:"notAfter"`
	DaysRemaining int       `json:"daysRemaining"`
	Expired       bool      `json:"expired"`
	ExpiringSoon  bool      `json:"expiringSoon"`
	Fingerprint   string    `json:"fingerprint"`
	// Hosts is filled by the aggregation API: every node that reported this
	// certificate. A per-host collection leaves it empty.
	Hosts []string `json:"hosts,omitempty"`
}

// Route is one reverse-proxy route discovered in a config file.
type Route struct {
	Proxy      string   `json:"proxy"`
	SourceFile string   `json:"sourceFile"`
	Hosts      []string `json:"hosts"`
	Upstream   string   `json:"upstream,omitempty"`
	Root       string   `json:"root,omitempty"`
	Return     string   `json:"return,omitempty"`
	FileServer bool     `json:"fileServer,omitempty"`
	TLS        bool     `json:"tls"`
	CertPath   string   `json:"certPath,omitempty"`
	// Node is filled by the aggregation API with the reporting host.
	Node string `json:"node,omitempty"`
}

// HostOverview is one host's collected ingress state.
type HostOverview struct {
	Host         string        `json:"host"`
	Certificates []Certificate `json:"certificates"`
	Routes       []Route       `json:"routes"`
	Warnings     []string      `json:"warnings"`
}

// Snapshot is the JSON payload a host collector returns for one node. It is
// also the shape stored in the host cache under the "ingress" section.
type Snapshot struct {
	Certificates []Certificate `json:"certificates"`
	Routes       []Route       `json:"routes"`
	Warnings     []string      `json:"warnings"`
}

// Overview is the datacenter-wide aggregate returned by GET /api/ingress.
type Overview struct {
	Hosts        []HostOverview `json:"hosts"`
	Certificates []Certificate  `json:"certificates"`
	Routes       []Route        `json:"routes"`
	Warnings     []string       `json:"warnings"`
}

// Aggregate merges per-host snapshots into one overview. Certificates are
// deduplicated by SHA-256 fingerprint while keeping every reporting host, all
// slices are sorted deterministically, and host warnings are prefixed with the
// host name so they stay attributable.
func Aggregate(hosts []HostOverview) Overview {
	overview := Overview{
		Hosts:        make([]HostOverview, 0, len(hosts)),
		Certificates: []Certificate{},
		Routes:       []Route{},
		Warnings:     []string{},
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Host < hosts[j].Host })

	byFingerprint := map[string]int{}
	for _, h := range hosts {
		certs := make([]Certificate, 0, len(h.Certificates))
		for _, c := range h.Certificates {
			c.Hosts = append(c.Hosts, h.Host)
			certs = append(certs, c)
		}
		h.Certificates = DedupeCertificates(certs)
		h.Routes = SortRoutes(h.Routes)
		h.Warnings = NormalizeWarnings(h.Warnings)
		for _, w := range h.Warnings {
			overview.Warnings = append(overview.Warnings, h.Host+": "+w)
		}
		overview.Hosts = append(overview.Hosts, h)

		for _, c := range h.Certificates {
			if idx, ok := byFingerprint[c.Fingerprint]; ok {
				merged := mergeHosts(overview.Certificates[idx].Hosts, c.Hosts)
				overview.Certificates[idx].Hosts = merged
				continue
			}
			byFingerprint[c.Fingerprint] = len(overview.Certificates)
			overview.Certificates = append(overview.Certificates, c)
		}
		overview.Routes = append(overview.Routes, h.Routes...)
	}

	sortCertificates(overview.Certificates)
	overview.Routes = SortRoutes(overview.Routes)
	overview.Warnings = NormalizeWarnings(overview.Warnings)
	return overview
}

// DedupeCertificates merges certificates that share a SHA-256 fingerprint
// (sorted host lists) and returns them sorted by expiry then fingerprint.
func DedupeCertificates(certs []Certificate) []Certificate {
	out := make([]Certificate, 0, len(certs))
	byFingerprint := map[string]int{}
	for _, c := range certs {
		c.SANs = NormalizeStrings(c.SANs)
		c.Hosts = NormalizeStrings(c.Hosts)
		if idx, ok := byFingerprint[c.Fingerprint]; ok {
			out[idx].Hosts = mergeHosts(out[idx].Hosts, c.Hosts)
			continue
		}
		byFingerprint[c.Fingerprint] = len(out)
		out = append(out, c)
	}
	sortCertificates(out)
	return out
}

// SortRoutes orders routes by node, proxy, source file, hosts and target.
func SortRoutes(routes []Route) []Route {
	out := make([]Route, 0, len(routes))
	for _, r := range routes {
		r.Hosts = NormalizeStrings(r.Hosts)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Node != b.Node {
			return a.Node < b.Node
		}
		if a.Proxy != b.Proxy {
			return a.Proxy < b.Proxy
		}
		if a.SourceFile != b.SourceFile {
			return a.SourceFile < b.SourceFile
		}
		if ah, bh := strings.Join(a.Hosts, ","), strings.Join(b.Hosts, ","); ah != bh {
			return ah < bh
		}
		if a.Upstream != b.Upstream {
			return a.Upstream < b.Upstream
		}
		return a.Root < b.Root
	})
	return out
}

// NormalizeWarnings trims, drops empty strings, deduplicates and sorts warnings.
func NormalizeWarnings(warnings []string) []string {
	return NormalizeStrings(warnings)
}

// NormalizeStrings trims entries, drops empties and duplicates, and sorts.
func NormalizeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func sortCertificates(certs []Certificate) {
	sort.Slice(certs, func(i, j int) bool {
		a, b := certs[i], certs[j]
		if !a.NotAfter.Equal(b.NotAfter) {
			return a.NotAfter.Before(b.NotAfter)
		}
		return a.Fingerprint < b.Fingerprint
	})
}

func mergeHosts(existing, added []string) []string {
	return NormalizeStrings(append(append([]string{}, existing...), added...))
}
