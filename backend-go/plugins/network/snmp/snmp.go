// Package snmp is the compile-time `network/snmp` plugin: it polls switches,
// access points and routers over SNMP v2c or v3 (USM), caches the result under
// the network TTL tier, and exposes a read-only device snapshot (identity,
// ports, counters, VLANs, LLDP neighbours, ARP and MAC tables).
//
// v1 is deliberately READ-ONLY on network devices: no SNMP SET action is
// declared. Network devices cannot run the Ansible mutation queue, so write
// support is a product decision that must be made with the coordinator, not
// invented by a plugin.
//
// Secrets: community strings and USM passphrases are resolved from Ansible
// Vault variable names or the process environment and are always masked in
// output (see pkg/snmpclient).
package snmp

import (
	"context"
	"fmt"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/snmpclient"
)

// PluginID is the registry identifier of the SNMP network-device plugin.
const PluginID = "network/snmp"

// Bounded polling windows: Probe must stay inside the cache manager's probe
// budget, Read bounds a whole multi-table walk.
const (
	probeTimeout = 5 * time.Second
	readTimeout  = 60 * time.Second
)

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements SNMP device polling.
type Plugin struct {
	// openSession is a test seam around snmpclient.Open.
	openSession func(ctx context.Context, cfg snmpclient.Config) (snmpclient.Client, error)
	// secretLookup is a test seam around the vault resolver.
	secretLookup snmpclient.SecretLookup
}

// New returns an SNMP device plugin wired to the real SNMP client.
func New() *Plugin {
	return &Plugin{
		openSession: func(ctx context.Context, cfg snmpclient.Config) (snmpclient.Client, error) {
			return snmpclient.Open(ctx, cfg)
		},
	}
}

// Meta returns metadata for the SNMP device plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindNetwork,
		Name:        "snmp",
		Label:       "SNMP Network Device",
		Icon:        "router",
		Description: "Read-only SNMP v2c/v3 polling for switches, APs and routers: identity, ports, counters, VLANs, LLDP neighbours, ARP and MAC tables",
		Order:       40,
	}
}

// Compatible reports whether the node is a network appliance polled over SNMP.
// SSH-managed Linux hosts are intentionally excluded.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	if h.ActiveConnection == "connection/snmp" {
		return true
	}
	return h.OSFamily == "router_switch"
}

// Requirements returns no host packages: the SNMP client runs in the daemon
// and network devices cannot install packages.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule is the network tier (30s interval and cache TTL), so
// device polls share the same TTL model as interface telemetry.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindNetwork)
}

// CollectionSchema documents the payload returned by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "device",
		Description: p.Meta().Description,
	}
}

// Probe resolves the SNMP credentials and performs one real GET of the device
// system group. The shell Runner is intentionally unused: SNMP devices are not
// SSH hosts.
func (p *Plugin) Probe(ctx context.Context, _ plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	cfg, err := snmpclient.ResolveConfig(ctx, h, p.secretLookup)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: err.Error()}, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	client, err := p.openSession(probeCtx, cfg)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNREACHABLE", Error: err.Error()}, nil
	}
	defer client.Close()

	pdus, err := client.Get([]string{OIDSysDescr, OIDSysName, OIDSysUpTime})
	if err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNREACHABLE",
			Error:    fmt.Sprintf("SNMP get %s:%d: %v", cfg.Host, cfg.Port, err),
		}, nil
	}

	byOID := make(map[string]snmpclient.PDU, len(pdus))
	for _, pdu := range pdus {
		byOID[pdu.OID] = pdu
	}
	name := snmpclient.StringValue(byOID[OIDSysName].Value)
	descr := snmpclient.StringValue(byOID[OIDSysDescr].Value)
	details := descr
	if name != "" {
		details = fmt.Sprintf("%s (%s)", name, descr)
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: details}, nil
}

// Read collects one read-only device snapshot. The shell Runner is unused for
// the same reason as in Probe; SNMP is spoken directly over UDP.
func (p *Plugin) Read(ctx context.Context, _ plugin.Runner, h plugin.HostFacts) (any, error) {
	cfg, err := snmpclient.ResolveConfig(ctx, h, p.secretLookup)
	if err != nil {
		return nil, err
	}

	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	client, err := p.openSession(readCtx, cfg)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	return Collect(client, cfg)
}
