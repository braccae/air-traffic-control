package dhcpdns

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

const (
	// mutationTimeout bounds one guarded mutation when Compile is invoked
	// without a caller context.
	mutationTimeout = 15 * time.Second

	actionAddRecord    = "add_dns_record"
	actionRemoveRecord = "remove_dns_record"
	actionSetBlocking  = "set_blocking"
)

// normalizeAction maps an action name to its canonical form.
func normalizeAction(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case actionAddRecord, "add_record", "add_local_record":
		return actionAddRecord
	case actionRemoveRecord, "remove_record", "remove_local_record":
		return actionRemoveRecord
	case actionSetBlocking, "blocking", "toggle_blocking":
		return actionSetBlocking
	default:
		return strings.ToLower(strings.TrimSpace(action))
	}
}

func optString(opts map[string]any, name string) string {
	if opts == nil {
		return ""
	}
	if v, ok := opts[name].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func optBool(opts map[string]any, name string) (bool, bool) {
	if opts == nil {
		return false, false
	}
	switch v := opts[name].(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on", "enabled":
			return true, true
		case "false", "0", "no", "off", "disabled":
			return false, true
		}
	}
	return false, false
}

// validateDNSName rejects names that could not be a DNS host record.
func validateDNSName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("option %q must not be empty", "name")
	}
	if len(name) > 253 {
		return fmt.Errorf("option %q is longer than 253 characters", "name")
	}
	trimmed := strings.TrimSuffix(name, ".")
	for _, label := range strings.Split(trimmed, ".") {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("option %q is not a valid DNS name", "name")
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				continue
			}
			return fmt.Errorf("option %q is not a valid DNS name", "name")
		}
	}
	return nil
}

// ManagementActions returns the guarded Pi-hole mutations this plugin exposes.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	recordOptions := []plugin.OptionSchema{
		{Name: "name", Type: "string", Required: true, Description: "DNS name, e.g. nas.lan"},
		{Name: "ip", Type: "string", Required: true, Description: "IPv4 or IPv6 address the name resolves to"},
	}
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionAddRecord,
				Label:       "Add Local DNS Record",
				Description: "Add an IP/hostname pair to Pi-hole's local DNS hosts",
				Options:     recordOptions,
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionRemoveRecord,
				Label:       "Remove Local DNS Record",
				Description: "Remove an IP/hostname pair from Pi-hole's local DNS hosts",
				Options:     recordOptions,
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        actionSetBlocking,
				Label:       "Set Blocking State",
				Description: "Enable or disable Pi-hole DNS blocking (permanently, no timer)",
				Options: []plugin.OptionSchema{
					{Name: "enabled", Type: "bool", Required: true, Description: "true enables blocking, false disables it"},
				},
			},
			Category:         newapi.ActionCategorySecurity,
			Idempotent:       true,
			ConfirmPrompt:    "Change Pi-hole blocking for the whole network?",
			InvalidatesKinds: []plugin.Kind{plugin.KindNetwork},
		},
	}
}

// Actions projects the legacy ActionSpec slice from ManagementActions.
func (p *Plugin) Actions() []plugin.ActionSpec {
	specs := p.ManagementActions()
	out := make([]plugin.ActionSpec, len(specs))
	for i, spec := range specs {
		out[i] = spec.ActionSpec
	}
	return out
}

// ValidateAction validates schema requirements plus the semantic constraints
// (a real IP, a plausible DNS name, a boolean blocking state).
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	norm := normalizeAction(action)
	for _, spec := range p.ManagementActions() {
		if spec.Name != norm {
			continue
		}
		if err := newapi.ValidateManagementOptions(spec, opts); err != nil {
			return err
		}
		switch norm {
		case actionAddRecord, actionRemoveRecord:
			if net.ParseIP(optString(opts, "ip")) == nil {
				return fmt.Errorf("option %q must be a valid IP address", "ip")
			}
			return validateDNSName(optString(opts, "name"))
		case actionSetBlocking:
			if _, ok := optBool(opts, "enabled"); !ok {
				return fmt.Errorf("option %q must be a boolean", "enabled")
			}
			return nil
		}
		return nil
	}
	return fmt.Errorf("unsupported dhcpdns action: %s", action)
}

// Compile validates the action, applies the Pi-hole mutation controller-side
// with a bounded context, and returns an audit receipt for the mutation queue.
//
// The Pi-hole API token lives in the daemon settings store, so the HTTP call
// must run in the daemon: an ansible.builtin.uri step would have to persist the
// token in task_json, which the Secret Protection Invariant forbids. The
// receipt is a localhost debug step so the operator still sees the applied
// change in the queue and its JSON callback output.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), mutationTimeout)
	defer cancel()
	return p.applyMutation(ctx, action, opts)
}

// applyMutation resolves settings and dispatches a validated mutation.
func (p *Plugin) applyMutation(ctx context.Context, action string, opts map[string]any) (plugin.TaskSpec, error) {
	cfg := resolveSettings(settingsframework.NewStoreAdapter(nil))
	if strings.TrimSpace(cfg.piholeBaseURL) == "" {
		return plugin.TaskSpec{}, fmt.Errorf("Pi-hole base URL is not configured; set it in Datacenter Settings -> DHCP & DNS")
	}
	client, err := newPiHoleClient(cfg.piholeBaseURL, cfg.piholeToken, newHTTPClient())
	if err != nil {
		return plugin.TaskSpec{}, err
	}
	return applyPiHoleMutation(ctx, client, action, opts)
}

// applyPiHoleMutation authenticates and performs exactly one mutation. It is
// split out so tests can drive it against an httptest Pi-hole with a context
// they control.
func applyPiHoleMutation(ctx context.Context, client *piHoleClient, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := client.login(ctx); err != nil {
		return plugin.TaskSpec{}, err
	}

	switch normalizeAction(action) {
	case actionAddRecord:
		name, ip := optString(opts, "name"), optString(opts, "ip")
		if err := client.addLocalHost(ctx, ip, name); err != nil {
			return plugin.TaskSpec{}, err
		}
		return receiptSpec(
			"Add local DNS record "+name,
			fmt.Sprintf("ATC controller added Pi-hole local DNS record: %s -> %s", name, ip),
		), nil

	case actionRemoveRecord:
		name, ip := optString(opts, "name"), optString(opts, "ip")
		if err := client.removeLocalHost(ctx, ip, name); err != nil {
			return plugin.TaskSpec{}, err
		}
		return receiptSpec(
			"Remove local DNS record "+name,
			fmt.Sprintf("ATC controller removed Pi-hole local DNS record: %s -> %s", name, ip),
		), nil

	case actionSetBlocking:
		enabled, _ := optBool(opts, "enabled")
		if err := client.setBlocking(ctx, enabled); err != nil {
			return plugin.TaskSpec{}, err
		}
		state := "disabled"
		if enabled {
			state = "enabled"
		}
		return receiptSpec(
			"Set Pi-hole blocking "+state,
			"ATC controller set Pi-hole blocking to "+state,
		), nil

	default:
		return plugin.TaskSpec{}, fmt.Errorf("unsupported dhcpdns action: %s", action)
	}
}

// receiptSpec wraps an already-applied controller-side mutation in a harmless
// localhost step so the mutation queue has a real, non-empty task to record.
func receiptSpec(title, message string) plugin.TaskSpec {
	return plugin.TaskSpec{
		Name: title,
		Steps: []plugin.TaskStep{
			{
				Name:       "Record controller-side Pi-hole mutation",
				Module:     "ansible.builtin.debug",
				DelegateTo: "localhost",
				Params:     map[string]any{"msg": message},
			},
		},
	}
}
