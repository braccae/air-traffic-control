package cloudflaremesh

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// shortenService strips a redundant ".service" suffix for display only.
func shortenService(name string) string {
	return strings.TrimSuffix(name, ".service")
}

// opt builds a required/optional option schema.
func opt(name, typ string, required bool, description string) plugin.OptionSchema {
	return plugin.OptionSchema{Name: name, Type: typ, Required: required, Description: description}
}

// optDefault builds an option with a default value.
func optDefault(name, typ string, def any, description string) plugin.OptionSchema {
	return plugin.OptionSchema{Name: name, Type: typ, Default: def, Description: description}
}

// optEnum builds an enumerated option.
func optEnum(name, def string, enum []string, description string) plugin.OptionSchema {
	return plugin.OptionSchema{Name: name, Type: "select", Default: def, Enum: enum, Description: description}
}

// ManagementActions returns the rich v2 action specifications for Mesh client
// lifecycle, node management and route management.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	hostKinds := []plugin.Kind{plugin.KindConnection, plugin.KindNetwork}
	apiKinds := []plugin.Kind{plugin.KindConnection}

	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "verify_connection",
				Label:       "Verify Mesh Connection",
				Description: "Run warp-cli status on the target host and report the Cloudflare One Client state",
				Options:     []plugin.OptionSchema{},
			},
			Category:         newapi.ActionCategoryDiagnostic,
			Idempotent:       true,
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "enroll",
				Label:       "Enroll Host in Mesh",
				Description: "Install cloudflare-mesh (optional), register this host as a Mesh node with the connector token, and connect it",
				Options: []plugin.OptionSchema{
					optDefault("install", "bool", true, "Install the cloudflare-mesh package and start warp-svc first"),
					optDefault("connect", "bool", true, "Connect the node after registration"),
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "leave",
				Label:       "Leave Mesh",
				Description: "Disconnect this host and delete its Cloudflare One Client registration (optionally remove the package)",
				Options: []plugin.OptionSchema{
					optDefault("removeClient", "bool", false, "Also stop warp-svc and uninstall cloudflare-mesh"),
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "This deletes the host's Mesh registration. The node keeps its API identity until it is deleted separately.",
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "connect",
				Label:       "Connect Mesh Node",
				Description: "Connect the Cloudflare One Client (warp-cli connect)",
				Options:     []plugin.OptionSchema{},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "disconnect",
				Label:       "Disconnect Mesh Node",
				Description: "Disconnect the Cloudflare One Client without deleting its registration",
				Options:     []plugin.OptionSchema{},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "restart_client",
				Label:       "Restart Mesh Client",
				Description: "Restart the warp-svc systemd service on the target host",
				Options: []plugin.OptionSchema{
					optDefault("service", "string", "warp-svc.service", "Systemd unit for the Cloudflare One Client daemon"),
				},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       true,
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "enable_ip_forwarding",
				Label:       "Enable IP Forwarding",
				Description: "Persist IPv4/IPv6 forwarding required for CIDR routes advertised by this Mesh node",
				Options:     []plugin.OptionSchema{},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: hostKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "node_create",
				Label:       "Create Mesh Node",
				Description: "Create a Mesh node identity in the Cloudflare account (controller-side API call)",
				Options: []plugin.OptionSchema{
					opt("name", "string", true, "Node name, e.g. web-server"),
					optDefault("ha", "bool", false, "Create the node for high availability (multiple replicas)"),
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       false,
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "node_rename",
				Label:       "Rename Mesh Node",
				Description: "Rename an existing Mesh node in the Cloudflare account",
				Options: []plugin.OptionSchema{
					opt("nodeId", "string", true, "Mesh node UUID"),
					opt("name", "string", true, "New node name"),
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "node_delete",
				Label:       "Delete Mesh Node",
				Description: "Delete a Mesh node identity from the Cloudflare account (replicas must be deregistered first)",
				Options: []plugin.OptionSchema{
					opt("nodeId", "string", true, "Mesh node UUID"),
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "Deleting the Mesh node removes its routes and identity from the Cloudflare account.",
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "node_failover",
				Label:       "Fail Over Mesh Node",
				Description: "Promote a replica to active for a highly available Mesh node",
				Options: []plugin.OptionSchema{
					opt("nodeId", "string", true, "Mesh node UUID"),
					opt("clientId", "string", true, "Connector (replica) UUID to promote"),
				},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       true,
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "route_create",
				Label:       "Create CIDR Route",
				Description: "Advertise a CIDR through a Mesh node",
				Options: []plugin.OptionSchema{
					opt("nodeId", "string", true, "Mesh node UUID that serves the route"),
					opt("network", "string", true, "CIDR to advertise, e.g. 10.0.0.0/24"),
					opt("comment", "string", false, "Optional route description"),
					opt("virtualNetworkId", "string", false, "Optional virtual network UUID (defaults to the account's default network)"),
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       false,
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "route_update",
				Label:       "Update CIDR Route",
				Description: "Update a CIDR route's network, description or virtual network",
				Options: []plugin.OptionSchema{
					opt("routeId", "string", true, "Route UUID"),
					opt("network", "string", false, "New CIDR"),
					opt("comment", "string", false, "New route description"),
					opt("virtualNetworkId", "string", false, "New virtual network UUID"),
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "route_delete",
				Label:       "Delete CIDR Route",
				Description: "Remove a CIDR route from the Cloudflare account",
				Options: []plugin.OptionSchema{
					opt("routeId", "string", true, "Route UUID"),
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "Deleting the route removes reachability for its CIDR.",
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "hostname_route_create",
				Label:       "Create Hostname Route",
				Description: "Attract a private or public hostname to a Mesh node",
				Options: []plugin.OptionSchema{
					opt("nodeId", "string", true, "Mesh node UUID that serves the route"),
					opt("hostname", "string", true, "Hostname to route, e.g. wiki.internal.local"),
					optEnum("matchType", "suffix", []string{"suffix", "exact"}, "suffix covers the hostname and subdomains; exact covers only the hostname"),
					opt("comment", "string", false, "Optional route description"),
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       false,
			InvalidatesKinds: apiKinds,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "hostname_route_delete",
				Label:       "Delete Hostname Route",
				Description: "Remove a hostname route from the Cloudflare account",
				Options: []plugin.OptionSchema{
					opt("routeId", "string", true, "Hostname route UUID"),
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "Deleting the hostname route removes reachability for that hostname.",
			InvalidatesKinds: apiKinds,
		},
	}
}

// Actions derives the legacy plugin.ActionSpec list from ManagementActions so
// /api/plugins and POST .../actions/:action see the same surface.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// ContextMenuEntries exposes the most common Mesh operations on node menus.
func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	meta := p.Meta()
	return newapi.NewContextMenuBuilder(meta.ID).
		WithTarget(newapi.TargetNode).
		WithGroup(string(meta.Kind)).
		AddAction("verify_connection", "Verify Mesh Connection", "network_check", "verify_connection", 10).
		AddAction("connect", "Connect Mesh Node", "link", "connect", 20).
		AddAction("disconnect", "Disconnect Mesh Node", "link_off", "disconnect", 30).
		AddAction("restart_client", "Restart Mesh Client", "restart_alt", "restart_client", 40).
		Build()
}

// ValidateAction validates options against the declared ManagementActionSpec
// and the action's own format rules.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	norm := strings.ToLower(strings.TrimSpace(action))
	var spec *newapi.ManagementActionSpec
	for _, candidate := range p.ManagementActions() {
		if strings.EqualFold(candidate.Name, norm) {
			copy := candidate
			spec = &copy
			break
		}
	}
	if spec == nil {
		return fmt.Errorf("unsupported cloudflare mesh action: %s", action)
	}
	if err := newapi.ValidateManagementOptions(*spec, opts); err != nil {
		return err
	}
	return validateActionOptions(norm, opts)
}

// validateIdentifier guards values interpolated into API URLs and command lines.
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

func validateIdentifier(field, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if len(value) > 128 || !identifierPattern.MatchString(value) {
		return fmt.Errorf("%s %q contains unsupported characters", field, value)
	}
	return nil
}

func validateCIDR(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", field)
	}
	if _, _, err := net.ParseCIDR(strings.TrimSpace(value)); err != nil {
		return fmt.Errorf("%s %q is not a valid CIDR: %v", field, value, err)
	}
	return nil
}

var hostnamePattern = regexp.MustCompile(`^(\*\.)?[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

func validateHostname(field, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if len(value) > 255 || !hostnamePattern.MatchString(value) {
		return fmt.Errorf("%s %q is not a valid hostname", field, value)
	}
	return nil
}

func validateNodeName(field, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if len(value) > 100 || strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("%s must be at most 100 characters without control characters", field)
	}
	return nil
}

func validateServiceName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("service is required")
	}
	if strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t\r\n;|&$`") {
		return fmt.Errorf("service %q is not a valid unit name", name)
	}
	return nil
}

// validateActionOptions applies per-action format checks after the schema check.
func validateActionOptions(action string, opts map[string]any) error {
	if opts == nil {
		opts = map[string]any{}
	}
	switch action {
	case "restart_client":
		return validateServiceName(optString(opts, "service", "warp-svc.service"))
	case "node_create":
		return validateNodeName("name", optString(opts, "name", ""))
	case "node_rename":
		if err := validateIdentifier("nodeId", optString(opts, "nodeId", "")); err != nil {
			return err
		}
		return validateNodeName("name", optString(opts, "name", ""))
	case "node_delete":
		return validateIdentifier("nodeId", optString(opts, "nodeId", ""))
	case "node_failover":
		if err := validateIdentifier("nodeId", optString(opts, "nodeId", "")); err != nil {
			return err
		}
		return validateIdentifier("clientId", optString(opts, "clientId", ""))
	case "route_create":
		if err := validateIdentifier("nodeId", optString(opts, "nodeId", "")); err != nil {
			return err
		}
		if err := validateCIDR("network", optString(opts, "network", "")); err != nil {
			return err
		}
		return validateOptionalIdentifier("virtualNetworkId", opts)
	case "route_update":
		if err := validateIdentifier("routeId", optString(opts, "routeId", "")); err != nil {
			return err
		}
		network := optString(opts, "network", "")
		if network != "" {
			if err := validateCIDR("network", network); err != nil {
				return err
			}
		}
		if network == "" && optString(opts, "comment", "") == "" && optString(opts, "virtualNetworkId", "") == "" {
			return fmt.Errorf("route_update needs at least one of network, comment or virtualNetworkId")
		}
		return validateOptionalIdentifier("virtualNetworkId", opts)
	case "route_delete", "hostname_route_delete":
		return validateIdentifier("routeId", optString(opts, "routeId", ""))
	case "hostname_route_create":
		if err := validateIdentifier("nodeId", optString(opts, "nodeId", "")); err != nil {
			return err
		}
		return validateHostname("hostname", optString(opts, "hostname", ""))
	}
	return nil
}

func validateOptionalIdentifier(field string, opts map[string]any) error {
	value := optString(opts, field, "")
	if value == "" {
		return nil
	}
	return validateIdentifier(field, value)
}

// CompileTask adapts a typed v2 TaskRequest to Compile.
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

// Compile turns a Cloudflare Mesh management action into a declarative Ansible
// TaskSpec. Host steps use native modules where they exist; Cloudflare API
// steps run controller-side (delegate_to localhost) through ansible.builtin.uri
// and read the API token from the daemon environment so it is never persisted.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}
	cfg := p.effectiveSettings(h)

	switch norm := strings.ToLower(strings.TrimSpace(action)); norm {
	case "verify_connection":
		return plugin.TaskSpec{
			Name:  "Verify Cloudflare Mesh connection",
			Steps: []plugin.TaskStep{commandStep("Report Cloudflare One Client status", "warp-cli", "--accept-tos", "status")},
		}, nil

	case "enroll":
		return compileEnroll(opts), nil

	case "leave":
		return compileLeave(opts), nil

	case "connect":
		return plugin.TaskSpec{
			Name:  "Connect Cloudflare Mesh node",
			Steps: []plugin.TaskStep{commandStep("Connect the Cloudflare One Client", "warp-cli", "--accept-tos", "connect")},
		}, nil

	case "disconnect":
		return plugin.TaskSpec{
			Name:  "Disconnect Cloudflare Mesh node",
			Steps: []plugin.TaskStep{commandStep("Disconnect the Cloudflare One Client", "warp-cli", "--accept-tos", "disconnect")},
		}, nil

	case "restart_client":
		svc := optString(opts, "service", "warp-svc.service")
		return plugin.TaskSpec{
			Name: "Restart Cloudflare One Client (" + shortenService(svc) + ")",
			Steps: []plugin.TaskStep{{
				Name:   "Restart " + svc,
				Module: "ansible.builtin.systemd_service",
				Params: map[string]any{"name": svc, "state": "restarted"},
			}},
		}, nil

	case "enable_ip_forwarding":
		return compileIPForwarding(), nil

	case "node_create":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		name := optString(opts, "name", "")
		return plugin.TaskSpec{
			Name:  "Create Cloudflare Mesh node " + name,
			Steps: p.apiSteps(cfg, "POST", "/warp_connector", map[string]any{"name": name, "ha": optBool(opts, "ha", false)}),
		}, nil

	case "node_rename":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		nodeID := optString(opts, "nodeId", "")
		name := optString(opts, "name", "")
		return plugin.TaskSpec{
			Name:  "Rename Cloudflare Mesh node " + nodeID,
			Steps: p.apiSteps(cfg, "PATCH", "/warp_connector/"+url.PathEscape(nodeID), map[string]any{"name": name}),
		}, nil

	case "node_delete":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		nodeID := optString(opts, "nodeId", "")
		return plugin.TaskSpec{
			Name:  "Delete Cloudflare Mesh node " + nodeID,
			Steps: p.apiSteps(cfg, "DELETE", "/warp_connector/"+url.PathEscape(nodeID), nil),
		}, nil

	case "node_failover":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		nodeID := optString(opts, "nodeId", "")
		return plugin.TaskSpec{
			Name:  "Fail over Cloudflare Mesh node " + nodeID,
			Steps: p.apiSteps(cfg, "PUT", "/warp_connector/"+url.PathEscape(nodeID)+"/failover", map[string]any{"client_id": optString(opts, "clientId", "")}),
		}, nil

	case "route_create":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		body := map[string]any{
			"network":   optString(opts, "network", ""),
			"tunnel_id": optString(opts, "nodeId", ""),
		}
		if c := optString(opts, "comment", ""); c != "" {
			body["comment"] = c
		}
		if v := optString(opts, "virtualNetworkId", ""); v != "" {
			body["virtual_network_id"] = v
		}
		return plugin.TaskSpec{
			Name:  "Create Cloudflare Mesh CIDR route " + optString(opts, "network", ""),
			Steps: p.apiSteps(cfg, "POST", "/teamnet/routes", body),
		}, nil

	case "route_update":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		body := map[string]any{}
		if v := optString(opts, "network", ""); v != "" {
			body["network"] = v
		}
		if v := optString(opts, "comment", ""); v != "" {
			body["comment"] = v
		}
		if v := optString(opts, "virtualNetworkId", ""); v != "" {
			body["virtual_network_id"] = v
		}
		routeID := optString(opts, "routeId", "")
		return plugin.TaskSpec{
			Name:  "Update Cloudflare Mesh CIDR route " + routeID,
			Steps: p.apiSteps(cfg, "PATCH", "/teamnet/routes/"+url.PathEscape(routeID), body),
		}, nil

	case "route_delete":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		routeID := optString(opts, "routeId", "")
		return plugin.TaskSpec{
			Name:  "Delete Cloudflare Mesh CIDR route " + routeID,
			Steps: p.apiSteps(cfg, "DELETE", "/teamnet/routes/"+url.PathEscape(routeID), nil),
		}, nil

	case "hostname_route_create":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		body := map[string]any{
			"hostname":   optString(opts, "hostname", ""),
			"tunnel_id":  optString(opts, "nodeId", ""),
			"match_type": optString(opts, "matchType", "suffix"),
		}
		if c := optString(opts, "comment", ""); c != "" {
			body["comment"] = c
		}
		return plugin.TaskSpec{
			Name:  "Create Cloudflare Mesh hostname route " + optString(opts, "hostname", ""),
			Steps: p.apiSteps(cfg, "POST", "/zerotrust/routes/hostname", body),
		}, nil

	case "hostname_route_delete":
		if err := p.requireAPI(cfg); err != nil {
			return plugin.TaskSpec{}, err
		}
		routeID := optString(opts, "routeId", "")
		return plugin.TaskSpec{
			Name:  "Delete Cloudflare Mesh hostname route " + routeID,
			Steps: p.apiSteps(cfg, "DELETE", "/zerotrust/routes/hostname/"+url.PathEscape(routeID), nil),
		}, nil
	}

	return plugin.TaskSpec{}, fmt.Errorf("unsupported cloudflare mesh action: %s", action)
}

// requireAPI validates everything a controller-side API step needs. The token
// must be in the environment because queued steps reference it by name.
func (p *Plugin) requireAPI(cfg meshSettings) error {
	if cfg.AccountID == "" {
		return fmt.Errorf("Cloudflare account id is not configured; set it in Datacenter Settings -> Cloudflare Mesh or CLOUDFLARE_ACCOUNT_ID")
	}
	if envFirst(EnvAPIToken, EnvAPITokenAlias) == "" {
		return fmt.Errorf("%s is not set in the ATC daemon environment; queued Cloudflare API mutations resolve the token from the environment so it is never persisted", EnvAPIToken)
	}
	return nil
}

// apiSteps builds the controller-side API call steps: a guard asserting the
// token exists, then an ansible.builtin.uri call delegated to localhost with
// no_log so the bearer header can never appear in output.
func (p *Plugin) apiSteps(cfg meshSettings, method, path string, body map[string]any) []plugin.TaskStep {
	params := map[string]any{
		"url":            cloudflareAPIBaseURL + "/accounts/" + cfg.AccountID + path,
		"method":         method,
		"status_code":    []any{200},
		"return_content": true,
		"headers": map[string]any{
			"Authorization": "Bearer {{ lookup('env', '" + EnvAPIToken + "') }}",
			"Content-Type":  "application/json",
		},
	}
	if body != nil {
		params["body_format"] = "json"
		params["body"] = body
	}

	guard := envAssertStep(EnvAPIToken, "call the Cloudflare API")
	guard.DelegateTo = "localhost"
	return []plugin.TaskStep{
		guard,
		{
			Name:       fmt.Sprintf("Cloudflare API %s %s", method, path),
			Module:     "ansible.builtin.uri",
			Params:     params,
			DelegateTo: "localhost",
			NoLog:      true,
		},
	}
}

// envAssertStep compiles a native ansible.builtin.assert that fails loudly when
// a required environment variable is missing at execution time.
func envAssertStep(envName, purpose string) plugin.TaskStep {
	return plugin.TaskStep{
		Name:   "Require " + envName,
		Module: "ansible.builtin.assert",
		Params: map[string]any{
			"that":     []string{fmt.Sprintf("lookup('env', '%s') | length > 0", envName)},
			"fail_msg": fmt.Sprintf("%s is not set in the ATC daemon environment; it is required to %s", envName, purpose),
			"quiet":    true,
		},
	}
}

// commandStep compiles a native ansible.builtin.command step from an argv list
// (no shell interpretation).
func commandStep(name string, argv ...string) plugin.TaskStep {
	return plugin.TaskStep{
		Name:   name,
		Module: "ansible.builtin.command",
		Params: map[string]any{"argv": argv},
	}
}

// secretCommandStep is a command step whose arguments carry a secret, so
// Ansible must not print them.
func secretCommandStep(name string, argv ...string) plugin.TaskStep {
	step := commandStep(name, argv...)
	step.NoLog = true
	return step
}

func compileEnroll(opts map[string]any) plugin.TaskSpec {
	install := optBool(opts, "install", true)
	connect := optBool(opts, "connect", true)

	steps := []plugin.TaskStep{
		envAssertStep(EnvConnectorToken, "register this host as a Cloudflare Mesh node"),
	}
	if install {
		steps = append(steps,
			plugin.TaskStep{
				Name:   "Install the Cloudflare One Client (cloudflare-mesh)",
				Module: "ansible.builtin.package",
				Params: map[string]any{"name": "cloudflare-mesh", "state": "present"},
			},
			plugin.TaskStep{
				Name:   "Start and enable warp-svc",
				Module: "ansible.builtin.systemd_service",
				Params: map[string]any{"name": "warp-svc.service", "state": "started", "enabled": true},
			},
		)
	}
	steps = append(steps, secretCommandStep(
		"Register this host as a Cloudflare Mesh node",
		"warp-cli", "--accept-tos", "connector", "new", "{{ lookup('env', '"+EnvConnectorToken+"') }}",
	))
	if connect {
		steps = append(steps, commandStep("Connect the Cloudflare Mesh node", "warp-cli", "--accept-tos", "connect"))
	}
	steps = append(steps, commandStep("Report Cloudflare Mesh client status", "warp-cli", "--accept-tos", "status"))

	return plugin.TaskSpec{
		Name:  "Enroll host in Cloudflare Mesh",
		Steps: steps,
		SecretsMasked: map[string]string{
			"connectorToken": "•••••••• (env: " + EnvConnectorToken + ")",
		},
	}
}

func compileLeave(opts map[string]any) plugin.TaskSpec {
	disconnect := commandStep("Disconnect the Cloudflare Mesh node", "warp-cli", "--accept-tos", "disconnect")
	// An already-disconnected client must not block deregistration; the
	// ignored failure is still reported in the queue's JSON output.
	disconnect.IgnoreErrors = true
	steps := []plugin.TaskStep{
		disconnect,
		commandStep("Delete the Cloudflare One Client registration", "warp-cli", "--accept-tos", "registration", "delete"),
	}
	if optBool(opts, "removeClient", false) {
		steps = append(steps,
			plugin.TaskStep{
				Name:   "Stop warp-svc",
				Module: "ansible.builtin.systemd_service",
				Params: map[string]any{"name": "warp-svc.service", "state": "stopped"},
			},
			plugin.TaskStep{
				Name:   "Uninstall cloudflare-mesh",
				Module: "ansible.builtin.package",
				Params: map[string]any{"name": "cloudflare-mesh", "state": "absent"},
			},
		)
	}
	return plugin.TaskSpec{Name: "Leave Cloudflare Mesh", Steps: steps}
}

func compileIPForwarding() plugin.TaskSpec {
	return plugin.TaskSpec{
		Name: "Enable IP forwarding for Cloudflare Mesh routes",
		Steps: []plugin.TaskStep{
			{
				Name:   "Persist IPv4/IPv6 forwarding",
				Module: "ansible.builtin.copy",
				Params: map[string]any{
					"dest":  "/etc/sysctl.d/99-zzz-cloudflare-warp-connector.conf",
					"owner": "root",
					"group": "root",
					"mode":  "0644",
					"content": "net.ipv4.ip_forward = 1\n" +
						"net.ipv6.conf.all.forwarding = 1\n" +
						"net.ipv6.conf.all.accept_ra = 2\n",
				},
			},
			commandStep("Reload sysctl settings", "sysctl", "--system"),
		},
	}
}

// optString reads a string option with a default.
func optString(opts map[string]any, name, def string) string {
	if opts == nil {
		return def
	}
	if raw, ok := opts[name]; ok {
		if s, ok := raw.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return def
}

// optBool reads a bool option with a default.
func optBool(opts map[string]any, name string, def bool) bool {
	if opts == nil {
		return def
	}
	if raw, ok := opts[name]; ok {
		if b, ok := raw.(bool); ok {
			return b
		}
	}
	return def
}
