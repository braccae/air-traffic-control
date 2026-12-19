// Package agent is ATC's opt-in agent connection provider. Hosts configured
// for it are reached through a reverse mTLS gRPC session opened by the
// atc-agent daemon instead of over SSH. SSH remains the default transport;
// this plugin only serves hosts that explicitly select it.
package agent

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"air-traffic-control/backend/pkg/agent"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the registry identifier of the agent connection plugin.
const PluginID = "connection/agent"

// SettingsPageID is the settings page route slug.
const SettingsPageID = PluginID

// Host override keys understood by the plugin.
const (
	// OverrideConnection lets a node select the agent transport.
	OverrideConnection = "connection"
	// OverrideAgentManaged marks a node as agent-managed without changing
	// its connection plugin ID (useful for transitional inventories).
	OverrideAgentManaged = "agent_managed"
	// OverrideAgentHostID maps a node to a different enrolled agent host ID.
	OverrideAgentHostID = "agent_host_id"
)

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.Dialer                      = (*Plugin)(nil)
	_ plugin.Reader                      = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin        = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Session is the subset of an agent session the connection plugin needs. It
// is satisfied by *agent.Session and lets tests supply their own.
type Session interface {
	RunCommand(ctx context.Context, cmd string) (string, error)
	ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error)
	WriteFile(ctx context.Context, path string, content []byte, mode os.FileMode, createDirs bool) (int64, error)
	Info() agent.SessionInfo
}

// SessionSource resolves the live session for a host.
type SessionSource interface {
	Session(hostID string) (Session, bool)
}

// defaultSessionSource reads the process-wide agent server installed at
// daemon startup.
type defaultSessionSource struct{}

func (defaultSessionSource) Session(hostID string) (Session, bool) {
	server := agent.DefaultServer()
	if server == nil {
		return nil, false
	}
	session, ok := server.Registry().Get(hostID)
	if !ok {
		return nil, false
	}
	return session, true
}

// Plugin implements the agent connection provider.
type Plugin struct {
	sessions SessionSource
}

// New returns the agent connection plugin wired to the process-wide server.
func New() *Plugin {
	return &Plugin{sessions: defaultSessionSource{}}
}

// NewWithSessionSource returns a plugin backed by an explicit session source.
// It is used by tests and by callers embedding the plugin outside the daemon.
func NewWithSessionSource(source SessionSource) *Plugin {
	if source == nil {
		source = defaultSessionSource{}
	}
	return &Plugin{sessions: source}
}

// Meta returns plugin metadata.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindConnection,
		Name:        "agent",
		Label:       "ATC Agent (reverse gRPC)",
		Icon:        "hub",
		Description: "Opt-in reverse mTLS gRPC transport for hosts where SSH is unwanted; the agent dials out to ATC so the host needs no inbound port",
		Order:       15,
	}
}

// Compatible reports whether the host explicitly opted into the agent
// transport. It never claims a host by address: SSH stays the default.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	if h.ActiveConnection == PluginID {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(h.Overrides[OverrideConnection]), PluginID) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(h.Overrides[OverrideAgentManaged]), "true")
}

// Requirements returns dependencies. The agent binary is installed and
// enrolled by the operator, not by a package-manager task, so there are no
// host package requirements.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule returns the standard connection polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "connection",
		Description: p.Meta().Description,
	}
}

// resolveHostID maps a node to its enrolled agent host ID.
func resolveHostID(h plugin.HostFacts) string {
	if id := strings.TrimSpace(h.Overrides[OverrideAgentHostID]); id != "" {
		return id
	}
	return strings.TrimSpace(h.NodeID)
}

// NewRunner returns a runner backed by the host's live agent session. It
// fails loudly instead of falling back to SSH when the host is agent-managed
// but the agent is not connected.
func (p *Plugin) NewRunner(h plugin.HostFacts) (plugin.Runner, error) {
	hostID := resolveHostID(h)
	if hostID == "" {
		return nil, fmt.Errorf("connection/agent: host has no node ID or %s override", OverrideAgentHostID)
	}
	if _, ok := p.sessions.Session(hostID); !ok {
		return nil, fmt.Errorf("connection/agent: no live agent session for host %q (is atc-agent running and enrolled?)", hostID)
	}
	return &Runner{source: p.sessions, hostID: hostID}, nil
}

// Runner executes commands through an agent session.
type Runner struct {
	source SessionSource
	hostID string
}

// RunCommand executes a command on the agent-managed host.
func (r *Runner) RunCommand(ctx context.Context, cmd string) (string, error) {
	session, ok := r.source.Session(r.hostID)
	if !ok {
		return "", fmt.Errorf("%w: %s", agent.ErrHostNotFound, r.hostID)
	}
	return session.RunCommand(ctx, cmd)
}

// Probe reports agent session availability without fabricating success.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	hostID := resolveHostID(h)
	session, ok := p.sessions.Session(hostID)
	if !ok {
		return plugin.Detection{
			Detected: false,
			Status:   "OFFLINE",
			Error:    fmt.Sprintf("no live agent session for host %q", hostID),
		}, nil
	}
	info := session.Info()
	details := fmt.Sprintf("agent %s connected since %s", info.AgentVersion, info.ConnectedAt.UTC().Format("2006-01-02T15:04:05Z"))
	if info.WireGuardAddress != "" {
		details += " over wg " + info.WireGuardAddress
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: details}, nil
}

// Read returns the live agent session state for the host.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	hostID := resolveHostID(h)
	session, ok := p.sessions.Session(hostID)
	if !ok {
		return nil, fmt.Errorf("connection/agent: no live agent session for host %q", hostID)
	}
	info := session.Info()
	connection := map[string]any{
		"plugin":              PluginID,
		"transport":           "agent",
		"hostId":              info.HostID,
		"sessionId":           info.ID,
		"agentVersion":        info.AgentVersion,
		"platform":            info.Platform,
		"capabilities":        info.Capabilities,
		"wireguardAddress":    info.WireGuardAddress,
		"connectedAt":         info.ConnectedAt,
		"lastHeartbeat":       info.LastHeartbeat,
		"certificateSerial":   info.CertificateSerial,
		"certificateNotAfter": info.CertificateNotAfter,
		"remoteAddr":          info.RemoteAddr,
		"status":              "ONLINE",
	}
	return map[string]any{
		"connection": connection,
		"plugin":     PluginID,
		"transport":  "agent",
		"hostId":     info.HostID,
		"status":     "ONLINE",
	}, nil
}

// Dial is not supported over the agent stream: the protocol has no port
// forwarding, so callers must use the command runner instead of a raw socket.
func (p *Plugin) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	return nil, fmt.Errorf("connection/agent does not provide raw dialing to %s (%s); use its command runner", address, network)
}
