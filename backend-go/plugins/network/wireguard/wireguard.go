// Package wireguard is the compile-time `network/wireguard` plugin: it inspects
// WireGuard interfaces, peers, handshakes and transfer counters over SSH, and
// compiles peer/interface mutations into declarative Ansible task steps that
// are staged through the mutation queue.
//
// Module policy (AGENTS.md §5): mutations are native-first. Package install,
// service bring-up/tear-down and config persistence use ansible.builtin
// modules; peer and listen-port changes use ansible.builtin.command because
// ansible-core ships no WireGuard module and `wg` is the only supported way to
// mutate a live kernel interface (community.general.nmcli only manages
// NetworkManager profiles, which wg-quick hosts do not have).
//
// Secret policy: a WireGuard private key or preshared key is never read into
// the plugin, never returned by Read, and never accepted as an action option.
// Keys for peers are public; private material stays in Ansible Vault or the
// operator's environment and is applied by provisioning the wg-quick config
// (see docs/wireguard.md).
package wireguard

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// SettingsPageID is the route slug of the datacenter-wide WireGuard settings page.
const SettingsPageID = "network/wireguard"

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.Reader                      = (*Plugin)(nil)
	_ plugin.Actor                       = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin        = (*Plugin)(nil)
	_ newapi.ManagementPlugin            = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
	_ newapi.ContextMenuProvider         = (*Plugin)(nil)
	_ newapi.TaskCompileProvider         = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements WireGuard tunnel inspection and declarative mutations.
type Plugin struct{}

func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          SettingsPageID,
		Kind:        plugin.KindNetwork,
		Name:        "wireguard",
		Label:       "WireGuard VPN",
		Icon:        "shield",
		Description: "WireGuard point-to-point links between managed hosts and Air Traffic Control (hub-and-spoke, ATC as one peer), with peers, handshakes, transfer counters and queued mutations",
		Order:       30,
	}
}

func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"dnf": {"wireguard-tools"},
			"apt": {"wireguard-tools"},
			"apk": {"wireguard-tools"},
		},
		ControllerCollections: []string{"ansible.builtin"},
	}
}

// CollectionSchedule returns the standard network polling and cache TTL schedule (30s).
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "interfaces",
		Description: p.Meta().Description,
	}
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

