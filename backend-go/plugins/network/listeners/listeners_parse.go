package listeners

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// maxListeners bounds the payload for hosts with many sockets.
const maxListeners = 256

// maxPort is the largest valid TCP/UDP port number.
const maxPort = 65535

// processPattern matches the first users:(("name",pid=N,fd=N)) entry of an ss
// process column. Only the name and pid are kept; fd is not interesting.
var processPattern = regexp.MustCompile(`\("([^"]*)",pid=([0-9]+),fd=[0-9]+\)`)

// listenerKey identifies an exact duplicate row.
type listenerKey struct {
	protocol string
	state    string
	address  string
	process  string
	port     int
	pid      int
}

// parseListeners parses `ss -H -tulpn` output into deterministic listener
// rows. Malformed lines are skipped and counted in one warning; exact
// duplicates are collapsed and the list is capped at maxListeners. The format
// is documented in docs/listeners.md.
func parseListeners(out string) ([]Listener, []string) {
	listeners := make([]Listener, 0)
	warnings := make([]string, 0)
	seen := make(map[listenerKey]bool)
	malformed := 0

	for _, raw := range strings.Split(out, "\n") {
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			continue
		}
		// Netid State Recv-Q Send-Q Local:Port Peer:Port [process...]
		if len(fields) < 6 {
			malformed++
			continue
		}
		address, port, ok := splitLocal(fields[4])
		if !ok {
			malformed++
			continue
		}

		process, pid := parseProcess(strings.Join(fields[6:], " "))
		key := listenerKey{
			protocol: fields[0],
			state:    fields[1],
			address:  address,
			process:  process,
			port:     port,
			pid:      pid,
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		listeners = append(listeners, Listener{
			Protocol: fields[0],
			State:    fields[1],
			Address:  address,
			Port:     port,
			Process:  process,
			PID:      pid,
			Exposed:  !isLoopback(address),
		})
	}

	sort.SliceStable(listeners, func(i, j int) bool {
		a, b := listeners[i], listeners[j]
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		if a.Protocol != b.Protocol {
			return a.Protocol < b.Protocol
		}
		if a.Address != b.Address {
			return a.Address < b.Address
		}
		return a.PID < b.PID
	})

	if malformed > 0 {
		warnings = append(warnings, fmt.Sprintf("skipped %d malformed socket lines", malformed))
	}
	if len(listeners) > maxListeners {
		dropped := len(listeners) - maxListeners
		listeners = listeners[:maxListeners]
		warnings = append(warnings, fmt.Sprintf("listener list truncated to %d entries: %d dropped", maxListeners, dropped))
	}
	return listeners, warnings
}

// splitLocal splits an ss Local:Port field at the last colon, validates the
// port and strips one pair of surrounding brackets from an IPv6 address.
func splitLocal(local string) (string, int, bool) {
	i := strings.LastIndex(local, ":")
	if i < 0 {
		return "", 0, false
	}
	address := local[:i]
	port, err := strconv.Atoi(local[i+1:])
	if err != nil || port < 0 || port > maxPort {
		return "", 0, false
	}
	if len(address) >= 2 && strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		address = address[1 : len(address)-1]
	}
	return address, port, true
}

// parseProcess extracts the name and pid of the first users entry. Missing or
// unparsable process text is not an error: both values stay empty/zero.
func parseProcess(text string) (string, int) {
	match := processPattern.FindStringSubmatch(text)
	if match == nil {
		return "", 0
	}
	pid, err := strconv.Atoi(match[2])
	if err != nil {
		return "", 0
	}
	return match[1], pid
}

// isLoopback reports whether the address is 127.0.0.0/8 or ::1. Any %scope
// suffix is ignored for the classification; a wildcard or unparsable address
// (0.0.0.0, ::, *) is not loopback.
func isLoopback(address string) bool {
	host := address
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// summarize aggregates the kept listener rows.
func summarize(listeners []Listener) Summary {
	summary := Summary{Total: len(listeners)}
	for _, listener := range listeners {
		switch {
		case strings.HasPrefix(listener.Protocol, "tcp"):
			summary.TCP++
		case strings.HasPrefix(listener.Protocol, "udp"):
			summary.UDP++
		}
		if listener.Exposed {
			summary.Exposed++
		} else {
			summary.Loopback++
		}
	}
	return summary
}
