package ups

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// Staging-only graceful shutdown constants. Nothing in this file executes a
// command directly: Compile only produces declarative Ansible TaskSpecs for the
// mutation queue.
const (
	actionConfigureShutdown = "configure_shutdown"
	actionGracefulShutdown  = "graceful_shutdown"

	shutdownConfigPath  = "/etc/nut/atc-shutdown.conf"
	shutdownConfigMode  = "0640"
	shutdownConfigOwner = "root"
	shutdownConfigGroup = "nut"
	nutMonitorService   = "nut-monitor"

	maxUPSNameLen       = 64
	minChargePctMin     = 5
	minChargePctMax     = 95
	minRuntimeSecMin    = 60
	minRuntimeSecMax    = 7200
	shutdownDelaySecMin = 0
	shutdownDelaySecMax = 300
)

var (
	shutdownModes  = []string{"poweroff", "halt"}
	shutdownDelays = []string{"now", "1m", "5m"}

	configureShutdownAllowedKeys = map[string]struct{}{
		"upsName":          {},
		"minChargePct":     {},
		"minRuntimeSec":    {},
		"shutdownDelaySec": {},
		"mode":             {},
	}

	gracefulShutdownAllowedKeys = map[string]struct{}{
		"delay":   {},
		"upsName": {},
	}

	// gracefulShutdownArgv maps each allowed delay enum value to a fixed
	// command argv. User input is never interpolated into any argument.
	gracefulShutdownArgv = map[string][]string{
		"now": {"systemctl", "poweroff"},
		"1m":  {"shutdown", "-h", "+1", "ATC UPS graceful shutdown"},
		"5m":  {"shutdown", "-h", "+5", "ATC UPS graceful shutdown"},
	}
)

type shutdownConfig struct {
	UPSName          string
	MinChargePct     int
	MinRuntimeSec    int
	ShutdownDelaySec int
	Mode             string
}

type gracefulShutdownRequest struct {
	Delay   string
	UPSName string
}

// ManagementActions declares the staging-only graceful shutdown actions for
// NUT-monitored hosts.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionConfigureShutdown,
				Label:       "Configure Graceful Shutdown",
				Description: "Write ATC NUT graceful shutdown policy to /etc/nut/atc-shutdown.conf and reload nut-monitor",
				Options: []plugin.OptionSchema{
					{
						Name:        "upsName",
						Type:        "string",
						Required:    true,
						Description: "NUT UPS device name (1-64 characters matching ^[A-Za-z0-9._-]+$)",
					},
					{
						Name:        "minChargePct",
						Type:        "int",
						Required:    true,
						Description: "Minimum battery charge percentage before shutdown (5-95)",
					},
					{
						Name:        "minRuntimeSec",
						Type:        "int",
						Required:    true,
						Description: "Minimum remaining battery runtime in seconds before shutdown (60-7200)",
					},
					{
						Name:        "shutdownDelaySec",
						Type:        "int",
						Required:    true,
						Description: "Delay in seconds before initiating shutdown once thresholds trigger (0-300)",
					},
					{
						Name:        "mode",
						Type:        "select",
						Required:    true,
						Enum:        append([]string(nil), shutdownModes...),
						Description: "Shutdown mode (poweroff or halt)",
					},
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			Dangerous:        false,
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionGracefulShutdown,
				Label:       "Graceful Shutdown",
				Description: "Stage a graceful host shutdown using a fixed systemctl or shutdown argv",
				Options: []plugin.OptionSchema{
					{
						Name:        "delay",
						Type:        "select",
						Required:    true,
						Enum:        append([]string(nil), shutdownDelays...),
						Description: "Shutdown schedule (now, 1m, or 5m)",
					},
					{
						Name:        "upsName",
						Type:        "string",
						Required:    false,
						Description: "Optional NUT UPS device name associated with the shutdown (1-64 characters matching ^[A-Za-z0-9._-]+$)",
					},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "Stage a graceful shutdown for this host? Running workloads will be stopped according to the selected delay.",
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
	}
}

// Actions projects the legacy ActionSpec slice from ManagementActions.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

func (p *Plugin) managementAction(action string) (newapi.ManagementActionSpec, bool) {
	for _, spec := range p.ManagementActions() {
		if spec.Name == action {
			return spec, true
		}
	}
	return newapi.ManagementActionSpec{}, false
}

