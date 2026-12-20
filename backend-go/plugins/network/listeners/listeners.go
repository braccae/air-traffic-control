// Package listeners reports the sockets a host is listening on. It reads the
// kernel socket tables with `ss -H -tulpn` (iproute2) over the host
// connection, so it needs no package, no elevation and no root. The
// process name/PID column is filled by ss only for processes the connecting
// user owns; that limitation is documented, never elevated around.
//
// Read policy: the probe and the read are fixed constant command strings.
// Nothing read from the host is ever put back into a command, no host state is
// mutated, and a failed or malformed source becomes a warning instead of an
// error.
package listeners

import (
	"context"
	"fmt"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "network/listeners"

// Commands run by Probe and Read. They are fixed strings: nothing read from
// the host is ever interpolated into a command.
const (
	probeCommand = "command -v ss >/dev/null 2>&1"
	listCommand  = "ss -H -tulpn"
)

func init() { _ = plugin.Register(New()) }

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Listener is one listening socket row as printed by ss.
type Listener struct {
	Protocol string `json:"protocol"` // tcp, tcp6, udp, udp6 (as printed by ss)
	State    string `json:"state"`    // LISTEN for TCP, UNCONN for UDP
	Address  string `json:"address"`  // brackets stripped: 0.0.0.0, 127.0.0.1, ::, ::1, 127.0.0.53%lo
	Port     int    `json:"port"`
	Process  string `json:"process,omitempty"` // first users:(("name",pid=N,fd=N)) entry
	PID      int    `json:"pid,omitempty"`
	Exposed  bool   `json:"exposed"` // true when not loopback (wildcard or a specific non-loopback address)
}

// Summary aggregates the kept listener rows.
type Summary struct {
	Total    int `json:"total"`
	TCP      int `json:"tcp"`
	UDP      int `json:"udp"`
	Exposed  int `json:"exposed"`
	Loopback int `json:"loopback"`
}

// State is the structured payload returned by Read.
type State struct {
	Source    string     `json:"source"`    // "ss"
	Listeners []Listener `json:"listeners"` // always [], never null
	Summary   Summary    `json:"summary"`
	Warnings  []string   `json:"warnings,omitempty"`
}

// Plugin implements the read-only listening-socket inventory.
type Plugin struct{}

// New returns a new listeners plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the listening-socket inventory.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindNetwork,
		Name:        "listeners",
		Label:       "Listening Sockets",
		Icon:        "dns",
		Order:       18,
		Description: "Listening TCP/UDP sockets with address, port, owning process and external exposure",
	}
}

// Compatible reports whether the host can expose `ss`. Windows and
// router/switch hosts use other transports, so they are excluded; Probe
// decides real availability on everything else.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: iproute2 is baseline on Linux, so no host
// package is installed and nothing is written. A host without ss is a clean
// UNAVAILABLE from Probe.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule returns the standard network-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindNetwork)
}

// CollectionSchema documents the v2 payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "listeners",
		Description: p.Meta().Description,
	}
}

// Probe checks that `ss` exists. It never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, probeCommand); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("ss command not available: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "iproute2 ss"}, nil
}

// Read collects the listening sockets. A command failure is a warning with an
// empty payload; only context cancellation or deadline expiry is an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{Source: "ss", Listeners: []Listener{}}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	out, err := r.RunCommand(ctx, listCommand)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		state.Warnings = append(state.Warnings, fmt.Sprintf("%s failed: %v", listCommand, err))
		return state, nil
	}

	state.Listeners, state.Warnings = parseListeners(out)
	state.Summary = summarize(state.Listeners)
	return state, nil
}
