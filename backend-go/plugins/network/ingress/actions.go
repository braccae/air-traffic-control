package ingress

import (
	"fmt"
	"slices"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// Management action names and fixed module/enum constants. Every compiled
// command uses a fixed argv slice and native Ansible modules (`command` or
// `systemd`); no user input is ever interpolated into a shell command.
const (
	actionValidateConfig = "validate_config"
	actionReloadProxy    = "reload_proxy"
	actionRenewCert      = "renew_cert"

	proxyCaddy   = "caddy"
	proxyNginx   = "nginx"
	proxyTraefik = "traefik"

	providerCertbot = "certbot"
	providerCaddy   = "caddy"

	caddyfilePath = "/etc/caddy/Caddyfile"

	moduleCommand = "ansible.builtin.command"
	moduleSystemd = "ansible.builtin.systemd"
)

var (
	supportedActions   = []string{actionValidateConfig, actionReloadProxy, actionRenewCert}
	supportedProxies   = []string{proxyCaddy, proxyNginx, proxyTraefik}
	supportedProviders = []string{providerCertbot, providerCaddy}
)

// ManagementActions returns the staging-only management actions declared by
// the ingress plugin. None of these actions execute directly on a host: they
// compile declarative Ansible TaskSpecs for the mutation queue.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionValidateConfig,
				Label:       "Validate Proxy Configuration",
				Description: "Validate reverse-proxy configuration syntax without applying changes",
				Options: []plugin.OptionSchema{
					{
						Name:        "proxy",
						Type:        "select",
						Required:    true,
						Enum:        append([]string(nil), supportedProxies...),
						Description: "Reverse proxy to validate (caddy, nginx, traefik)",
					},
				},
			},
			Category:   newapi.ActionCategoryDiagnostic,
			Idempotent: true,
			Dangerous:  false,
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionReloadProxy,
				Label:       "Reload Reverse Proxy",
				Description: "Validate configuration when supported and reload the reverse-proxy systemd service",
				Options: []plugin.OptionSchema{
					{
						Name:        "proxy",
						Type:        "select",
						Required:    true,
						Enum:        append([]string(nil), supportedProxies...),
						Description: "Reverse proxy to reload (caddy, nginx, traefik)",
					},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			Dangerous:        false,
			ConfirmPrompt:    "Reload the reverse-proxy service on this host? Caddy and nginx validate configuration first; Traefik reloads directly.",
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionRenewCert,
				Label:       "Renew ACME Certificates",
				Description: "Run non-interactive certificate renewal (or dry-run check) for certbot or Caddy",
				Options: []plugin.OptionSchema{
					{
						Name:        "provider",
						Type:        "select",
						Required:    true,
						Enum:        append([]string(nil), supportedProviders...),
						Description: "Certificate provider to invoke (certbot, caddy)",
					},
					{
						Name:        "dryRun",
						Type:        "bool",
						Required:    false,
						Default:     false,
						Description: "Perform a non-mutating check instead of renewing or reloading",
					},
				},
			},
			Category:         newapi.ActionCategorySecurity,
			Idempotent:       true,
			Dangerous:        false,
			ConfirmPrompt:    "Stage certificate renewal for this host in the Ansible mutation queue?",
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
	}
}

// Actions projects the legacy plugin.ActionSpec slice from ManagementActions.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// managementAction returns the declared spec for the exact action name.
func (p *Plugin) managementAction(action string) (newapi.ManagementActionSpec, bool) {
	for _, spec := range p.ManagementActions() {
		if spec.Name == action {
			return spec, true
		}
	}
	return newapi.ManagementActionSpec{}, false
}

// ValidateAction validates one ingress management action request. It rejects
// unknown actions, unknown option keys, missing required keys, wrong Go types,
// and values outside the declared enum without echoing rejected user inputs.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	spec, ok := p.managementAction(action)
	if !ok {
		return fmt.Errorf("unsupported ingress action; must be one of %q", supportedActions)
	}

	switch spec.Name {
	case actionValidateConfig, actionReloadProxy:
		if err := rejectUnknownOptions(spec.Name, opts, []string{"proxy"}); err != nil {
			return err
		}
		if err := validateRequiredEnum(spec.Name, opts, "proxy", supportedProxies); err != nil {
			return err
		}
	default: // actionRenewCert
		if err := rejectUnknownOptions(spec.Name, opts, []string{"provider", "dryRun"}); err != nil {
			return err
		}
		if err := validateRequiredEnum(spec.Name, opts, "provider", supportedProviders); err != nil {
			return err
		}
		if raw, exists := opts["dryRun"]; exists {
			if _, ok := raw.(bool); !ok {
				return fmt.Errorf("option %q for action %q must be a bool, got %T", "dryRun", spec.Name, raw)
			}
		}
	}

	return newapi.ValidateManagementOptions(spec, opts)
}

