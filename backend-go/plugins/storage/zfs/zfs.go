package zfs

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

const (
	// PluginID is the canonical identifier for the ZFS storage plugin.
	PluginID = "storage/zfs"
	// SettingsPageID is the settings page identifier for datacenter ZFS defaults.
	SettingsPageID = "storage/zfs"
	// DefaultPoolName is the fallback ZFS pool name when no per-host override or setting is configured.
	DefaultPoolName = "tank"
	// DefaultScrubIntervalDays is the default interval in days between pool scrubs.
	DefaultScrubIntervalDays = 30
)

// Settings field keys for the ZFS datacenter settings page.
const (
	FieldDefaultPool                  = "defaultPool"
	FieldScrubIntervalDays            = "scrubIntervalDays"
	FieldAutoSnapshot                 = "autoSnapshot"
	FieldSnapshotKeepLast             = "snapshotKeepLast"
	FieldSnapshotKeepDaily            = "snapshotKeepDaily"
	FieldSnapshotKeepWeekly           = "snapshotKeepWeekly"
	FieldSnapshotKeepMonthly          = "snapshotKeepMonthly"
	FieldEncryptionPassphraseVaultVar = "encryptionPassphraseVaultVar"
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

// Plugin implements ZFS pool and dataset inspection and mutation.
type Plugin struct{}

func New() *Plugin {
	return &Plugin{}
}

func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindStorage,
		Name:        "zfs",
		Label:       "ZFS Storage",
		Icon:        "inventory_2",
		Description: "OpenZFS pools, datasets, snapshots, and background scrub management",
		Order:       10,
	}
}

func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"dnf": {"zfs"},
			"apt": {"zfsutils-linux"},
			"apk": {"zfs"},
		},
		ControllerCollections: []string{
			"community.general",
		},
	}
}

// CollectionSchedule returns the polling and cache TTL schedule for ZFS storage inspection.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindStorage)
}

// CollectionSchema documents the payload structure returned by Read.
// v5 adds the typed pool status (poolStatus, poolStatusSummary) parsed from
// the raw zpool status text, on top of the v4 snapshot retention plan.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v5",
		RootKey:     "zfsList",
		Description: p.Meta().Description,
	}
}

