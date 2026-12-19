package clock

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

const (
	// PluginID is the canonical plugin identifier.
	PluginID = "system/clock"
	// SettingsPageID is the canonical settings page route slug.
	SettingsPageID = PluginID
	// DefaultTimezone is used when neither the action nor settings provide one.
	DefaultTimezone = "UTC"
	// dateLocalTimeCmd prints the local time in an ISO-8601-ish form.
	dateLocalTimeCmd = "date '+%Y-%m-%dT%H:%M:%S%z'"
)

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

	timezonePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+/-]*$`)
	timePattern     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)

	// settingsAdapter is a seam so tests can inject an in-memory store.
	settingsAdapter = func() *settingsframework.StoreAdapter {
		return settingsframework.NewStoreAdapter(nil)
	}
)

func init() {
	_ = plugin.Register(New())
}

// ClockState is the structured payload returned by Read.
type ClockState struct {
	Timezone        string `json:"timezone"`
	LocalTime       string `json:"localTime"`
	NTPEnabled      bool   `json:"ntpEnabled"`
	NTPSynchronized bool   `json:"ntpSynchronized"`
	RTCInLocalTZ    bool   `json:"rtcInLocalTZ"`
	NTPClient       string `json:"ntpClient"`
	Source          string `json:"source"`
}

// Plugin implements the base plugin contract plus v2 data collection,
// management, settings, context menu and task compilation for host time.
type Plugin struct{}

// New returns a new clock plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for clock and time synchronization management.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "clock",
		Label:       "Clock & Time Sync",
		Icon:        "sync",
		Order:       20,
		Description: "Host clock, timezone, RTC and NTP synchronization status",
	}
}

// Compatible reports whether the host OS can be managed by this plugin.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows"
}

// Requirements lists controller collections and host packages.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages:          map[string][]string{},
		ControllerCollections: []string{"community.general"},
	}
}

// CollectionSchedule returns the standard system-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindSystem)
}

// CollectionSchema documents the v2 payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "clock",
		Description: "Host timezone, local time, RTC and NTP synchronization state",
	}
}

// CategorizedSettingsPage declares datacenter-wide clock defaults.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(SettingsPageID, "Clock & Time Sync Defaults").
		WithIcon(meta.Icon).
		WithCategory(string(meta.Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("Datacenter-wide timezone default and manual clock-change guard.").
		StringField("defaultTimezone", "Default Timezone", DefaultTimezone,
			settingsframework.WithPlaceholder("UTC"),
			settingsframework.WithDescription("IANA timezone used when set-timezone is invoked without one.")).
		BoolField("allowManualTimeSet", "Allow Manual Clock Changes", false,
			settingsframework.WithDescription("Permits the dangerous set-time action to change the host clock by hand.")).
		BuildCategorized()
}

// SettingsPage returns the underlying settings page for legacy consumers.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

// ContextMenuEntries exposes clock actions for compatible hosts.
func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	return newapi.NewContextMenuBuilder(PluginID).
		WithTarget(newapi.TargetNode).
		WithGroup(string(p.Meta().Kind)).
		AddAction("set-timezone", "Set Timezone", "public", "set-timezone", 10).
		AddAction("set-ntp", "Set NTP Synchronization", "sync", "set-ntp", 20).
		AddDangerAction("set-time", "Set Clock Manually", "schedule", "set-time",
			"Set the host clock manually? This can break TLS and logs.", 90).
		Build()
}

// Probe checks for timedatectl, falling back to date.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	out, err := r.RunCommand(ctx, "command -v timedatectl")
	if err == nil && strings.TrimSpace(out) != "" {
		return plugin.Detection{Detected: true, Status: "ONLINE", Details: strings.TrimSpace(out)}, nil
	}
	out, err = r.RunCommand(ctx, "command -v date")
	if err == nil && strings.TrimSpace(out) != "" {
		return plugin.Detection{Detected: true, Status: "LIMITED", Details: "timedatectl not found; read-only date support"}, nil
	}
	return plugin.Detection{
		Detected: false,
		Status:   "UNAVAILABLE",
		Error:    "neither timedatectl nor date found on host",
	}, nil
}

// Read collects clock state from timedatectl, falling back to date.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is required")
	}
	state := ClockState{}
	tdOut, tdErr := r.RunCommand(ctx, "timedatectl show")
	if tdErr == nil && strings.TrimSpace(tdOut) != "" {
		state = parseTimedatectlShow(tdOut)
		state.Source = "timedatectl"
		if lt, err := r.RunCommand(ctx, dateLocalTimeCmd); err == nil {
			state.LocalTime = strings.TrimSpace(lt)
		}
		state.NTPClient = detectNTPClient(ctx, r)
		return state, nil
	}

	tzOut, tzErr := r.RunCommand(ctx, "date +%Z")
	ltOut, ltErr := r.RunCommand(ctx, dateLocalTimeCmd)
	if tzErr != nil && ltErr != nil {
		reason := "no output"
		if tdErr != nil {
			reason = tdErr.Error()
		}
		return nil, fmt.Errorf("unable to read clock: timedatectl %s and date failed: %v", reason, tzErr)
	}
	state.Source = "date"
	if tzErr == nil {
		state.Timezone = strings.TrimSpace(tzOut)
	}
	if ltErr == nil {
		state.LocalTime = strings.TrimSpace(ltOut)
	}
	return state, nil
}

// parseTimedatectlShow parses key=value lines, tolerating malformed input.
func parseTimedatectlShow(out string) ClockState {
	var state ClockState
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "Timezone":
			state.Timezone = value
		case "LocalTime":
			state.LocalTime = value
		case "NTP":
			state.NTPEnabled = parseYesNo(value)
		case "NTPSynchronized":
			state.NTPSynchronized = parseYesNo(value)
		case "LocalRTC":
			state.RTCInLocalTZ = parseYesNo(value)
		}
	}
	return state
}

func parseYesNo(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "yes", "true", "1":
		return true
	default:
		return false
	}
}

// detectNTPClient identifies the active time daemon in preference order.
func detectNTPClient(ctx context.Context, r plugin.Runner) string {
	if out, err := r.RunCommand(ctx, "command -v chronyc"); err == nil && strings.TrimSpace(out) != "" {
		return "chrony"
	}
	if out, err := r.RunCommand(ctx, "command -v ntpq"); err == nil && strings.TrimSpace(out) != "" {
		return "ntpd"
	}
	if out, err := r.RunCommand(ctx, "command -v timedatectl"); err == nil && strings.TrimSpace(out) != "" {
		if _, err := r.RunCommand(ctx, "systemctl is-active --quiet systemd-timesyncd"); err == nil {
			return "timesyncd"
		}
	}
	return ""
}

// ManagementActions returns the structured v2 action specifications.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "set-timezone",
				Label:       "Set Timezone",
				Description: "Sets the host timezone (defaults to the datacenter setting)",
				Options: []plugin.OptionSchema{
					{Name: "timezone", Type: "string", Required: false, Description: "IANA timezone, e.g. America/New_York"},
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "set-ntp",
				Label:       "Set NTP Synchronization",
				Description: "Enables or disables network time synchronization",
				Options: []plugin.OptionSchema{
					{Name: "enabled", Type: "bool", Required: true, Description: "Whether NTP synchronization is enabled"},
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "set-time",
				Label:       "Set Clock Manually",
				Description: "Sets the host clock to an explicit timestamp",
				Options: []plugin.OptionSchema{
					{Name: "time", Type: "string", Required: true, Description: "Timestamp as YYYY-MM-DD HH:MM:SS"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Dangerous:        true,
			ConfirmPrompt:    "Set the host clock manually? This can break TLS and logs.",
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
	}
}

// Actions projects the management specs onto the base Actor contract.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

func normalizeAction(action string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(action)), "_", "-")
}

// ValidateAction validates options for a clock action.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	switch normalizeAction(action) {
	case "set-timezone":
		raw, ok := opts["timezone"]
		if !ok || raw == nil {
			return nil
		}
		tz, isString := raw.(string)
		if !isString {
			return fmt.Errorf("timezone must be a string")
		}
		tz = strings.TrimSpace(tz)
		if tz == "" {
			return nil
		}
		if strings.Contains(tz, "..") {
			return fmt.Errorf("invalid timezone %q: must not contain \"..\"", tz)
		}
		if !timezonePattern.MatchString(tz) {
			return fmt.Errorf("invalid timezone %q: expected an IANA name such as America/New_York", tz)
		}
		return nil
	case "set-ntp":
		if _, ok := boolOption(opts, "enabled"); !ok {
			return fmt.Errorf("missing required option %q for action %q", "enabled", "set-ntp")
		}
		return nil
	case "set-time":
		raw, _ := opts["time"].(string)
		timestamp := strings.TrimSpace(raw)
		if !timePattern.MatchString(timestamp) {
			return fmt.Errorf("time must match YYYY-MM-DD HH:MM:SS, got %q", timestamp)
		}
		if !settingsAdapter().BoolOrDefault(SettingsPageID, "allowManualTimeSet", false) {
			return fmt.Errorf("manual clock changes are disabled: enable %q on settings page %s", "allowManualTimeSet", SettingsPageID)
		}
		return nil
	default:
		return fmt.Errorf("unsupported clock action: %s", action)
	}
}

func boolOption(opts map[string]any, name string) (bool, bool) {
	raw, ok := opts[name]
	if !ok || raw == nil {
		return false, false
	}
	switch value := raw.(type) {
	case bool:
		return value, true
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return false, false
		}
		return parsed, true
	default:
		return false, false
	}
}

// CompileTask adapts a typed TaskRequest to Compile.
func (p *Plugin) CompileTask(ctx context.Context, h plugin.HostFacts, req newapi.TaskRequest) (plugin.TaskSpec, error) {
	params := make(map[string]any, len(req.Params))
	for k, v := range req.Params {
		params[k] = v
	}
	action := strings.TrimSpace(req.Action)
	if action == "" {
		if a, ok := params["action"].(string); ok {
			action = strings.TrimSpace(a)
		}
	}
	if action == "" {
		return plugin.TaskSpec{}, fmt.Errorf("action is required for plugin %s", PluginID)
	}
	return p.Compile(h, action, params)
}

// Compile generates a declarative TaskSpec for a clock action.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}
	switch normalizeAction(action) {
	case "set-timezone":
		tz, _ := opts["timezone"].(string)
		tz = strings.TrimSpace(tz)
		if tz == "" {
			tz = settingsAdapter().StringOrDefault(SettingsPageID, "defaultTimezone", DefaultTimezone)
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Set timezone on %s to %s", h.NodeID, tz),
			Steps: []plugin.TaskStep{{
				Name:   fmt.Sprintf("Set timezone to %s", tz),
				Module: "community.general.timezone",
				Params: map[string]any{"name": tz},
			}},
		}, nil
	case "set-ntp":
		enabled, _ := boolOption(opts, "enabled")
		value := "false"
		if enabled {
			value = "true"
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Set NTP synchronization to %s on %s", value, h.NodeID),
			Steps: []plugin.TaskStep{{
				Name:   fmt.Sprintf("Set NTP synchronization to %s", value),
				Module: "ansible.builtin.command",
				Params: map[string]any{"argv": []string{"timedatectl", "set-ntp", value}},
			}},
		}, nil
	case "set-time":
		timestamp, _ := opts["time"].(string)
		timestamp = strings.TrimSpace(timestamp)
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Set clock on %s to %s", h.NodeID, timestamp),
			Steps: []plugin.TaskStep{{
				Name:   fmt.Sprintf("Set host clock to %s", timestamp),
				Module: "ansible.builtin.command",
				Params: map[string]any{"argv": []string{"timedatectl", "set-time", timestamp}},
			}},
		}, nil
	default:
		return plugin.TaskSpec{}, fmt.Errorf("unsupported clock action: %s", action)
	}
}
