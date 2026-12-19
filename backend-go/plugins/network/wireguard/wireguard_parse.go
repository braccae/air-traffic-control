package wireguard

import (
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PeerInfo describes a single WireGuard peer of an interface.
//
// Private keys and preshared keys are deliberately never represented: the
// `wg show all dump` fields that carry them are discarded during parsing and
// only their presence is reported (HasPresharedKey). A private or preshared key
// must therefore never leak into an API response, log line, or task payload.
type PeerInfo struct {
	PublicKey           string   `json:"publicKey"`
	Endpoint            string   `json:"endpoint"`
	AllowedIPs          []string `json:"allowedIps"`
	LatestHandshake     int64    `json:"latestHandshake"`
	LatestHandshakeAt   string   `json:"latestHandshakeAt"`
	HandshakeAgeSeconds int64    `json:"handshakeAgeSeconds"`
	HandshakeStale      bool     `json:"handshakeStale"`
	RxBytes             int64    `json:"rxBytes"`
	TxBytes             int64    `json:"txBytes"`
	PersistentKeepalive int      `json:"persistentKeepalive"`
	HasPresharedKey     bool     `json:"hasPresharedKey"`
}

// InterfaceInfo describes one WireGuard interface and its peers.
type InterfaceInfo struct {
	Name       string     `json:"name"`
	PublicKey  string     `json:"publicKey"`
	ListenPort int        `json:"listenPort"`
	Fwmark     string     `json:"fwmark"`
	PeerCount  int        `json:"peerCount"`
	Peers      []PeerInfo `json:"peers"`
}

// ReadResult is the stable structured payload returned by Read.
type ReadResult struct {
	Interfaces     []InterfaceInfo `json:"interfaces"`
	InterfaceCount int             `json:"interfaceCount"`
	PeerCount      int             `json:"peerCount"`
}

// ParseWgDump parses `wg show all dump` output.
//
// Dump format (wg(8)):
//
//	interface line: <interface> <private-key> <public-key> <listen-port> <fwmark>
//	peer line:      <interface> <public-key> <preshared-key> <endpoint>
//	                <allowed-ips> <latest-handshake> <transfer-rx> <transfer-tx>
//	                <persistent-keepalive>
//
// The private-key field (interface line) and the preshared-key field (peer
// line) are read only enough to know whether a preshared key is configured,
// and are never stored or echoed. Malformed lines are a hard error: silently
// dropping them would misreport the host's real tunnel state.
func ParseWgDump(raw string) ([]InterfaceInfo, error) {
	byName := make(map[string]*InterfaceInfo)
	var order []string

	for idx, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		name := strings.TrimSpace(fields[0])
		if name == "" {
			return nil, fmt.Errorf("wg dump line %d: empty interface name", idx+1)
		}

		switch len(fields) {
		case 5: // interface line
			port, err := strconv.Atoi(strings.TrimSpace(fields[3]))
			if err != nil || port < 0 || port > 65535 {
				return nil, fmt.Errorf("wg dump line %d: invalid listen port %q", idx+1, fields[3])
			}
			if _, exists := byName[name]; exists {
				return nil, fmt.Errorf("wg dump line %d: duplicate interface %q", idx+1, name)
			}
			iface := &InterfaceInfo{
				Name:       name,
				PublicKey:  normalizeDumpValue(fields[2]),
				ListenPort: port,
				Fwmark:     normalizeDumpValue(fields[4]),
				Peers:      []PeerInfo{},
			}
			byName[name] = iface
			order = append(order, name)

		case 9: // peer line
			iface, ok := byName[name]
			if !ok {
				return nil, fmt.Errorf("wg dump line %d: peer references interface %q before its interface line", idx+1, name)
			}
			handshake, err := strconv.ParseInt(strings.TrimSpace(fields[5]), 10, 64)
			if err != nil || handshake < 0 {
				return nil, fmt.Errorf("wg dump line %d: invalid latest handshake %q", idx+1, fields[5])
			}
			rx, err := strconv.ParseInt(strings.TrimSpace(fields[6]), 10, 64)
			if err != nil || rx < 0 {
				return nil, fmt.Errorf("wg dump line %d: invalid transfer-rx %q", idx+1, fields[6])
			}
			tx, err := strconv.ParseInt(strings.TrimSpace(fields[7]), 10, 64)
			if err != nil || tx < 0 {
				return nil, fmt.Errorf("wg dump line %d: invalid transfer-tx %q", idx+1, fields[7])
			}
			keepalive := 0
			if ka := strings.TrimSpace(fields[8]); ka != "" && ka != "off" {
				keepalive, err = strconv.Atoi(ka)
				if err != nil || keepalive < 0 || keepalive > 65535 {
					return nil, fmt.Errorf("wg dump line %d: invalid persistent-keepalive %q", idx+1, fields[8])
				}
			}

			peer := PeerInfo{
				PublicKey:           strings.TrimSpace(fields[1]),
				Endpoint:            normalizeDumpValue(fields[3]),
				AllowedIPs:          splitAllowedIPs(fields[4]),
				LatestHandshake:     handshake,
				RxBytes:             rx,
				TxBytes:             tx,
				PersistentKeepalive: keepalive,
				HasPresharedKey:     normalizeDumpValue(fields[2]) != "",
			}
			if handshake > 0 {
				peer.LatestHandshakeAt = time.Unix(handshake, 0).UTC().Format(time.RFC3339)
			}
			iface.Peers = append(iface.Peers, peer)

		default:
			return nil, fmt.Errorf("wg dump line %d: expected 5 (interface) or 9 (peer) tab-separated fields, got %d", idx+1, len(fields))
		}
	}

	result := make([]InterfaceInfo, 0, len(order))
	for _, name := range order {
		iface := byName[name]
		iface.PeerCount = len(iface.Peers)
		result = append(result, *iface)
	}
	return result, nil
}

