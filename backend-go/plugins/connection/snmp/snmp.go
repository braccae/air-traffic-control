// Package snmp is the compile-time `connection/snmp` plugin: it marks a node as
// a network appliance managed over SNMP instead of SSH and performs real,
// read-only SNMP probes against the device.
//
// Network devices are not SSH hosts. They have no shell, no package manager and
// no Ansible queue, so the runner this connection returns exists only to
// satisfy the transport contract: every RunCommand fails with an explicit
// explanation instead of pretending to execute. Device state is read through
// the network/snmp plugin, which speaks SNMP over UDP directly from the daemon.
//
// Secret policy: v2c communities and USM passphrases are referenced by vault
// variable name (or process environment) and are always masked in output - see
// pkg/snmpclient.
package snmp

import (
	"context"
	"fmt"
	"net"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/snmpclient"
)

// PluginID is the registry identifier of the SNMP connection plugin.
const PluginID = "connection/snmp"

var (
	_ plugin.Plugin = (*Plugin)(nil)
	_ plugin.Dialer = (*Plugin)(nil)
	_ plugin.Reader = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements the SNMP transport marker, a read-only SNMP probe and a
// UDP dialer.
type Plugin struct {
	// openSession is a test seam around snmpclient.Open.
	openSession func(ctx context.Context, cfg snmpclient.Config) (snmpclient.Client, error)
	// secretLookup is a test seam around the vault resolver.
	secretLookup snmpclient.SecretLookup
}

// New returns an SNMP connection plugin wired to the real SNMP client.
func New() *Plugin {
	return &Plugin{
		openSession: func(ctx context.Context, cfg snmpclient.Config) (snmpclient.Client, error) {
			return snmpclient.Open(ctx, cfg)
		},
	}
}

// Meta returns metadata for the SNMP connection plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindConnection,
		Name:        "snmp",
		Label:       "SNMP (v2c / v3 USM)",
		Icon:        "settings_ethernet",
		Description: "Read-only SNMP transport for switches, APs and routers: no shell, no Ansible queue; device state is polled over UDP",
		Order:       5,
	}
}

// Compatible reports whether the node is an SNMP appliance. It only claims a
// router/switch when no other connection is explicitly pinned, so an SSH-managed
// appliance keeps its SSH transport.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	if h.ActiveConnection == PluginID {
		return true
	}
	if h.ActiveConnection != "" {
		return false
	}
	return h.OSFamily == "router_switch"
}

// Requirements returns no host packages: all SNMP code runs in the daemon.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// Probe resolves the SNMP configuration and performs one real GET against the
// device's system group.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	cfg, err := snmpclient.ResolveConfig(ctx, h, p.secretLookup)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: err.Error()}, nil
	}
	client, err := p.openSession(ctx, cfg)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNREACHABLE", Error: err.Error()}, nil
	}
	defer client.Close()

	pdus, err := client.Get([]string{"1.3.6.1.2.1.1.1.0"})
	if err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNREACHABLE",
			Error:    fmt.Sprintf("SNMP get %s:%d: %v", cfg.Host, cfg.Port, err),
		}, nil
	}
	descr := ""
	if len(pdus) > 0 {
		descr = snmpclient.StringValue(pdus[0].Value)
	}
	return plugin.Detection{
		Detected: true,
		Status:   "ONLINE",
		Details:  strings.TrimSpace(fmt.Sprintf("%s:%d v%s %s", cfg.Host, cfg.Port, cfg.Version, descr)),
	}, nil
}

// Read reports the masked SNMP configuration and the device identity fetched
// live over SNMP. It never returns secret material.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	cfg, err := snmpclient.ResolveConfig(ctx, h, p.secretLookup)
	if err != nil {
		return nil, err
	}
	client, err := p.openSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	pdus, err := client.Get([]string{
		"1.3.6.1.2.1.1.1.0", // sysDescr
		"1.3.6.1.2.1.1.3.0", // sysUpTime
		"1.3.6.1.2.1.1.5.0", // sysName
	})
	if err != nil {
		return nil, fmt.Errorf("SNMP read from %s:%d: %w", cfg.Host, cfg.Port, err)
	}
	byOID := make(map[string]snmpclient.PDU, len(pdus))
	for _, pdu := range pdus {
		byOID[pdu.OID] = pdu
	}
	uptimeTicks, _ := snmpclient.UintValue(byOID["1.3.6.1.2.1.1.3.0"].Value)

	return map[string]any{
		"connection": map[string]any{
			"plugin":    PluginID,
			"transport": "snmp",
			"host":      cfg.Host,
			"port":      cfg.Port,
			"version":   string(cfg.Version),
			"sysDescr":  snmpclient.StringValue(byOID["1.3.6.1.2.1.1.1.0"].Value),
			"sysName":   snmpclient.StringValue(byOID["1.3.6.1.2.1.1.5.0"].Value),
			"uptime":    uptimeTicks / 100,
			"config":    cfg.Masked(),
			"status":    "ONLINE",
		},
		"plugin":    PluginID,
		"transport": "snmp",
		"host":      cfg.Host,
		"port":      cfg.Port,
		"version":   string(cfg.Version),
		"config":    cfg.Masked(),
		"status":    "ONLINE",
	}, nil
}

// Dial satisfies plugin.Dialer with a plain UDP/TCP dial to the device route.
// SNMP itself uses UDP; the daemon must have an IP route to the appliance.
func (p *Plugin) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// NewRunner returns the SNMP runner. It never executes a shell command.
func (p *Plugin) NewRunner(h plugin.HostFacts) (plugin.Runner, error) {
	return &Runner{Facts: h}, nil
}

// Runner is the non-executing runner for SNMP appliances.
type Runner struct {
	Facts plugin.HostFacts
}

// RunCommand always fails: SNMP appliances do not expose a command transport.
func (r *Runner) RunCommand(_ context.Context, cmd string) (string, error) {
	host := ""
	if r != nil {
		host = strings.TrimSpace(r.Facts.HostRoute)
	}
	return "", fmt.Errorf(
		"SNMP device %q has no shell: command execution is unsupported over SNMP (requested %q); read device state in the SNMP device view",
		host, strings.TrimSpace(cmd))
}
