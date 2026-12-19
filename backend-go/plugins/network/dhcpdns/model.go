package dhcpdns

// Source identifiers used by the normalized DHCP/DNS model. They name the real
// upstream a value came from so the UI never has to guess provenance.
const (
	SourceDnsmasq = "dnsmasq"
	SourcePiHole  = "pihole"
)

// Lease is one normalized DHCP lease. ExpiresAt is RFC 3339 UTC and is empty
// for an infinite lease (dnsmasq writes expiry 0 for those); it is never
// synthesized.
type Lease struct {
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
	Hostname  string `json:"hostname,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Source    string `json:"source"`
}

// Record is one normalized local DNS record. TTL is omitted when the upstream
// does not expose one (Pi-hole local DNS hosts have no per-entry TTL).
type Record struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Value  string `json:"value"`
	TTL    int    `json:"ttl,omitempty"`
	Source string `json:"source"`
}

// Blocklist is the normalized blocking summary. Domains and UpdatedAt are
// optional because not every provider exposes them on every endpoint.
type Blocklist struct {
	Enabled   bool   `json:"enabled"`
	Domains   int    `json:"domains,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// SourceStatus reports the real outcome of one configured source. A source
// that failed keeps its own error string while the other source's data is
// still returned.
type SourceStatus struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Leases  int    `json:"leases,omitempty"`
	Records int    `json:"records,omitempty"`
	Skipped int    `json:"skipped,omitempty"`
}

// Snapshot is the normalized Read payload shared by every provider.
type Snapshot struct {
	Leases    []Lease        `json:"leases"`
	Records   []Record       `json:"records"`
	Blocklist *Blocklist     `json:"blocklist,omitempty"`
	Sources   []SourceStatus `json:"sources"`
}