// AnnotateHandshakes fills HandshakeAgeSeconds and HandshakeStale for every
// peer from a reference clock. A peer that never completed a handshake
// (LatestHandshake == 0) keeps an empty LatestHandshakeAt and is not marked
// stale: "never" is surfaced as-is instead of being mistaken for an old
// handshake. staleAfter <= 0 disables staleness marking.
func AnnotateHandshakes(ifaces []InterfaceInfo, now time.Time, staleAfter time.Duration) {
	for i := range ifaces {
		for j := range ifaces[i].Peers {
			peer := &ifaces[i].Peers[j]
			if peer.LatestHandshake <= 0 {
				peer.HandshakeAgeSeconds = 0
				peer.HandshakeStale = false
				continue
			}
			age := now.Unix() - peer.LatestHandshake
			if age < 0 {
				age = 0
			}
			peer.HandshakeAgeSeconds = age
			peer.HandshakeStale = staleAfter > 0 && time.Duration(age)*time.Second > staleAfter
		}
	}
}

// normalizeDumpValue maps wg's "(none)"/"off" sentinels to an empty string so
// the API payload distinguishes "unset" from a real value.
func normalizeDumpValue(v string) string {
	trimmed := strings.TrimSpace(v)
	switch trimmed {
	case "(none)", "off":
		return ""
	}
	return trimmed
}

func splitAllowedIPs(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "(none)" {
		return []string{}
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Mutation input validation
// ---------------------------------------------------------------------------

// ifaceNameRe matches a Linux network interface name: 1-15 characters from the
// kernel's permitted set. Equals/plus/period are legal in interface names.
var ifaceNameRe = regexp.MustCompile(`^[A-Za-z0-9_=+.-]{1,15}$`)

func validateInterfaceName(name string) error {
	if name == "" {
		return fmt.Errorf("interface name is required")
	}
	if name == "." || name == ".." || !ifaceNameRe.MatchString(name) {
		return fmt.Errorf("invalid WireGuard interface name %q: 1-15 characters from [A-Za-z0-9_=+.-]", name)
	}
	return nil
}

// validateWireGuardKey verifies a base64 32-byte WireGuard key (public key).
// Private and preshared keys are never accepted as action options.
func validateWireGuardKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("public key is required")
	}
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return fmt.Errorf("invalid WireGuard public key: expected a 32-byte base64 key")
	}
	return nil
}

var hostnameRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// validateEndpoint accepts `host:port` where host is an IP address or a DNS
// name, and port is 1-65535. IPv6 addresses must be bracketed like wg requires.
func validateEndpoint(endpoint string) error {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return fmt.Errorf("invalid endpoint %q: expected host:port (bracket IPv6, e.g. [fd00::1]:51820)", endpoint)
	}
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("invalid endpoint %q: host is empty", endpoint)
	}
	if net.ParseIP(host) == nil && !hostnameRe.MatchString(host) {
		return fmt.Errorf("invalid endpoint host %q", host)
	}
	num, err := strconv.Atoi(port)
	if err != nil || num < 1 || num > 65535 {
		return fmt.Errorf("invalid endpoint port %q: must be 1-65535", port)
	}
	return nil
}

// normalizeAllowedIPs validates a comma-separated CIDR list. A leading "+" or
// "-" is preserved: wg uses it for incremental allowed-ips updates.
func normalizeAllowedIPs(raw string) (string, error) {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		prefix := ""
		if strings.HasPrefix(p, "+") || strings.HasPrefix(p, "-") {
			prefix = p[:1]
			p = strings.TrimSpace(p[1:])
		}
		if _, _, err := net.ParseCIDR(p); err != nil {
			return "", fmt.Errorf("invalid allowed IP %q: expected CIDR such as 10.0.0.0/24 or fd00::/64", p)
		}
		out = append(out, prefix+p)
	}
	if len(out) == 0 {
		return "", fmt.Errorf("allowedIps must contain at least one CIDR")
	}
	return strings.Join(out, ","), nil
}