// ValidateAction validates one graceful shutdown action request. Errors name
// the failing option and rule without echoing untrusted values.
func (p *Plugin) ValidateAction(_ plugin.HostFacts, action string, opts map[string]any) error {
	spec, ok := p.managementAction(action)
	if !ok {
		return fmt.Errorf("unsupported ups action")
	}
	switch action {
	case actionConfigureShutdown:
		if _, err := parseConfigureShutdown(opts); err != nil {
			return err
		}
	default:
		if _, err := parseGracefulShutdown(opts); err != nil {
			return err
		}
	}
	return newapi.ValidateManagementOptions(spec, opts)
}

// Compile turns a validated graceful shutdown request into a declarative
// Ansible TaskSpec for the mutation queue. It never executes commands directly
// and never compiles ansible.builtin.shell steps.
func (p *Plugin) Compile(_ plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if _, ok := p.managementAction(action); !ok {
		return plugin.TaskSpec{}, fmt.Errorf("unsupported ups action")
	}
	switch action {
	case actionConfigureShutdown:
		cfg, err := parseConfigureShutdown(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		return compileConfigureShutdown(cfg), nil
	default:
		req, err := parseGracefulShutdown(opts)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		return compileGracefulShutdown(req), nil
	}
}

func parseConfigureShutdown(opts map[string]any) (shutdownConfig, error) {
	if err := rejectUnknownOptions(actionConfigureShutdown, opts, configureShutdownAllowedKeys); err != nil {
		return shutdownConfig{}, err
	}
	upsName, err := parseUPSName(actionConfigureShutdown, "upsName", opts, true)
	if err != nil {
		return shutdownConfig{}, err
	}
	minChargePct, err := parseIntOption(actionConfigureShutdown, "minChargePct", opts, minChargePctMin, minChargePctMax)
	if err != nil {
		return shutdownConfig{}, err
	}
	minRuntimeSec, err := parseIntOption(actionConfigureShutdown, "minRuntimeSec", opts, minRuntimeSecMin, minRuntimeSecMax)
	if err != nil {
		return shutdownConfig{}, err
	}
	shutdownDelaySec, err := parseIntOption(actionConfigureShutdown, "shutdownDelaySec", opts, shutdownDelaySecMin, shutdownDelaySecMax)
	if err != nil {
		return shutdownConfig{}, err
	}
	mode, err := parseEnumOption(actionConfigureShutdown, "mode", opts, shutdownModes)
	if err != nil {
		return shutdownConfig{}, err
	}
	return shutdownConfig{
		UPSName:          upsName,
		MinChargePct:     minChargePct,
		MinRuntimeSec:    minRuntimeSec,
		ShutdownDelaySec: shutdownDelaySec,
		Mode:             mode,
	}, nil
}

func parseGracefulShutdown(opts map[string]any) (gracefulShutdownRequest, error) {
	if err := rejectUnknownOptions(actionGracefulShutdown, opts, gracefulShutdownAllowedKeys); err != nil {
		return gracefulShutdownRequest{}, err
	}
	delay, err := parseEnumOption(actionGracefulShutdown, "delay", opts, shutdownDelays)
	if err != nil {
		return gracefulShutdownRequest{}, err
	}
	upsName, err := parseUPSName(actionGracefulShutdown, "upsName", opts, false)
	if err != nil {
		return gracefulShutdownRequest{}, err
	}
	return gracefulShutdownRequest{
		Delay:   delay,
		UPSName: upsName,
	}, nil
}

func rejectUnknownOptions(action string, opts map[string]any, allowed map[string]struct{}) error {
	for key := range opts {
		if _, ok := allowed[key]; !ok {
			return fmt.Errorf("unknown option for action %q", action)
		}
	}
	return nil
}

func parseUPSName(action, key string, opts map[string]any, required bool) (string, error) {
	raw, exists := opts[key]
	if !exists {
		if required {
			return "", fmt.Errorf("missing required option %q for action %q", key, action)
		}
		return "", nil
	}
	if raw == nil {
		if required {
			return "", fmt.Errorf("missing required option %q for action %q", key, action)
		}
		return "", fmt.Errorf("option %q for action %q must be a string, got %T", key, action, raw)
	}
	name, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("option %q for action %q must be a string, got %T", key, action, raw)
	}
	if len(name) < 1 || len(name) > maxUPSNameLen || !deviceNamePattern.MatchString(name) {
		return "", fmt.Errorf("option %q for action %q must be 1..%d characters matching %s", key, action, maxUPSNameLen, deviceNamePattern.String())
	}
	return name, nil
}