// CategorizedSettingsPage declares datacenter-wide WireGuard defaults.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(meta.ID, "WireGuard VPN Defaults").
		WithIcon(meta.Icon).
		WithCategory(string(meta.Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("Datacenter-wide WireGuard interface, ATC hub peer, handshake staleness and peer persistence defaults.").
		StringField("defaultInterface", "Default Interface", "wg0",
			settingsframework.WithDescription("Interface used when a WireGuard action omits one.")).
		StringField("atcPublicKey", "ATC Hub Public Key", "",
			settingsframework.WithPlaceholder("base64 public key of the ATC WireGuard peer"),
			settingsframework.WithDescription("Public key of the ATC hub peer used by Configure ATC Peer. Public keys are not secret.")).
		StringField("atcEndpoint", "ATC Hub Endpoint", "",
			settingsframework.WithPlaceholder("atc.example.ts.net:51820"),
			settingsframework.WithDescription("host:port of the ATC hub WireGuard listener for host-to-ATC links.")).
		StringField("atcAllowedIps", "ATC Hub Allowed IPs", "",
			settingsframework.WithPlaceholder("10.99.0.0/24"),
			settingsframework.WithDescription("Comma-separated CIDRs routed over the host-to-ATC link.")).
		IntField("defaultPersistentKeepalive", "Default Persistent Keepalive (s)", 25,
			settingsframework.WithMinMax(0, 65535),
			settingsframework.WithDescription("Keepalive applied by Add Peer when the action does not specify one. 0 leaves the peer's keepalive untouched.")).
		IntField("handshakeStaleMinutes", "Handshake Stale Threshold (min)", 180,
			settingsframework.WithMinMax(1, 10080),
			settingsframework.WithDescription("Peers whose latest handshake is older than this are flagged stale in the read payload.")).
		BoolField("persistPeerChanges", "Persist Peer Changes by Default", false,
			settingsframework.WithDescription("When enabled, peer mutations also run wg-quick save unless the action's save option overrides it.")).
		BuildCategorized()
}

func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

func settingsAdapter() *settingsframework.StoreAdapter {
	return settingsframework.NewStoreAdapter(nil)
}

func defaultInterfaceName() string {
	name := strings.TrimSpace(settingsAdapter().StringOrDefault(SettingsPageID, "defaultInterface", "wg0"))
	if name == "" {
		return "wg0"
	}
	return name
}

func defaultPersistentKeepalive() int {
	return settingsAdapter().IntOrDefault(SettingsPageID, "defaultPersistentKeepalive", 25)
}

func handshakeStaleAfter() time.Duration {
	minutes := settingsAdapter().IntOrDefault(SettingsPageID, "handshakeStaleMinutes", 180)
	if minutes <= 0 {
		return 0
	}
	return time.Duration(minutes) * time.Minute
}

func persistPeerChangesByDefault() bool {
	return settingsAdapter().BoolOrDefault(SettingsPageID, "persistPeerChanges", false)
}

// atcPeerDefaults returns the datacenter-wide ATC hub peer values used by
// configure_atc_peer: ATC is the single hub peer every managed host links to.
func atcPeerDefaults() (publicKey, endpoint, allowedIPs string) {
	adapter := settingsAdapter()
	return strings.TrimSpace(adapter.StringOrDefault(SettingsPageID, "atcPublicKey", "")),
		strings.TrimSpace(adapter.StringOrDefault(SettingsPageID, "atcEndpoint", "")),
		strings.TrimSpace(adapter.StringOrDefault(SettingsPageID, "atcAllowedIps", ""))
}

// ---------------------------------------------------------------------------
// Context menu
// ---------------------------------------------------------------------------

func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	meta := p.Meta()
	return newapi.NewContextMenuBuilder(meta.ID).
		WithTarget(newapi.TargetNetwork).
		WithGroup(string(meta.Kind)).
		AddAction("wg-add-peer", "Add Peer", "person_add", "add_peer", 10).
		AddAction("wg-configure-atc-peer", "Configure ATC Peer", "hub", "configure_atc_peer", 15).
		AddAction("wg-bring-up", "Bring Interface Up", "play_arrow", "bring_up", 20).
		AddAction("wg-bring-down", "Bring Interface Down", "stop", "bring_down", 30).
		AddAction("wg-save", "Save Configuration", "save", "save_config", 40).
		AddDangerAction("wg-remove-peer", "Remove Peer", "person_remove", "remove_peer",
			"Remove this WireGuard peer? Traffic to its allowed IPs stops immediately.", 90).
		Build()
}

// ---------------------------------------------------------------------------
// Probe & read
// ---------------------------------------------------------------------------

func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}

	binOut, err := r.RunCommand(ctx, "command -v wg")
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: fmt.Sprintf("wg lookup failed: %v", err)}, nil
	}
	if strings.TrimSpace(binOut) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "wg command not found (install wireguard-tools)",
		}, nil
	}

	namesOut, err := r.RunCommand(ctx, "wg show interfaces")
	if err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("wg show interfaces failed: %v", err),
		}, nil
	}
	names := strings.Fields(namesOut)
	return plugin.Detection{
		Detected: true,
		Status:   fmt.Sprintf("%d interface(s)", len(names)),
		Details:  "wireguard-tools active",
	}, nil
}