func rejectUnknownOptions(action string, opts map[string]any, allowed []string) error {
	for key := range opts {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("unknown option for action %q; allowed options: %q", action, allowed)
		}
	}
	return nil
}

func validateRequiredEnum(action string, opts map[string]any, key string, allowed []string) error {
	raw, exists := opts[key]
	if !exists || raw == nil {
		return fmt.Errorf("missing required option %q for action %q", key, action)
	}
	val, ok := raw.(string)
	if !ok {
		return fmt.Errorf("option %q for action %q must be a string, got %T", key, action, raw)
	}
	if !slices.Contains(allowed, val) {
		return fmt.Errorf("option %q for action %q must be one of %q", key, action, allowed)
	}
	return nil
}

// Compile turns a validated ingress action into a declarative Ansible TaskSpec
// for staging in the mutation queue. No shell is used and no host command is
// executed by this package.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}

	switch action {
	case actionValidateConfig:
		proxy, _ := opts["proxy"].(string)
		return compileValidateConfig(proxy), nil
	case actionReloadProxy:
		proxy, _ := opts["proxy"].(string)
		return compileReloadProxy(proxy), nil
	default: // actionRenewCert — ValidateAction proved action is one of the 3
		provider, _ := opts["provider"].(string)
		dryRun, _ := opts["dryRun"].(bool)
		return compileRenewCert(provider, dryRun), nil
	}
}

func validateStep(proxy string) plugin.TaskStep {
	switch proxy {
	case proxyCaddy:
		return plugin.TaskStep{
			Name:   "Validate Caddy configuration",
			Module: moduleCommand,
			Params: map[string]any{"argv": []string{"caddy", "validate", "--config", caddyfilePath}},
		}
	case proxyNginx:
		return plugin.TaskStep{
			Name:   "Validate nginx configuration",
			Module: moduleCommand,
			Params: map[string]any{"argv": []string{"nginx", "-t"}},
		}
	default: // proxyTraefik — ValidateAction proved proxy is caddy, nginx, or traefik
		return plugin.TaskStep{
			Name:   "Verify Traefik binary (no standalone static config validator)",
			Module: moduleCommand,
			Params: map[string]any{"argv": []string{"traefik", "version"}},
		}
	}
}

func compileValidateConfig(proxy string) plugin.TaskSpec {
	return plugin.TaskSpec{
		Name:  fmt.Sprintf("Validate %s configuration", proxy),
		Steps: []plugin.TaskStep{validateStep(proxy)},
	}
}

func compileReloadProxy(proxy string) plugin.TaskSpec {
	reloadStep := plugin.TaskStep{
		Name:   fmt.Sprintf("Reload %s service", proxy),
		Module: moduleSystemd,
		Params: map[string]any{"name": proxy, "state": "reloaded"},
	}
	if proxy == proxyTraefik {
		reloadStep.Name = "Reload traefik service (Traefik has no standalone static validate subcommand)"
		return plugin.TaskSpec{
			Name:  "Reload traefik proxy",
			Steps: []plugin.TaskStep{reloadStep},
		}
	}
	return plugin.TaskSpec{
		Name:  fmt.Sprintf("Reload %s proxy", proxy),
		Steps: []plugin.TaskStep{validateStep(proxy), reloadStep},
	}
}

func compileRenewCert(provider string, dryRun bool) plugin.TaskSpec {
	if provider == providerCertbot {
		argv := []string{"certbot", "renew", "--non-interactive"}
		taskName := "Renew certificates with certbot"
		stepName := "Run certbot renew"
		if dryRun {
			argv = append(argv, "--dry-run")
			taskName = "Dry-run certificate renewal with certbot"
			stepName = "Run certbot renew (dry run)"
		}
		return plugin.TaskSpec{
			Name: taskName,
			Steps: []plugin.TaskStep{
				{
					Name:   stepName,
					Module: moduleCommand,
					Params: map[string]any{"argv": argv},
				},
			},
		}
	}

	// providerCaddy — ValidateAction proved provider is certbot or caddy.
	if dryRun {
		return plugin.TaskSpec{
			Name: "Dry-run Caddy certificate renewal via config validation",
			Steps: []plugin.TaskStep{
				{
					Name:   "Validate Caddy configuration (dry run)",
					Module: moduleCommand,
					Params: map[string]any{"argv": []string{"caddy", "validate", "--config", caddyfilePath}},
				},
			},
		}
	}
	return plugin.TaskSpec{
		Name: "Trigger Caddy certificate renewal via reload",
		Steps: []plugin.TaskStep{
			{
				Name:   "Reload Caddy configuration",
				Module: moduleCommand,
				Params: map[string]any{"argv": []string{"caddy", "reload", "--config", caddyfilePath}},
			},
		},
	}
}