// CategorizedSettingsPage declares the datacenter-scoped settings schema for ZFS defaults.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	retention := DefaultRetentionPolicy()
	return settingsframework.NewPageBuilder(SettingsPageID, "ZFS Storage Defaults").
		WithIcon(p.Meta().Icon).
		WithCategory(string(p.Meta().Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(p.Meta().Order).
		WithDescription("Datacenter-wide OpenZFS scrub cadence and snapshot retention defaults.").
		StringField(
			FieldDefaultPool,
			"Default Pool Name",
			DefaultPoolName,
			settingsframework.WithPlaceholder(DefaultPoolName),
			settingsframework.WithDescription("Fallback ZFS pool name when no per-host pool is specified."),
		).
		IntField(
			FieldScrubIntervalDays,
			"Scrub Interval (Days)",
			DefaultScrubIntervalDays,
			settingsframework.WithMinMax(1, 365),
			settingsframework.WithDescription("Recommended interval in days between pool integrity scrubs."),
		).
		BoolField(
			FieldAutoSnapshot,
			"Enable Automatic Snapshots",
			true,
			settingsframework.WithDescription("Enable periodic automatic ZFS snapshots across managed pools."),
		).
		IntField(
			FieldSnapshotKeepLast,
			"Keep Last Snapshots",
			retention.KeepLast,
			settingsframework.WithMinMax(0, maxRetentionWindow),
			settingsframework.WithDescription("Always keep the N newest snapshots of each dataset (0 disables)."),
		).
		IntField(
			FieldSnapshotKeepDaily,
			"Keep Daily Snapshots",
			retention.KeepDaily,
			settingsframework.WithMinMax(0, maxRetentionWindow),
			settingsframework.WithDescription("Keep the newest snapshot of each of the last N UTC days (0 disables)."),
		).
		IntField(
			FieldSnapshotKeepWeekly,
			"Keep Weekly Snapshots",
			retention.KeepWeekly,
			settingsframework.WithMinMax(0, maxRetentionWindow),
			settingsframework.WithDescription("Keep the newest snapshot of each of the last N ISO weeks (0 disables)."),
		).
		IntField(
			FieldSnapshotKeepMonthly,
			"Keep Monthly Snapshots",
			retention.KeepMonthly,
			settingsframework.WithMinMax(0, maxRetentionWindow),
			settingsframework.WithDescription("Keep the newest snapshot of each of the last N calendar months (0 disables)."),
		).
		SecretField(
			FieldEncryptionPassphraseVaultVar,
			"Encryption Passphrase Vault Variable",
			settingsframework.WithPlaceholder("vault_zfs_passphrase"),
			settingsframework.WithDescription("Ansible Vault variable name holding the dataset encryption passphrase."),
		).
		BuildCategorized()
}

// SettingsPage returns the underlying plugin.SettingsPage for legacy settings consumers.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

// DefaultPool returns the persisted datacenter default pool name or DefaultPoolName.
func DefaultPool() string {
	return settingsframework.NewStoreAdapter(nil).StringOrDefault(SettingsPageID, FieldDefaultPool, DefaultPoolName)
}

// ScrubIntervalDays returns the persisted datacenter scrub interval in days or DefaultScrubIntervalDays.
func ScrubIntervalDays() int {
	return settingsframework.NewStoreAdapter(nil).IntOrDefault(SettingsPageID, FieldScrubIntervalDays, DefaultScrubIntervalDays)
}

// AutoSnapshotEnabled returns the persisted automatic snapshot toggle or true by default.
func AutoSnapshotEnabled() bool {
	return settingsframework.NewStoreAdapter(nil).BoolOrDefault(SettingsPageID, FieldAutoSnapshot, true)
}

// RetentionPolicyFromSettings returns the persisted snapshot retention windows,
// normalized, with DefaultRetentionPolicy as the per-field fallback.
func RetentionPolicyFromSettings() RetentionPolicy {
	defaults := DefaultRetentionPolicy()
	store := settingsframework.NewStoreAdapter(nil)
	return NormalizeRetentionPolicy(RetentionPolicy{
		KeepLast:    store.IntOrDefault(SettingsPageID, FieldSnapshotKeepLast, defaults.KeepLast),
		KeepDaily:   store.IntOrDefault(SettingsPageID, FieldSnapshotKeepDaily, defaults.KeepDaily),
		KeepWeekly:  store.IntOrDefault(SettingsPageID, FieldSnapshotKeepWeekly, defaults.KeepWeekly),
		KeepMonthly: store.IntOrDefault(SettingsPageID, FieldSnapshotKeepMonthly, defaults.KeepMonthly),
	})
}

// EncryptionPassphraseVaultVar returns the configured unmasked vault variable name if set.
func EncryptionPassphraseVaultVar() (string, bool) {
	return settingsframework.NewStoreAdapter(nil).SecretValue(SettingsPageID, FieldEncryptionPassphraseVaultVar)
}

// ContextMenuEntries contributes ZFS storage actions to the UI context menu for compatible hosts.
func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	return newapi.NewContextMenuBuilder(PluginID).
		WithTarget(newapi.TargetStorage).
		WithGroup(string(plugin.KindStorage)).
		AddAction("zfs-scrub", "Scrub Pool", "cleaning_services", "scrub", 10).
		AddAction("zfs-snapshot", "Create Snapshot", "photo_camera", "snapshot", 20).
		AddAction("zfs-create-dataset", "Create Dataset", "create_new_folder", "create_dataset", 30).
		AddDangerAction("zfs-destroy-dataset", "Destroy Dataset", "delete_forever", "destroy_dataset",
			"Permanently delete this dataset and its contents?", 90).
		Build()
}