func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	out, err := r.RunCommand(ctx, "wg show all dump")
	if err != nil {
		return nil, fmt.Errorf("wg show all dump failed: %w", err)
	}

	if strings.TrimSpace(out) == "" {
		// Distinguish "no interfaces" from "interfaces exist but are not
		// readable" (wg without the needed privileges can print nothing).
		names, nerr := r.RunCommand(ctx, "wg show interfaces")
		if nerr != nil {
			return nil, fmt.Errorf("wg show interfaces failed: %w", nerr)
		}
		if listed := strings.TrimSpace(names); listed != "" {
			return nil, fmt.Errorf("wg show all dump returned no data for interfaces %q (insufficient privileges to read WireGuard state?)", listed)
		}
		return ReadResult{Interfaces: []InterfaceInfo{}}, nil
	}

	ifaces, err := ParseWgDump(out)
	if err != nil {
		return nil, err
	}
	AnnotateHandshakes(ifaces, time.Now(), handshakeStaleAfter())

	peerCount := 0
	for _, iface := range ifaces {
		peerCount += len(iface.Peers)
	}
	return ReadResult{
		Interfaces:     ifaces,
		InterfaceCount: len(ifaces),
		PeerCount:      peerCount,
	}, nil
}

// ---------------------------------------------------------------------------
// Actor & ManagementPlugin: declarative WireGuard mutations
// ---------------------------------------------------------------------------

const (
	methodSystemd = "systemd"
	methodWgQuick = "wg-quick"
)

// canonicalAction maps operator-facing aliases onto one canonical action name.
func canonicalAction(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "install", "install_tools":
		return "install_tools"
	case "up", "bring_up", "interface_up":
		return "bring_up"
	case "down", "bring_down", "interface_down":
		return "bring_down"
	case "add_peer", "peer_add":
		return "add_peer"
	case "set_peer", "update_peer", "peer", "peer_update":
		return "set_peer"
	case "remove_peer", "delete_peer", "peer_remove":
		return "remove_peer"
	case "set_listen_port", "listen_port":
		return "set_listen_port"
	case "save_config", "save":
		return "save_config"
	default:
		return strings.ToLower(strings.TrimSpace(action))
	}
}

