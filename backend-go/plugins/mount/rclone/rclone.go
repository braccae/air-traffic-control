// Package rclone implements the mount/rclone plugin: rclone remote detection,
// datacenter-wide global settings (SettingsPageProvider), and declarative
// compilation of the unit/drop-in/file/mount tasks that install a remote on a
// device and expose it as a live mount.
//
// Secrets never reach this plugin in plaintext. The coordinator decrypts a remote
// from ATC's Ansible Vault store (vault_variables) with Vault Audit logging,
// converts secret fields to rclone's own obscured form (rclone obscure), and
// passes the resulting rclone.conf section as opaque text. This plugin writes
// that section with ansible.builtin.blockinfile guarded by no_log, so neither unit
// files, drop-ins, nor Ansible logs ever contain rclone credentials.
package rclone

import (
	"context"
	"fmt"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/systemd"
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
)

func init() {
	_ = plugin.Register(New())
}

// SettingsPageID is the route slug of the datacenter-wide rclone settings page
// contributed by this module.
const SettingsPageID = "mount/rclone"

// Defaults for rclone mounts when per-install overrides are omitted.
const (
	DefaultMountBaseDir = "/mnt/rclone"
	DefaultMountPolicy  = "systemd-mount"
	DefaultMountOptions = "--vfs-cache-mode writes --dir-cache-time 5m"
	DefaultMountUser    = "root"
)

// Plugin provides rclone remote inspection, global defaults, and mount installation.
type Plugin struct{}

// New constructs a new rclone plugin instance.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          "mount/rclone",
		Kind:        plugin.KindMount,
		Name:        "rclone",
		Label:       "Rclone Mounts",
		Icon:        "cloud_queue",
		Description: "Mount cloud and remote storage on the host via rclone (systemd / fstab / script)",
		Order:       10,
	}
}

// CollectionSchedule returns the standard polling cadence and cache TTL
// schedule for rclone mount telemetry inspection.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "mounts",
		Description: p.Meta().Description,
	}
}

// CategorizedSettingsPage declares datacenter-wide rclone remote and mount
// defaults via the v2 settings framework.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	return settingsframework.NewPageBuilder(SettingsPageID, "Rclone Remotes & Mount Defaults").
		WithIcon("cloud_queue").
		WithCategory(string(plugin.KindMount)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(25).
		WithDescription("Datacenter-wide rclone remote defaults (base mount path, default mount strategy, VFS cache flags) and guided rclone.conf remote vault storage.").
		StringField("defaultMountBaseDir", "Default Mount Base Directory", DefaultMountBaseDir,
			settingsframework.WithRequired(true),
			settingsframework.WithPlaceholder(DefaultMountBaseDir),
			settingsframework.WithDescription("Base directory under which remotes mount by default (e.g. /mnt/rclone/<remote>).")).
		SelectField("defaultPolicy", "Default Client Mount Policy", DefaultMountPolicy, []plugin.SettingsFieldOption{
			{Value: "systemd-mount", Label: "systemd mount (rclone-<name>.service)"},
			{Value: "systemd-automount", Label: "systemd automount (.mount + .automount pair)"},
			{Value: "fstab", Label: "/etc/fstab entry (fuse.rclone)"},
			{Value: "script", Label: "Service script (/usr/local/bin/rclone-mount-<name>.sh)"},
		}, settingsframework.WithDescription("Default mount strategy used when installing a remote to a Linux client.")).
		StringField("defaultMountOptions", "Default rclone Mount Flags", DefaultMountOptions,
			settingsframework.WithPlaceholder(DefaultMountOptions),
			settingsframework.WithDescription("Extra flags passed to `rclone mount` when a client does not specify custom options.")).
		StringField("defaultMountUser", "Default Mount Owner User", DefaultMountUser,
			settingsframework.WithPlaceholder(DefaultMountUser),
			settingsframework.WithDescription("System user that owns the FUSE mount process on target hosts.")).
		SecretField("configPasswordVaultVar", "rclone.conf Encryption Password Vault Variable",
			settingsframework.WithPlaceholder("vault_rclone_config_password"),
			settingsframework.WithDescription("Optional Ansible Vault variable holding RCLONE_CONFIG_PASS. Never stored or returned in plaintext.")).
		BuildCategorized()
}