func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}

	out, err := r.RunCommand(ctx, "command -v zfs && command -v zpool")
	if err != nil || strings.TrimSpace(out) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "zfs or zpool command not found",
		}, nil
	}

	// Count pools
	poolOut, err := r.RunCommand(ctx, "zpool list -H -o name 2>/dev/null || true")
	if err == nil && strings.TrimSpace(poolOut) != "" && !strings.Contains(strings.ToLower(poolOut), "no pools") {
		pools := strings.Fields(strings.TrimSpace(poolOut))
		if len(pools) > 0 {
			return plugin.Detection{
				Detected: true,
				Status:   fmt.Sprintf("%d pool(s)", len(pools)),
				Details:  fmt.Sprintf("Pools: %s", strings.Join(pools, ", ")),
			}, nil
		}
	}

	return plugin.Detection{
		Detected: false,
		Status:   "NO_POOLS",
		Details:  "ZFS binaries present, but no active pools imported",
	}, nil
}

func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	cmd := "findmnt -J -l -t zfs 2>/dev/null || true; echo '===ZFS==='; (sudo -n zfs list 2>/dev/null || zfs list 2>/dev/null || echo 'NO_ZFS'); echo '===ZPOOL==='; (sudo -n zpool status 2>/dev/null || zpool status 2>/dev/null || echo 'NO_ZPOOL'); echo '===ZPOOL_LIST==='; (sudo -n zpool list -H 2>/dev/null || zpool list -H 2>/dev/null || echo 'NO_ZPOOL_LIST'); echo '===SNAPSHOTS==='; (sudo -n zfs list -H -p -t snapshot -o name,used,refer,creation 2>/dev/null || zfs list -H -p -t snapshot -o name,used,refer,creation 2>/dev/null || echo 'NO_SNAPSHOTS')"
	out, err := r.RunCommand(ctx, cmd)
	if err != nil {
		return nil, err
	}

	// Split the marker chain sequentially so a section never swallows the
	// markers (and payload) of the sections that follow it.
	parts := strings.SplitN(out, "===ZFS===", 2)
	sections := make(map[string]string, 5)
	sections["findmnt"] = strings.TrimSpace(parts[0])
	rest := ""
	if len(parts) > 1 {
		rest = parts[1]
	}
	segment := func(marker string) string {
		split := strings.SplitN(rest, marker, 2)
		rest = ""
		if len(split) > 1 {
			rest = split[1]
		}
		return strings.TrimSpace(split[0])
	}
	sections["zfsList"] = segment("===ZPOOL===")
	sections["zpoolStatus"] = segment("===ZPOOL_LIST===")
	sections["zpoolList"] = segment("===SNAPSHOTS===")
	sections["snapshots"] = strings.TrimSpace(rest)

	snaps, malformed := ParseSnapshots(sections["snapshots"])
	now := time.Now()
	summary := SummarizeSnapshots(snaps, now)
	summary.Malformed = malformed

	pools, poolMalformed := ParseZpoolStatus(sections["zpoolStatus"])

	return map[string]any{
		"findmnt":         sections["findmnt"],
		"zfsList":         sections["zfsList"],
		"zpoolStatus":     sections["zpoolStatus"],
		"zpoolList":       sections["zpoolList"],
		"snapshots":       CapSnapshots(snaps, 200), // newest first, 200 max
		"snapshotSummary": summary,
		// The plan covers every parsed snapshot, never only the capped list.
		"snapshotRetention": PlanRetention(snaps, RetentionPolicyFromSettings(), now),
		// Typed view of the raw zpoolStatus text; the raw key above is unchanged.
		"poolStatus":        pools,
		"poolStatusSummary": SummarizePoolStatus(pools, poolMalformed),
	}, nil
}