// ManagementActions returns rich v2 action specifications for WireGuard mutations.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	iface := plugin.OptionSchema{
		Name:        "interface",
		Type:        "string",
		Required:    false,
		Description: "WireGuard interface (defaults to the datacenter default, wg0)",
	}
	save := plugin.OptionSchema{
		Name:        "save",
		Type:        "bool",
		Required:    false,
		Description: "Persist the live change with wg-quick save (defaults to the datacenter setting)",
	}
	method := plugin.OptionSchema{
		Name:        "method",
		Type:        "select",
		Enum:        []string{methodSystemd, methodWgQuick},
		Default:     methodSystemd,
		Description: "systemd manages wg-quick@<interface>; wg-quick runs the CLI directly on non-systemd hosts",
	}
	pubKey := plugin.OptionSchema{
		Name:        "publicKey",
		Type:        "string",
		Required:    true,
		Description: "Peer public key (32-byte base64, as shown by wg show)",
	}

	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "install_tools",
				Label:       "Install wireguard-tools",
				Description: "Install wg and wg-quick with the host package manager (ansible.builtin.package)",
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "bring_up",
				Label:       "Bring Interface Up",
				Description: "Start (and optionally enable at boot) wg-quick@<interface> via ansible.builtin.systemd_service, or run wg-quick up",
				Options: []plugin.OptionSchema{
					iface,
					method,
					{Name: "enable", Type: "bool", Required: false, Default: true, Description: "Enable the wg-quick unit at boot"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "bring_down",
				Label:       "Bring Interface Down",
				Description: "Stop wg-quick@<interface> via ansible.builtin.systemd_service, or run wg-quick down",
				Options: []plugin.OptionSchema{
					iface,
					method,
					{Name: "disable", Type: "bool", Required: false, Default: false, Description: "Also disable the wg-quick unit at boot"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Bringing this WireGuard interface down may disconnect this host from the network. Continue?",
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "add_peer",
				Label:       "Add Peer",
				Description: "Add or configure a peer on a live interface (wg set; no native Ansible module exists)",
				Options: []plugin.OptionSchema{
					iface,
					pubKey,
					{Name: "allowedIps", Type: "string", Required: true, Description: "Comma-separated CIDRs routed to the peer, e.g. 10.0.0.2/32,fd00::2/128"},
					{Name: "endpoint", Type: "string", Required: false, Description: "Optional host:port endpoint, e.g. vpn.example.net:51820"},
					{Name: "persistentKeepalive", Type: "int", Required: false, Description: "Keepalive seconds 0-65535 (0 disables; omitted uses the datacenter default)"},
					save,
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "configure_atc_peer",
				Label:       "Configure ATC Peer",
				Description: "Add or update this host's point-to-point peer to the ATC hub using the datacenter ATC settings (wg set; ATC is one peer in a hub-and-spoke topology)",
				Options: []plugin.OptionSchema{
					iface,
					{Name: "publicKey", Type: "string", Required: false, Description: "Override the configured ATC hub public key"},
					{Name: "endpoint", Type: "string", Required: false, Description: "Override the configured ATC hub host:port"},
					{Name: "allowedIps", Type: "string", Required: false, Description: "Override the configured CIDRs routed over the host-to-ATC link"},
					{Name: "persistentKeepalive", Type: "int", Required: false, Description: "Keepalive seconds 0-65535 (0 disables; omitted uses the datacenter default)"},
					save,
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "set_peer",
				Label:       "Set Peer Endpoint / Allowed IPs",
				Description: "Update an existing peer's allowed IPs, endpoint or keepalive (wg set; no native Ansible module exists)",
				Options: []plugin.OptionSchema{
					iface,
					pubKey,
					{Name: "allowedIps", Type: "string", Required: false, Description: "CIDRs to set (prefix + or - for incremental updates)"},
					{Name: "endpoint", Type: "string", Required: false, Description: "host:port endpoint"},
					{Name: "persistentKeepalive", Type: "int", Required: false, Description: "Keepalive seconds 0-65535 (0 disables)"},
					save,
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "remove_peer",
				Label:       "Remove Peer",
				Description: "Remove a peer from a live interface (wg set peer ... remove)",
				Options: []plugin.OptionSchema{
					iface,
					pubKey,
					save,
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Remove this WireGuard peer? Traffic to its allowed IPs stops immediately.",
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "set_listen_port",
				Label:       "Set Listen Port",
				Description: "Change the interface listen port (wg set listen-port)",
				Options: []plugin.OptionSchema{
					iface,
					{Name: "port", Type: "int", Required: true, Description: "UDP listen port 1-65535"},
					save,
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "save_config",
				Label:       "Save Configuration",
				Description: "Persist the live interface configuration to /etc/wireguard/<interface>.conf (wg-quick save)",
				Options:     []plugin.OptionSchema{iface},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
	}
}

// Actions enumerates the supported mutations, derived from ManagementActions().
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// ValidateAction validates options against the declared ManagementActionSpec
// and performs WireGuard-specific type, format and injection checks.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	norm := canonicalAction(action)
	for _, spec := range p.ManagementActions() {
		if spec.Name != norm {
			continue
		}
		if err := newapi.ValidateManagementOptions(spec, opts); err != nil {
			return err
		}
		switch norm {
		case "install_tools", "save_config":
			return nil
		case "bring_up", "bring_down":
			if _, err := resolveInterfaceName(opts); err != nil {
				return err
			}
			method := strings.ToLower(optString(opts, "method"))
			if method != "" && method != methodSystemd && method != methodWgQuick {
				return fmt.Errorf("invalid method %q: must be %q or %q", method, methodSystemd, methodWgQuick)
			}
			return nil
		case "configure_atc_peer":
			_, _, _, _, _, _, err := resolveATCPeer(opts)
			return err
		case "add_peer", "set_peer", "remove_peer":
			if _, err := resolveInterfaceName(opts); err != nil {
				return err
			}
			if err := validateWireGuardKey(optString(opts, "publicKey")); err != nil {
				return err
			}
			allowed := strings.TrimSpace(optString(opts, "allowedIps"))
			if norm == "add_peer" && allowed == "" {
				return fmt.Errorf("allowedIps is required for add_peer")
			}
			if allowed != "" {
				if _, err := normalizeAllowedIPs(allowed); err != nil {
					return err
				}
			}
			endpoint := strings.TrimSpace(optString(opts, "endpoint"))
			if endpoint != "" {
				if err := validateEndpoint(endpoint); err != nil {
					return err
				}
			}
			keepaliveSet := false
			keepaliveRaw, hasKeepalive := opts["persistentKeepalive"]
			if hasKeepalive && keepaliveRaw != nil && fmt.Sprint(keepaliveRaw) != "" {
				keepaliveSet = true
				keepalive, err := coerceInt(keepaliveRaw)
				if err != nil || keepalive < 0 || keepalive > 65535 {
					return fmt.Errorf("invalid persistentKeepalive %v: must be 0-65535", keepaliveRaw)
				}
			}
			if norm == "set_peer" && allowed == "" && endpoint == "" && !keepaliveSet {
				return fmt.Errorf("set_peer requires at least one of allowedIps, endpoint, or persistentKeepalive")
			}
			return nil
		case "set_listen_port":
			if _, err := resolveInterfaceName(opts); err != nil {
				return err
			}
			port, err := coerceInt(opts["port"])
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("invalid port %v: must be 1-65535", opts["port"])
			}
			return nil
		}
		return nil
	}
	return fmt.Errorf("unsupported wireguard action: %s", action)
}

// CompileTask adapts a typed v2 TaskRequest to the declarative compiler.
func (p *Plugin) CompileTask(ctx context.Context, h plugin.HostFacts, req newapi.TaskRequest) (plugin.TaskSpec, error) {
	action := strings.TrimSpace(req.Action)
	if action == "" && req.Params != nil {
		if a, ok := req.Params["action"].(string); ok {
			action = strings.TrimSpace(a)
		}
	}
	if action == "" {
		return plugin.TaskSpec{}, fmt.Errorf("action is required for plugin %s", p.Meta().ID)
	}
	return p.Compile(h, action, req.Params)
}

// Compile turns a validated action into a declarative Ansible TaskSpec.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}
	norm := canonicalAction(action)

	switch norm {
	case "install_tools":
		return plugin.TaskSpec{
			Name: "Install wireguard-tools",
			Steps: []plugin.TaskStep{{
				Name:   "Ensure wireguard-tools is installed",
				Module: "ansible.builtin.package",
				Params: map[string]any{"name": "wireguard-tools", "state": "present"},
			}},
		}, nil

	case "bring_up", "bring_down":
		iface, err := resolveInterfaceName(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		method := strings.ToLower(optString(opts, "method"))
		if method == "" {
			method = methodSystemd
		}
		up := norm == "bring_up"
		if method == methodWgQuick {
			sub := "up"
			verb := "up"
			if !up {
				sub, verb = "down", "down"
			}
			return plugin.TaskSpec{
				Name: fmt.Sprintf("Bring WireGuard interface %s %s with wg-quick", iface, verb),
				Steps: []plugin.TaskStep{{
					Name:   fmt.Sprintf("wg-quick %s %s", sub, iface),
					Module: "ansible.builtin.command",
					Params: map[string]any{"argv": []string{"wg-quick", sub, iface}},
				}},
			}, nil
		}

		unit := "wg-quick@" + iface
		params := map[string]any{"name": unit}
		if up {
			params["state"] = "started"
			params["enabled"] = coerceBoolDefault(opts["enable"], true)
		} else {
			params["state"] = "stopped"
			if coerceBoolDefault(opts["disable"], false) {
				params["enabled"] = false
			}
		}
		verb := "Start"
		if !up {
			verb = "Stop"
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Bring WireGuard interface %s %s", iface, strings.ToLower(verb)),
			Steps: []plugin.TaskStep{{
				Name:   fmt.Sprintf("%s %s", verb, unit),
				Module: "ansible.builtin.systemd_service",
				Params: params,
			}},
		}, nil

	case "configure_atc_peer":
		iface, pubKey, endpoint, allowed, keepalive, keepaliveSet, err := resolveATCPeer(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		argv := []string{"wg", "set", iface, "peer", pubKey, "allowed-ips", allowed}
		if endpoint != "" {
			argv = append(argv, "endpoint", endpoint)
		}
		if keepaliveSet {
			argv = append(argv, "persistent-keepalive", strconv.Itoa(keepalive))
		}
		steps := []plugin.TaskStep{{
			Name:   strings.Join(argv, " "),
			Module: "ansible.builtin.command",
			Params: map[string]any{"argv": argv},
		}}
		if resolveSave(opts) {
			steps = append(steps, saveConfigStep(iface))
		}
		return plugin.TaskSpec{
			Name:  fmt.Sprintf("Configure ATC WireGuard peer on %s", iface),
			Steps: steps,
		}, nil

	case "add_peer", "set_peer", "remove_peer":
		iface, err := resolveInterfaceName(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		pubKey := strings.TrimSpace(optString(opts, "publicKey"))
		argv := []string{"wg", "set", iface, "peer", pubKey}

		title := fmt.Sprintf("Configure WireGuard peer on %s", iface)
		switch norm {
		case "remove_peer":
			argv = append(argv, "remove")
			title = fmt.Sprintf("Remove WireGuard peer from %s", iface)
		default:
			if raw := strings.TrimSpace(optString(opts, "allowedIps")); raw != "" {
				allowed, err := normalizeAllowedIPs(raw)
				if err != nil {
					return plugin.TaskSpec{}, err
				}
				argv = append(argv, "allowed-ips", allowed)
			}
			if endpoint := strings.TrimSpace(optString(opts, "endpoint")); endpoint != "" {
				if err := validateEndpoint(endpoint); err != nil {
					return plugin.TaskSpec{}, err
				}
				argv = append(argv, "endpoint", endpoint)
			}
			keepalive, ok, err := resolveKeepalive(opts, norm == "add_peer")
			if err != nil {
				return plugin.TaskSpec{}, err
			}
			if ok {
				argv = append(argv, "persistent-keepalive", strconv.Itoa(keepalive))
			}
			title = fmt.Sprintf("Configure WireGuard peer on %s", iface)
		}

		steps := []plugin.TaskStep{{
			Name:   strings.Join(argv, " "),
			Module: "ansible.builtin.command",
			Params: map[string]any{"argv": argv},
		}}
		if resolveSave(opts) {
			steps = append(steps, saveConfigStep(iface))
		}
		return plugin.TaskSpec{Name: title, Steps: steps}, nil

	case "set_listen_port":
		iface, err := resolveInterfaceName(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		port, err := coerceInt(opts["port"])
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		steps := []plugin.TaskStep{{
			Name:   fmt.Sprintf("Set listen port %d on %s", port, iface),
			Module: "ansible.builtin.command",
			Params: map[string]any{"argv": []string{"wg", "set", iface, "listen-port", strconv.Itoa(port)}},
		}}
		if resolveSave(opts) {
			steps = append(steps, saveConfigStep(iface))
		}
		return plugin.TaskSpec{
			Name:  fmt.Sprintf("Set WireGuard listen port on %s", iface),
			Steps: steps,
		}, nil

	case "save_config":
		iface, err := resolveInterfaceName(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		return plugin.TaskSpec{
			Name:  fmt.Sprintf("Save WireGuard configuration for %s", iface),
			Steps: []plugin.TaskStep{saveConfigStep(iface)},
		}, nil
	}

	return plugin.TaskSpec{}, fmt.Errorf("unsupported wireguard action: %s", action)
}

func saveConfigStep(iface string) plugin.TaskStep {
	return plugin.TaskStep{
		Name:   fmt.Sprintf("Persist WireGuard configuration for %s", iface),
		Module: "ansible.builtin.command",
		Params: map[string]any{"argv": []string{"wg-quick", "save", iface}},
	}
}

// resolveInterfaceName returns the requested interface or the datacenter
// default, validated as a real Linux interface name.
func resolveInterfaceName(opts map[string]any) (string, error) {
	name := strings.TrimSpace(optString(opts, "interface"))
	if name == "" {
		name = defaultInterfaceName()
	}
	if err := validateInterfaceName(name); err != nil {
		return "", err
	}
	return name, nil
}

// resolveKeepalive returns the requested keepalive. For add_peer an omitted
// option falls back to the datacenter default; for set_peer an omitted option
// means "leave the peer's keepalive unchanged". ok is false when no keepalive
// argument should be sent.
func resolveKeepalive(opts map[string]any, applyDefault bool) (int, bool, error) {
	if raw, exists := opts["persistentKeepalive"]; exists && raw != nil && fmt.Sprint(raw) != "" {
		n, err := coerceInt(raw)
		if err != nil {
			return 0, false, fmt.Errorf("invalid persistentKeepalive %v", raw)
		}
		return n, true, nil
	}
	if applyDefault {
		if n := defaultPersistentKeepalive(); n > 0 {
			return n, true, nil
		}
	}
	return 0, false, nil
}

// resolveATCPeer resolves configure_atc_peer options against the datacenter
// ATC hub settings and validates the resulting peer configuration. ATC is the
// single hub peer each managed host links to, so the link is point-to-point.
func resolveATCPeer(opts map[string]any) (iface, publicKey, endpoint, allowedIPs string, keepalive int, keepaliveSet bool, err error) {
	iface, err = resolveInterfaceName(opts)
	if err != nil {
		return
	}

	defaultPub, defaultEndpoint, defaultAllowed := atcPeerDefaults()
	publicKey = strings.TrimSpace(optString(opts, "publicKey"))
	if publicKey == "" {
		publicKey = defaultPub
	}
	endpoint = strings.TrimSpace(optString(opts, "endpoint"))
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	allowedIPs = strings.TrimSpace(optString(opts, "allowedIps"))
	if allowedIPs == "" {
		allowedIPs = defaultAllowed
	}

	if publicKey == "" {
		err = fmt.Errorf("ATC hub public key is not configured: set atcPublicKey in Datacenter Settings (WireGuard VPN Defaults) or pass publicKey")
		return
	}
	if err = validateWireGuardKey(publicKey); err != nil {
		return
	}
	if allowedIPs == "" {
		err = fmt.Errorf("ATC hub allowed IPs are not configured: set atcAllowedIps in Datacenter Settings (WireGuard VPN Defaults) or pass allowedIps")
		return
	}
	if _, err = normalizeAllowedIPs(allowedIPs); err != nil {
		return
	}
	if endpoint != "" {
		if err = validateEndpoint(endpoint); err != nil {
			return
		}
	}
	keepalive, keepaliveSet, err = resolveKeepalive(opts, true)
	return
}

// resolveSave applies the explicit save option, else the datacenter default.
func resolveSave(opts map[string]any) bool {
	if raw, exists := opts["save"]; exists && raw != nil && fmt.Sprint(raw) != "" {
		return coerceBoolDefault(raw, false)
	}
	return persistPeerChangesByDefault()
}

// ---------------------------------------------------------------------------
// Option coercion helpers
// ---------------------------------------------------------------------------

func optString(opts map[string]any, key string) string {
	if opts == nil {
		return ""
	}
	raw, ok := opts[key]
	if !ok || raw == nil {
		return ""
	}
	s, _ := raw.(string)
	return s
}

func coerceInt(raw any) (int, error) {
	switch v := raw.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("not an integer: %v", raw)
		}
		return int(v), nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("not an integer: %q", v)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("not an integer: %v", raw)
	}
}

func coerceBoolDefault(raw any, def bool) bool {
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "yes", "1", "on":
			return true
		case "false", "no", "0", "off":
			return false
		}
	case float64:
		return v != 0
	case int:
		return v != 0
	}
	return def
}