// SettingsPage implements plugin.SettingsPageProvider so datacenter-wide rclone
// defaults and remote management appear in the Datacenter Settings view and the
// global settings framework.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

func globalSetting(field, fallback string) string {
	return settingsframework.NewStoreAdapter(nil).StringOrDefault(SettingsPageID, field, fallback)
}

// ContextMenuEntries provides rclone mount actions for compatible Linux hosts.
func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	meta := p.Meta()
	return newapi.NewContextMenuBuilder(meta.ID).
		WithTarget(newapi.TargetNode).
		WithGroup(string(meta.Kind)).
		AddAction("install_remote", "Install Remote", "cloud_upload", "install_remote", 10).
		AddDangerAction("remove_remote", "Remove Remote", "cloud_off", "remove_remote",
			"Unmount and remove this rclone remote from the host?", 90).
		Build()
}

func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	// FUSE mounts are a Linux concept; rclone mount is not usable on Windows or
	// router/switch targets.
	return h.OSFamily == "linux"
}

func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"dnf": {"rclone", "fuse"},
			"apt": {"rclone", "fuse3"},
			"apk": {"rclone", "fuse"},
		},
		ControllerCollections: []string{"ansible.builtin", "ansible.posix", "community.general"},
	}
}

func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}

	out, err := r.RunCommand(ctx, "command -v rclone")
	if err != nil || strings.TrimSpace(out) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "rclone binary not found",
		}, nil
	}
	bin := strings.TrimSpace(out)

	// Report the count of active rclone mounts honestly; absence of any mount is
	// not an error, it is simply zero.
	mounts := 0
	if mout, merr := r.RunCommand(ctx, "mount 2>/dev/null | grep -c 'fuse.rclone' || true"); merr == nil {
		if n := strings.TrimSpace(mout); n != "" {
			mounts = atoiSafe(n)
		}
	}

	status := "ONLINE"
	if mounts > 0 {
		status = fmt.Sprintf("%d mount(s)", mounts)
	}

	return plugin.Detection{
		Detected: true,
		Status:   status,
		Details:  fmt.Sprintf("rclone at %s", bin),
	}, nil
}

func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	remotes := []string{}
	if out, err := r.RunCommand(ctx, "rclone listremotes 2>/dev/null || true"); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				remotes = append(remotes, strings.TrimSuffix(line, ":"))
			}
		}
	}

	mountLines := []string{}
	if out, err := r.RunCommand(ctx, "mount 2>/dev/null | grep 'fuse.rclone' || true"); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if strings.TrimSpace(line) != "" {
				mountLines = append(mountLines, strings.TrimSpace(line))
			}
		}
	}

	return map[string]any{
		"remotes": remotes,
		"mounts":  mountLines,
	}, nil
}

// ManagementActions returns the v2 management action specifications for rclone mounts.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "install_remote",
				Label:       "Install Remote",
				Description: "Write an rclone remote config to the device and install its mount using the chosen policy",
				Options: []plugin.OptionSchema{
					{Name: "name", Type: "string", Required: true, Description: "rclone remote name (e.g. hetzner)"},
					{Name: "configContent", Type: "string", Required: true, Secret: true, Description: "rclone.conf section (obscured secret values only)"},
					{Name: "mountTarget", Type: "string", Required: true, Description: "Absolute mount point (e.g. /mnt/rclone/hetzner)"},
					{Name: "policy", Type: "select", Required: false, Default: "systemd-mount", Enum: []string{"systemd-mount", "systemd-automount", "fstab", "script"}, Description: "Mount strategy"},
					{Name: "mountOptions", Type: "string", Required: false, Default: "--vfs-cache-mode writes --dir-cache-time 5m", Description: "Extra rclone mount arguments"},
					{Name: "mountUser", Type: "string", Required: false, Default: "root", Description: "User that owns the FUSE mount"},
					{Name: "scope", Type: "select", Required: false, Default: "system", Enum: []string{"system", "user"}, Description: "systemd manager scope"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			Dangerous:        false,
			InvalidatesKinds: []plugin.Kind{plugin.KindMount},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "remove_remote",
				Label:       "Remove Remote",
				Description: "Unmount and remove a previously installed rclone remote",
				Options: []plugin.OptionSchema{
					{Name: "name", Type: "string", Required: true, Description: "rclone remote name"},
					{Name: "mountTarget", Type: "string", Required: false, Description: "Mount point to unmount"},
					{Name: "policy", Type: "select", Required: false, Default: "systemd-mount", Enum: []string{"systemd-mount", "systemd-automount", "fstab", "script"}, Description: "Mount strategy used at install time"},
					{Name: "scope", Type: "select", Required: false, Default: "system", Enum: []string{"system", "user"}, Description: "systemd manager scope"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Unmount and remove this rclone remote from the host?",
			InvalidatesKinds: []plugin.Kind{plugin.KindMount},
		},
	}
}

func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// ValidateAction validates options for a declared rclone management action.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	for _, spec := range p.ManagementActions() {
		if strings.EqualFold(spec.Name, action) {
			return newapi.ValidateManagementOptions(spec, opts)
		}
	}
	return fmt.Errorf("unsupported %s action: %s", p.Meta().Name, action)
}