func parseEnumOption(action, key string, opts map[string]any, allowed []string) (string, error) {
	raw, exists := opts[key]
	if !exists || raw == nil {
		return "", fmt.Errorf("missing required option %q for action %q", key, action)
	}
	val, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("option %q for action %q must be a string, got %T", key, action, raw)
	}
	if !slices.Contains(allowed, val) {
		return "", fmt.Errorf("option %q for action %q must be one of %q", key, action, allowed)
	}
	return val, nil
}

func parseIntOption(action, key string, opts map[string]any, minVal, maxVal int) (int, error) {
	raw, exists := opts[key]
	if !exists || raw == nil {
		return 0, fmt.Errorf("missing required option %q for action %q", key, action)
	}
	switch v := raw.(type) {
	case int:
		if v < minVal || v > maxVal {
			return 0, fmt.Errorf("option %q for action %q must be between %d and %d", key, action, minVal, maxVal)
		}
		return v, nil
	case int64:
		if v < int64(minVal) || v > int64(maxVal) {
			return 0, fmt.Errorf("option %q for action %q must be between %d and %d", key, action, minVal, maxVal)
		}
		return int(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("option %q for action %q must be a finite integer", key, action)
		}
		if math.Trunc(v) != v {
			return 0, fmt.Errorf("option %q for action %q must be an integer, not a fractional number", key, action)
		}
		if v < float64(minVal) || v > float64(maxVal) {
			return 0, fmt.Errorf("option %q for action %q must be between %d and %d", key, action, minVal, maxVal)
		}
		return int(v), nil
	default:
		return 0, fmt.Errorf("option %q for action %q must be an integer, got %T", key, action, raw)
	}
}

func renderShutdownConfig(cfg shutdownConfig) string {
	var b strings.Builder
	fmt.Fprintf(&b, "MIN_CHARGE_PCT=%d\n", cfg.MinChargePct)
	fmt.Fprintf(&b, "MIN_RUNTIME_SEC=%d\n", cfg.MinRuntimeSec)
	fmt.Fprintf(&b, "SHUTDOWN_DELAY_SEC=%d\n", cfg.ShutdownDelaySec)
	fmt.Fprintf(&b, "SHUTDOWN_MODE=%s\n", cfg.Mode)
	fmt.Fprintf(&b, "UPS_NAME=%s\n", cfg.UPSName)
	return b.String()
}

func compileConfigureShutdown(cfg shutdownConfig) plugin.TaskSpec {
	return plugin.TaskSpec{
		Name: fmt.Sprintf("Configure UPS graceful shutdown (%s)", cfg.UPSName),
		Steps: []plugin.TaskStep{
			{
				Name:   "Write ATC NUT graceful shutdown configuration",
				Module: "ansible.builtin.copy",
				Params: map[string]any{
					"dest":    shutdownConfigPath,
					"content": renderShutdownConfig(cfg),
					"mode":    shutdownConfigMode,
					"owner":   shutdownConfigOwner,
					"group":   shutdownConfigGroup,
				},
			},
			{
				Name:   "Reload nut-monitor service",
				Module: "ansible.builtin.systemd",
				Params: map[string]any{
					"name":  nutMonitorService,
					"state": "reloaded",
				},
				IgnoreErrors: false,
			},
		},
	}
}

func compileGracefulShutdown(req gracefulShutdownRequest) plugin.TaskSpec {
	taskName := fmt.Sprintf("UPS graceful shutdown (%s)", req.Delay)
	if req.UPSName != "" {
		taskName = fmt.Sprintf("UPS graceful shutdown (%s, %s)", req.UPSName, req.Delay)
	}
	return plugin.TaskSpec{
		Name: taskName,
		Steps: []plugin.TaskStep{
			{
				Name:   fmt.Sprintf("Trigger graceful shutdown (%s)", req.Delay),
				Module: "ansible.builtin.command",
				Params: map[string]any{
					"argv": slices.Clone(gracefulShutdownArgv[req.Delay]),
				},
			},
		},
	}
}