// ManagementActions returns the structured v2 management action specifications for ZFS.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "scrub",
				Label:       "Scrub Pool",
				Description: "Initiate or stop a storage pool data integrity scrub",
				Options: []plugin.OptionSchema{
					{Name: "pool", Type: "string", Required: true, Description: "ZFS pool name"},
					{Name: "state", Type: "select", Enum: []string{"scrubbing", "stopped"}, Default: "scrubbing", Description: "Scrub status"},
				},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "snapshot",
				Label:       "Create Snapshot",
				Description: "Take an atomic read-only point-in-time snapshot of a dataset",
				Options: []plugin.OptionSchema{
					{Name: "dataset", Type: "string", Required: true, Description: "Dataset path (e.g. tank/data)"},
					{Name: "snapshot", Type: "string", Required: true, Description: "Snapshot name tag (e.g. auto-2026-10-19)"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "snapshot_auto",
				Label:       "Create Timestamped Snapshot",
				Description: "Take a snapshot whose name carries the run timestamp (safe for recurring schedules)",
				Options: []plugin.OptionSchema{
					{Name: "dataset", Type: "string", Required: true, Description: "Dataset path (e.g. tank/data)"},
					{Name: "tag", Type: "string", Required: false, Default: "auto", Description: "Snapshot name prefix (letters, digits, dot, underscore, dash)"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "snapshot_send",
				Label:       "Replicate Snapshot",
				Description: "Send a snapshot to another dataset on this host (zfs send | zfs receive)",
				Options: []plugin.OptionSchema{
					{Name: "dataset", Type: "string", Required: true, Description: "Source dataset (e.g. tank/data)"},
					{Name: "snapshot", Type: "string", Required: true, Description: "Source snapshot name without @ (e.g. auto-20261222-180000)"},
					{Name: "target", Type: "string", Required: true, Description: "Destination dataset (e.g. tank/backup/data)"},
					{Name: "from", Type: "string", Required: false, Description: "Base snapshot for an incremental send (it must exist on both sides)"},
					{Name: "force", Type: "bool", Required: false, Default: false, Description: "Roll the target back to the last common snapshot before receiving (-F)"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "snapshot_prune",
				Label:       "Destroy Snapshots",
				Description: "Permanently destroy the named snapshots of one dataset (staged through the mutation queue)",
				Options: []plugin.OptionSchema{
					{Name: "dataset", Type: "string", Required: true, Description: "Dataset the snapshots belong to (e.g. tank/data)"},
					{Name: "snapshots", Type: "string", Required: true, Description: "Snapshot names without @, separated by commas or newlines (max 200)"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Dangerous:        true,
			ConfirmPrompt:    "Permanently destroy these ZFS snapshots?",
			Idempotent:       false,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "snapshot_send_remote",
				Label:       "Replicate Snapshot to Remote Host",
				Description: "Send a snapshot to a dataset on another host over ssh (zfs send | ssh ... zfs receive)",
				Options: []plugin.OptionSchema{
					{Name: "dataset", Type: "string", Required: true, Description: "Source dataset (e.g. tank/data)"},
					{Name: "snapshot", Type: "string", Required: true, Description: "Source snapshot name without @ (e.g. auto-20261222-180000)"},
					{Name: "target", Type: "string", Required: true, Description: "Destination dataset on the remote host (e.g. backup/tank/data)"},
					{Name: "remote_host", Type: "string", Required: true, Description: "Remote host: ssh alias, hostname or IPv4 address"},
					{Name: "remote_user", Type: "string", Required: false, Description: "ssh user on the remote host (default: the ssh config user)"},
					{Name: "remote_port", Type: "string", Required: false, Description: "ssh port 1-65535 (default: 22)"},
					{Name: "from", Type: "string", Required: false, Description: "Base snapshot for an incremental send (it must exist on both sides)"},
					{Name: "force", Type: "bool", Required: false, Default: false, Description: "Roll the remote target back to the last common snapshot before receiving (-F)"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "create_dataset",
				Label:       "Create Dataset",
				Description: "Create a new ZFS filesystem dataset",
				Options: []plugin.OptionSchema{
					{Name: "name", Type: "string", Required: true, Description: "Dataset path (e.g. tank/containers)"},
					{Name: "mountpoint", Type: "string", Required: false, Description: "Custom mountpoint path"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "destroy_dataset",
				Label:       "Destroy Dataset",
				Description: "Permanently delete a dataset and its contents",
				Options: []plugin.OptionSchema{
					{Name: "name", Type: "string", Required: true, Description: "Dataset path to destroy"},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Dangerous:        true,
			ConfirmPrompt:    "Permanently delete this dataset and its contents?",
			InvalidatesKinds: []plugin.Kind{plugin.KindStorage},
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

// ValidateAction validates options for a ZFS management action against its schema.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	for _, spec := range p.ManagementActions() {
		if strings.EqualFold(spec.Name, action) {
			if err := newapi.ValidateManagementOptions(spec, opts); err != nil {
				return err
			}
			return rejectUnknownOptions(spec, opts)
		}
	}
	return fmt.Errorf("unsupported zfs action: %s", action)
}

// rejectUnknownOptions rejects option keys the action does not declare, so a
// misspelled dataset or tag fails loudly instead of being silently ignored.
// ValidateManagementOptions only checks required fields and enums.
func rejectUnknownOptions(spec newapi.ManagementActionSpec, opts map[string]any) error {
	known := make(map[string]struct{}, len(spec.Options))
	for _, opt := range spec.Options {
		known[opt.Name] = struct{}{}
	}
	unknown := make([]string, 0, len(opts))
	for key := range opts {
		if _, ok := known[key]; !ok {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return fmt.Errorf("unknown option %q for action %q", unknown[0], spec.Name)
}

func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	norm := strings.ToLower(strings.TrimSpace(action))
	switch norm {
	case "scrub":
		pool, _ := opts["pool"].(string)
		if pool == "" {
			return plugin.TaskSpec{}, fmt.Errorf("pool name is required")
		}
		state, _ := opts["state"].(string)
		if state == "" {
			state = "scrubbing"
		}
		if err := p.ValidateAction(h, norm, map[string]any{"pool": pool, "state": state}); err != nil {
			return plugin.TaskSpec{}, err
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Scrub ZFS pool %s", pool),
			Steps: []plugin.TaskStep{
				{
					Name:   fmt.Sprintf("Ensure ZFS pool %s scrub is %s", pool, state),
					Module: "community.general.zpool",
					Become: plugin.BoolPtr(true),
					Params: map[string]any{
						"name":  pool,
						"state": state,
					},
				},
			},
		}, nil

	case "snapshot":
		dataset, _ := opts["dataset"].(string)
		snapName, _ := opts["snapshot"].(string)
		if dataset == "" || snapName == "" {
			return plugin.TaskSpec{}, fmt.Errorf("dataset and snapshot name are required")
		}
		target := fmt.Sprintf("%s@%s", dataset, snapName)
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Snapshot ZFS dataset %s", target),
			Steps: []plugin.TaskStep{
				{
					Name:   fmt.Sprintf("Create snapshot %s", target),
					Module: "community.general.zfs",
					Become: plugin.BoolPtr(true),
					Params: map[string]any{
						"name":  target,
						"state": "present",
					},
				},
			},
		}, nil

	case "snapshot_auto":
		dataset, _ := opts["dataset"].(string)
		tag, _ := opts["tag"].(string)
		cmd, err := TimestampedSnapshotCommand(dataset, tag)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		if tag == "" {
			tag = DefaultAutoSnapshotTag
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Snapshot ZFS dataset %s@%s", dataset, tag),
			Steps: []plugin.TaskStep{
				{
					Name:   "Create timestamped snapshot",
					Module: "ansible.builtin.shell",
					Become: plugin.BoolPtr(true),
					Params: map[string]any{"cmd": cmd},
				},
			},
		}, nil

	case "snapshot_send":
		dataset, _ := opts["dataset"].(string)
		snapshot, _ := opts["snapshot"].(string)
		target, _ := opts["target"].(string)
		from, _ := opts["from"].(string)
		force := false
		switch v := opts["force"].(type) {
		case bool:
			force = v
		case string:
			force = v == "true"
		}
		cmd, err := SnapshotSendCommand(dataset, snapshot, target, from, force)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Replicate ZFS snapshot %s@%s to %s", dataset, snapshot, target),
			Steps: []plugin.TaskStep{{
				Name:   fmt.Sprintf("Send snapshot to %s", target),
				Module: "ansible.builtin.shell",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{"cmd": cmd, "executable": "/bin/bash"},
			}},
		}, nil

	case "snapshot_prune":
		dataset, _ := opts["dataset"].(string)
		snapshots, _ := opts["snapshots"].(string)
		targets, err := SnapshotPruneTargets(dataset, snapshots)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		steps := make([]plugin.TaskStep, 0, len(targets))
		for _, target := range targets {
			steps = append(steps, plugin.TaskStep{
				Name:   fmt.Sprintf("Destroy snapshot %s", target),
				Module: "ansible.builtin.command",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{"argv": []string{"zfs", "destroy", target}},
			})
		}
		return plugin.TaskSpec{
			Name:  fmt.Sprintf("Destroy %d ZFS snapshots on %s", len(targets), dataset),
			Steps: steps,
		}, nil

	case "snapshot_send_remote":
		dataset, _ := opts["dataset"].(string)
		snapshot, _ := opts["snapshot"].(string)
		target, _ := opts["target"].(string)
		from, _ := opts["from"].(string)
		remoteHost, _ := opts["remote_host"].(string)
		remoteUser, _ := opts["remote_user"].(string)
		remotePort, _ := opts["remote_port"].(string)
		force := false
		switch v := opts["force"].(type) {
		case bool:
			force = v
		case string:
			force = v == "true"
		}
		cmd, err := SnapshotSendRemoteCommand(dataset, snapshot, target, from, remoteHost, remoteUser, remotePort, force)
		if err != nil {
			return plugin.TaskSpec{}, err
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Replicate ZFS snapshot %s@%s to %s:%s", dataset, snapshot, remoteHost, target),
			Steps: []plugin.TaskStep{{
				Name:   fmt.Sprintf("Send snapshot to %s:%s", remoteHost, target),
				Module: "ansible.builtin.shell",
				Become: plugin.BoolPtr(true),
				Params: map[string]any{"cmd": cmd, "executable": "/bin/bash"},
			}},
		}, nil

	case "create_dataset":
		name, _ := opts["name"].(string)
		if name == "" {
			return plugin.TaskSpec{}, fmt.Errorf("dataset name is required")
		}
		params := map[string]any{
			"name":  name,
			"state": "present",
		}
		if mp, ok := opts["mountpoint"].(string); ok && mp != "" {
			params["mountpoint"] = mp
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Create ZFS dataset %s", name),
			Steps: []plugin.TaskStep{
				{
					Name:   fmt.Sprintf("Create ZFS dataset %s", name),
					Module: "community.general.zfs",
					Become: plugin.BoolPtr(true),
					Params: params,
				},
			},
		}, nil

	case "destroy_dataset":
		name, _ := opts["name"].(string)
		if name == "" {
			return plugin.TaskSpec{}, fmt.Errorf("dataset name is required")
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Destroy ZFS dataset %s", name),
			Steps: []plugin.TaskStep{
				{
					Name:   fmt.Sprintf("Destroy ZFS dataset %s", name),
					Module: "community.general.zfs",
					Become: plugin.BoolPtr(true),
					Params: map[string]any{
						"name":  name,
						"state": "absent",
					},
				},
			},
		}, nil

	default:
		return plugin.TaskSpec{}, fmt.Errorf("unsupported zfs action: %s", action)
	}
}

// CompileTask implements newapi.TaskCompileProvider to compile typed TaskRequests into Ansible TaskSpecs.
func (p *Plugin) CompileTask(ctx context.Context, h plugin.HostFacts, req newapi.TaskRequest) (plugin.TaskSpec, error) {
	params := make(map[string]any, len(req.Params))
	for k, v := range req.Params {
		params[k] = v
	}

	action := strings.TrimSpace(req.Action)
	if action == "" {
		if a, ok := params["action"].(string); ok && strings.TrimSpace(a) != "" {
			action = strings.TrimSpace(a)
		} else if op, ok := params["operation"].(string); ok && strings.TrimSpace(op) != "" {
			action = strings.TrimSpace(op)
		}
	}
	if action == "" {
		return plugin.TaskSpec{}, fmt.Errorf("action is required for plugin %s", PluginID)
	}

	// Normalize TaskTypeStorageOp "target" parameter into the action-specific option key when needed.
	if target, ok := params["target"].(string); ok && strings.TrimSpace(target) != "" {
		switch strings.ToLower(action) {
		case "scrub":
			if _, hasPool := params["pool"]; !hasPool {
				params["pool"] = strings.TrimSpace(target)
			}
		case "snapshot":
			if _, hasDataset := params["dataset"]; !hasDataset {
				params["dataset"] = strings.TrimSpace(target)
			}
		case "create_dataset", "destroy_dataset":
			if _, hasName := params["name"]; !hasName {
				params["name"] = strings.TrimSpace(target)
			}
		}
	}

	return p.Compile(h, action, params)
}