func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	switch strings.ToLower(action) {
	case "install_remote":
		return compileInstall(h, opts)
	case "remove_remote":
		return compileRemove(h, opts)
	default:
		return plugin.TaskSpec{}, fmt.Errorf("unsupported rclone action: %s", action)
	}
}

// CompileTask adapts a typed v2 TaskRequest to the plugin's declarative
// Ansible TaskSpec compiler.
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

func str(opts map[string]any, key, def string) string {
	if v, ok := opts[key]; ok {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return def
}

// isNonSystemdHost reports whether the target host uses OpenRC / SysV rather
// than systemd, matching backend-go/plugins/system/service conventions.
func isNonSystemdHost(h plugin.HostFacts) bool {
	if h.Overrides != nil {
		if initSys, ok := h.Overrides["initSystem"]; ok && initSys != "" && initSys != "systemd" {
			return true
		}
		if osDesc, ok := h.Overrides["osDescription"]; ok && strings.Contains(strings.ToLower(osDesc), "alpine") {
			return true
		}
	}
	return false
}

func compileInstall(h plugin.HostFacts, opts map[string]any) (plugin.TaskSpec, error) {
	name := str(opts, "name", "")
	if name == "" {
		return plugin.TaskSpec{}, fmt.Errorf("remote name is required")
	}
	if !isSafeRemoteName(name) {
		return plugin.TaskSpec{}, fmt.Errorf("invalid remote name %q: use letters, digits, dash, underscore, dot", name)
	}
	configContent := str(opts, "configContent", "")
	if configContent == "" {
		return plugin.TaskSpec{}, fmt.Errorf("configContent is required")
	}
	target := str(opts, "mountTarget", "")
	if target == "" {
		return plugin.TaskSpec{}, fmt.Errorf("mountTarget is required")
	}
	if !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\n\r\x00;`$&|<>\"") {
		return plugin.TaskSpec{}, fmt.Errorf("invalid mountTarget %q: must be a safe absolute path", target)
	}
	policy := str(opts, "policy", globalSetting("defaultPolicy", DefaultMountPolicy))
	mountOptions := str(opts, "mountOptions", globalSetting("defaultMountOptions", DefaultMountOptions))
	mountUser := str(opts, "mountUser", globalSetting("defaultMountUser", DefaultMountUser))

	if !validPolicy(policy) {
		return plugin.TaskSpec{}, fmt.Errorf("invalid mount policy %q", policy)
	}

	scope, err := systemd.ParseScope(str(opts, "scope", "system"))
	if err != nil {
		return plugin.TaskSpec{}, err
	}

	// Non-systemd Linux fallback: if systemd is absent and a systemd-mount or
	// systemd-automount policy was requested, degrade gracefully to fstab.
	if isNonSystemdHost(h) && (policy == "systemd-mount" || policy == "systemd-automount") {
		policy = "fstab"
	}

	// Every policy starts by ensuring the remote config section exists on the host.
	// blockinfile is idempotent (markers) and no_log keeps obscured values out of
	// the Ansible output.
	steps := []plugin.TaskStep{
		{
			Name:   fmt.Sprintf("Ensure rclone config directory for %s", name),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  "/root/.config/rclone",
				"state": "directory",
				"mode":  "0700",
			},
		},
		{
			Name:   fmt.Sprintf("Write obscured rclone remote %s", name),
			Module: "ansible.builtin.blockinfile",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":   "/root/.config/rclone/rclone.conf",
				"create": true,
				"mode":   "0600",
				"marker": fmt.Sprintf("# {mark} ATC rclone remote: %s", name),
				"block":  configContent,
				"no_log": true,
			},
		},
	}

	switch policy {
	case "systemd-mount":
		unitSteps, err := serviceUnitSteps(name, target, mountOptions, mountUser, scope, false)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		steps = append(steps, unitSteps...)
	case "systemd-automount":
		unitSteps, err := serviceUnitSteps(name, target, mountOptions, mountUser, scope, true)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		steps = append(steps, unitSteps...)
	case "fstab":
		steps = append(steps,
			plugin.TaskStep{
				Name:   fmt.Sprintf("Create directory %s", target),
				Module: "ansible.builtin.file",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{
					"path":  target,
					"state": "directory",
					"mode":  "0755",
				},
			},
			plugin.TaskStep{
				Name:   fmt.Sprintf("Mount rclone remote %s via fstab", name),
				Module: "ansible.posix.mount",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{
					"path":   target,
					"src":    fmt.Sprintf("%s:", name),
					"fstype": "fuse.rclone",
					"opts":   fmt.Sprintf("x-systemd.automount,_netdev,user,args2env,%s", strings.ReplaceAll(mountOptions, " ", ",")),
					"state":  "mounted",
				},
			},
		)
	case "script":
		scriptSteps, err := scriptPolicySteps(name, target, mountOptions, mountUser, scope)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		steps = append(steps, scriptSteps...)
	}

	return plugin.TaskSpec{
		Name:  fmt.Sprintf("Install rclone remote %s (%s)", name, policy),
		Steps: steps,
		SecretsMasked: map[string]string{
			"configContent": "•••••••• (rclone obscured config)",
		},
	}, nil
}

// systemdUnitParams builds the parameter map for `ansible.builtin.systemd_service`
// respecting system vs user scope conventions from `backend-go/pkg/systemd`.
func systemdUnitParams(scope systemd.Scope, extra map[string]any) map[string]any {
	params := make(map[string]any, len(extra)+2)
	for k, v := range extra {
		params[k] = v
	}
	if scope == systemd.ScopeUser {
		params["scope"] = string(systemd.ScopeUser)
	}
	return params
}

// systemdUnitBecome is the task-level escalation for a systemd step: system
// units are managed as root, user units as the connecting user.
func systemdUnitBecome(scope systemd.Scope) *bool {
	if scope == systemd.ScopeUser {
		return nil
	}
	return plugin.BoolPtr(true)
}

// serviceUnitSteps compiles the systemd unit(s), their `/etc/systemd/system/<unit>.d/atc-rclone.conf`
// drop-in subfolder overrides, and `ansible.builtin.systemd_service` activation steps.
func serviceUnitSteps(name, target, mountOptions, mountUser string, scope systemd.Scope, automount bool) ([]plugin.TaskStep, error) {
	steps := []plugin.TaskStep{
		{
			Name:   fmt.Sprintf("Create directory %s", target),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  target,
				"state": "directory",
				"mode":  "0755",
			},
		},
	}

	if automount {
		mountUnitName, err := systemd.NormalizeUnitName(MountUnitName(target))
		if err != nil {
			return nil, err
		}
		automountUnitName, err := systemd.NormalizeUnitName(AutomountUnitName(target))
		if err != nil {
			return nil, err
		}
		dropInDir := DropInDir(mountUnitName)
		dropInFile := DropInPath(mountUnitName, DefaultDropInFile)

		steps = append(steps,
			plugin.TaskStep{
				Name:   fmt.Sprintf("Install %s", mountUnitName),
				Module: "ansible.builtin.copy",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{
					"dest":    fmt.Sprintf("/etc/systemd/system/%s", mountUnitName),
					"content": mountUnit(name, target, mountOptions),
					"owner":   "root",
					"group":   "root",
					"mode":    "0644",
				},
			},
			plugin.TaskStep{
				Name:   fmt.Sprintf("Ensure drop-in directory %s", dropInDir),
				Module: "ansible.builtin.file",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{
					"path":  dropInDir,
					"state": "directory",
					"owner": "root",
					"group": "root",
					"mode":  "0755",
				},
			},
			plugin.TaskStep{
				Name:   fmt.Sprintf("Write ATC drop-in %s", dropInFile),
				Module: "ansible.builtin.copy",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{
					"dest":    dropInFile,
					"content": mountDropIn(name, target, mountOptions),
					"owner":   "root",
					"group":   "root",
					"mode":    "0644",
				},
			},
			plugin.TaskStep{
				Name:   fmt.Sprintf("Install %s", automountUnitName),
				Module: "ansible.builtin.copy",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{
					"dest":    fmt.Sprintf("/etc/systemd/system/%s", automountUnitName),
					"content": automountUnit(name, target),
					"owner":   "root",
					"group":   "root",
					"mode":    "0644",
				},
			},
			plugin.TaskStep{
				Name:   "Reload systemd manager configuration",
				Module: "ansible.builtin.systemd_service",
				Become: systemdUnitBecome(scope),
				Params: systemdUnitParams(scope, map[string]any{
					"daemon_reload": true,
				}),
			},
			plugin.TaskStep{
				Name:   fmt.Sprintf("Enable and start %s", automountUnitName),
				Module: "ansible.builtin.systemd_service",
				Become: systemdUnitBecome(scope),
				Params: systemdUnitParams(scope, map[string]any{
					"name":    automountUnitName,
					"enabled": true,
					"state":   "started",
				}),
			},
		)
		return steps, nil
	}

	svcUnitName, err := systemd.NormalizeUnitName(ServiceUnitName(name))
	if err != nil {
		return nil, err
	}
	dropInDir := DropInDir(svcUnitName)
	dropInFile := DropInPath(svcUnitName, DefaultDropInFile)

	steps = append(steps,
		plugin.TaskStep{
			Name:   fmt.Sprintf("Install %s", svcUnitName),
			Module: "ansible.builtin.copy",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"dest":    fmt.Sprintf("/etc/systemd/system/%s", svcUnitName),
				"content": serviceUnit(name, target, mountOptions, mountUser),
				"owner":   "root",
				"group":   "root",
				"mode":    "0644",
			},
		},
		plugin.TaskStep{
			Name:   fmt.Sprintf("Ensure drop-in directory %s", dropInDir),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  dropInDir,
				"state": "directory",
				"owner": "root",
				"group": "root",
				"mode":  "0755",
			},
		},
		plugin.TaskStep{
			Name:   fmt.Sprintf("Write ATC drop-in %s", dropInFile),
			Module: "ansible.builtin.copy",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"dest":    dropInFile,
				"content": serviceDropIn(name, target, mountOptions, mountUser),
				"owner":   "root",
				"group":   "root",
				"mode":    "0644",
			},
		},
		plugin.TaskStep{
			Name:   "Reload systemd manager configuration",
			Module: "ansible.builtin.systemd_service",
			Become: systemdUnitBecome(scope),
			Params: systemdUnitParams(scope, map[string]any{
				"daemon_reload": true,
			}),
		},
		plugin.TaskStep{
			Name:   fmt.Sprintf("Enable and start %s", svcUnitName),
			Module: "ansible.builtin.systemd_service",
			Become: systemdUnitBecome(scope),
			Params: systemdUnitParams(scope, map[string]any{
				"name":    svcUnitName,
				"enabled": true,
				"state":   "started",
			}),
		},
	)

	return steps, nil
}

func scriptPolicySteps(name, target, mountOptions, mountUser string, scope systemd.Scope) ([]plugin.TaskStep, error) {
	svcUnitName, err := systemd.NormalizeUnitName(ServiceUnitName(name))
	if err != nil {
		return nil, err
	}
	dropInDir := DropInDir(svcUnitName)
	dropInFile := DropInPath(svcUnitName, DefaultDropInFile)

	return []plugin.TaskStep{
		{
			Name:   fmt.Sprintf("Create directory %s", target),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{"path": target, "state": "directory", "mode": "0755"},
		},
		{
			Name:   fmt.Sprintf("Install rclone-mount-%s.sh", name),
			Module: "ansible.builtin.copy",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"dest":    fmt.Sprintf("/usr/local/bin/rclone-mount-%s.sh", name),
				"content": mountScript(name, target, mountOptions),
				"owner":   "root",
				"group":   "root",
				"mode":    "0755",
			},
		},
		{
			Name:   fmt.Sprintf("Install %s", svcUnitName),
			Module: "ansible.builtin.copy",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"dest":    fmt.Sprintf("/etc/systemd/system/%s", svcUnitName),
				"content": scriptUnit(name),
				"owner":   "root",
				"group":   "root",
				"mode":    "0644",
			},
		},
		{
			Name:   fmt.Sprintf("Ensure drop-in directory %s", dropInDir),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  dropInDir,
				"state": "directory",
				"owner": "root",
				"group": "root",
				"mode":  "0755",
			},
		},
		{
			Name:   fmt.Sprintf("Write ATC drop-in %s", dropInFile),
			Module: "ansible.builtin.copy",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"dest":    dropInFile,
				"content": serviceDropIn(name, target, mountOptions, mountUser),
				"owner":   "root",
				"group":   "root",
				"mode":    "0644",
			},
		},
		{
			Name:   "Reload systemd manager configuration",
			Module: "ansible.builtin.systemd_service",
			Become: systemdUnitBecome(scope),
			Params: systemdUnitParams(scope, map[string]any{"daemon_reload": true}),
		},
		{
			Name:   fmt.Sprintf("Enable and start %s", svcUnitName),
			Module: "ansible.builtin.systemd_service",
			Become: systemdUnitBecome(scope),
			Params: systemdUnitParams(scope, map[string]any{
				"name":    svcUnitName,
				"enabled": true,
				"state":   "started",
			}),
		},
	}, nil
}

func compileRemove(_ plugin.HostFacts, opts map[string]any) (plugin.TaskSpec, error) {
	name := str(opts, "name", "")
	if name == "" {
		return plugin.TaskSpec{}, fmt.Errorf("remote name is required")
	}
	if !isSafeRemoteName(name) {
		return plugin.TaskSpec{}, fmt.Errorf("invalid remote name %q", name)
	}
	target := str(opts, "mountTarget", "")
	policy := str(opts, "policy", "systemd-mount")
	scope, err := systemd.ParseScope(str(opts, "scope", "system"))
	if err != nil {
		return plugin.TaskSpec{}, err
	}

	unitToStop := ServiceUnitName(name)
	if policy == "systemd-automount" && target != "" {
		unitToStop = AutomountUnitName(target)
	}
	normalizedUnit, err := systemd.NormalizeUnitName(unitToStop)
	if err != nil {
		return plugin.TaskSpec{}, err
	}

	steps := []plugin.TaskStep{
		{
			Name:   fmt.Sprintf("Stop %s", normalizedUnit),
			Module: "ansible.builtin.systemd_service",
			Become: systemdUnitBecome(scope),
			Params: systemdUnitParams(scope, map[string]any{
				"name":    normalizedUnit,
				"state":   "stopped",
				"enabled": false,
			}),
		},
		{
			Name:   fmt.Sprintf("Remove %s unit file", normalizedUnit),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  fmt.Sprintf("/etc/systemd/system/%s", normalizedUnit),
				"state": "absent",
			},
		},
		{
			Name:   fmt.Sprintf("Remove %s drop-in directory", normalizedUnit),
			Module: "ansible.builtin.file",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  DropInDir(normalizedUnit),
				"state": "absent",
			},
		},
		{
			Name:   fmt.Sprintf("Remove rclone config section for %s", name),
			Module: "ansible.builtin.blockinfile",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":   "/root/.config/rclone/rclone.conf",
				"marker": fmt.Sprintf("# {mark} ATC rclone remote: %s", name),
				"state":  "absent",
			},
		},
	}

	if target != "" {
		steps = append(steps, plugin.TaskStep{
			Name:   fmt.Sprintf("Unmount %s", target),
			Module: "ansible.posix.mount",
			Become: plugin.BoolPtr(true),
			Params: map[string]any{
				"path":  target,
				"state": "unmounted",
			},
		})
	}

	steps = append(steps, plugin.TaskStep{
		Name:   "Reload systemd manager configuration",
		Module: "ansible.builtin.systemd_service",
		Become: systemdUnitBecome(scope),
		Params: systemdUnitParams(scope, map[string]any{"daemon_reload": true}),
	})

	return plugin.TaskSpec{
		Name:  fmt.Sprintf("Remove rclone remote %s", name),
		Steps: steps,
	}, nil
}

func validPolicy(policy string) bool {
	switch policy {
	case "systemd-mount", "systemd-automount", "fstab", "script":
		return true
	}
	return false
}

func isSafeRemoteName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func atoiSafe(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return n
		}
		n = n*10 + int(r-'0')
	}
	return n
}
