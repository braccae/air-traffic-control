// Package hyperv implements Hyper-V virtual machine inventory and lifecycle
// for Windows hosts. Reads run PowerShell over the node's Windows transport
// (WinRM or OpenSSH); mutations are compiled into declarative
// microsoft.hyperv.hv_vm_state Ansible tasks for the mutation queue.
package hyperv

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/winshell"
)

const (
	// PluginID is the canonical identifier for the Hyper-V VM plugin.
	PluginID = "vm/hyperv"
	// CollectionHyperV is the Galaxy collection that owns hv_vm_state.
	CollectionHyperV = "microsoft.hyperv"
)

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ plugin.Actor                = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
	_ newapi.ManagementPlugin     = (*Plugin)(nil)
	_ newapi.ContextMenuProvider  = (*Plugin)(nil)
	_ newapi.TaskCompileProvider  = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements Hyper-V VM inspection and lifecycle for Windows hosts.
type Plugin struct{}

// New returns a new Hyper-V plugin.
func New() *Plugin {
	return &Plugin{}
}

// Meta returns metadata for the Hyper-V plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindVM,
		Name:        "hyperv",
		Label:       "Hyper-V Virtual Machines",
		Icon:        "desktop_windows",
		Description: "Microsoft Hyper-V virtual machine inventory, power state, and lifecycle controls over WinRM",
		Order:       20,
	}
}

// Compatible reports whether the host is a Windows machine that may run Hyper-V.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return strings.EqualFold(strings.TrimSpace(h.OSFamily), "windows")
}

// Requirements returns the Galaxy collections Hyper-V automation needs.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		ControllerCollections: []string{
			"ansible.windows",
			CollectionHyperV,
		},
	}
}

// CollectionSchedule returns the standard VM polling cadence and cache TTL.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "vms",
		Description: p.Meta().Description,
	}
}

// probeScript checks that the Hyper-V PowerShell module is usable and counts VMs.
const probeScript = `$ErrorActionPreference = 'Stop'
if (-not (Get-Command Get-VM -ErrorAction SilentlyContinue)) { throw 'Hyper-V PowerShell module is not available' }
(Get-VM | Measure-Object).Count`

// Probe detects the Hyper-V management tools on the host.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	out, err := winshell.Run(ctx, r, h, probeScript)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: err.Error()}, nil
	}
	count := strings.TrimSpace(out)
	return plugin.Detection{
		Detected: true,
		Status:   count + " VM(s)",
		Details:  "Hyper-V PowerShell module active",
	}, nil
}

// readScript projects the Hyper-V VM state as one JSON document. The outer
// object keeps the VMMS service state next to the VM list so an empty host and
// a host with a stopped Hyper-V service are distinguishable.
const readScript = `$ErrorActionPreference = 'Stop'
$vmms = Get-Service -Name vmms -ErrorAction SilentlyContinue
if ($vmms) { $vmmsStatus = [string]$vmms.Status } else { $vmmsStatus = 'Missing' }
$vms = @(Get-VM | ForEach-Object {
  [pscustomobject]@{
    name = $_.Name
    id = $_.Id.ToString()
    state = [string]$_.State
    generation = [int]$_.Generation
    version = [string]$_.Version
    vcpus = [int]$_.ProcessorCount
    memoryAssignedBytes = [int64]$_.MemoryAssigned
    uptimeSeconds = [int64]$_.Uptime.TotalSeconds
  }
})
[pscustomobject]@{ vmmsStatus = $vmmsStatus; vms = $vms } | ConvertTo-Json -Depth 4 -Compress`

// hypervRecord is one VM as emitted by readScript.
type hypervRecord struct {
	Name                string `json:"name"`
	ID                  string `json:"id"`
	State               string `json:"state"`
	Generation          int    `json:"generation"`
	Version             string `json:"version"`
	VCPUs               int    `json:"vcpus"`
	MemoryAssignedBytes int64  `json:"memoryAssignedBytes"`
	UptimeSeconds       int64  `json:"uptimeSeconds"`
}

// readEnvelope is the outer JSON document emitted by readScript.
type readEnvelope struct {
	VmmsStatus string         `json:"vmmsStatus"`
	VMs        []hypervRecord `json:"vms"`
}

// vmItem mirrors the coordinator's VM projection so the existing VM view and
// the /api/nodes/:id/vms response can consume it unchanged.
type vmItem struct {
	ID      int    `json:"vmid"`
	Name    string `json:"name"`
	Subtext string `json:"subtext"`
	Status  string `json:"status"`
	VCPUs   int    `json:"vcpus"`
	RamGiB  int    `json:"ramGiB"`
	Type    string `json:"type"`
}

// hypervStatus maps a Hyper-V VM state onto the view's RUNNING/STOPPED badge.
func hypervStatus(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running":
		return "RUNNING"
	case "off", "stopped":
		return "STOPPED"
	case "paused":
		return "PAUSED"
	case "saved":
		return "SAVED"
	default:
		return strings.ToUpper(strings.TrimSpace(state))
	}
}

// memoryGiB converts assigned bytes to whole GiB, rounding up so a small but
// non-zero allocation is not shown as 0.
func memoryGiB(bytes int64) int {
	if bytes <= 0 {
		return 0
	}
	const gib = int64(1) << 30
	return int((bytes + gib - 1) / gib)
}

// Read lists Hyper-V VMs and their state. The payload carries the same `vms`
// projection as the coordinator's VM endpoint.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}
	out, err := winshell.Run(ctx, r, h, readScript)
	if err != nil {
		return nil, fmt.Errorf("hyper-v query failed: %w", err)
	}

	var envelope readEnvelope
	if err := decodeEnvelope(out, &envelope); err != nil {
		return nil, fmt.Errorf("hyper-v query returned unparseable output: %w", err)
	}

	vms := make([]vmItem, 0, len(envelope.VMs))
	for i, rec := range envelope.VMs {
		vms = append(vms, vmItem{
			ID:      i + 1,
			Name:    rec.Name,
			Subtext: fmt.Sprintf("Hyper-V Gen %d (%s)", rec.Generation, rec.State),
			Status:  hypervStatus(rec.State),
			VCPUs:   rec.VCPUs,
			RamGiB:  memoryGiB(rec.MemoryAssignedBytes),
			Type:    "windows",
		})
	}

	serviceStatus := "inactive"
	if strings.EqualFold(envelope.VmmsStatus, "Running") {
		serviceStatus = "active"
	}

	return map[string]any{
		"hasHyperv":     envelope.VmmsStatus != "Missing",
		"serviceStatus": serviceStatus,
		"vmmsStatus":    envelope.VmmsStatus,
		"hypervisor":    "Hyper-V (VMMS " + envelope.VmmsStatus + ")",
		"vms":           vms,
	}, nil
}

// actionState is the hv_vm_state projection of one supported action.
type actionState struct {
	state string
	force bool
}

// actionStates maps the VM view vocabulary onto hv_vm_state parameters.
var actionStates = map[string]actionState{
	"start":    {state: "running"},
	"stop":     {state: "stopped"},
	"shutdown": {state: "stopped"},
	"destroy":  {state: "stopped", force: true},
	"poweroff": {state: "stopped", force: true},
	"restart":  {state: "restarted"},
	"reboot":   {state: "restarted"},
	"reset":    {state: "restarted", force: true},
	"suspend":  {state: "paused"},
	"pause":    {state: "paused"},
	"resume":   {state: "running"},
	"save":     {state: "saved"},
}

// ManagementActions returns the structured v2 actions for Hyper-V lifecycle.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	nameOpt := []plugin.OptionSchema{
		{Name: "name", Type: "string", Required: true, Description: "Hyper-V virtual machine name"},
	}
	forceOpt := []plugin.OptionSchema{
		{Name: "name", Type: "string", Required: true, Description: "Hyper-V virtual machine name"},
		{Name: "force", Type: "bool", Required: false, Default: false, Description: "Force the state change even if the guest does not respond"},
	}
	return []newapi.ManagementActionSpec{
		{
			ActionSpec:       plugin.ActionSpec{Name: "start", Label: "Start Virtual Machine", Description: "Powers on a Hyper-V VM", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "shutdown", Label: "Shutdown Virtual Machine", Description: "Requests a graceful guest shutdown", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "destroy", Label: "Force Stop Virtual Machine", Description: "Turns the VM off immediately (equivalent to pulling power)", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Force stop this virtual machine immediately? Unsaved guest data may be lost.",
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "reboot", Label: "Reboot Virtual Machine", Description: "Restarts a Hyper-V VM", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "reset", Label: "Reset Virtual Machine", Description: "Force resets a Hyper-V VM", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			Dangerous:        true,
			ConfirmPrompt:    "Force reset this virtual machine? Unsaved guest state will be lost.",
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "suspend", Label: "Suspend Virtual Machine", Description: "Pauses a running VM", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "resume", Label: "Resume Virtual Machine", Description: "Resumes a paused VM", Options: nameOpt},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
		{
			ActionSpec:       plugin.ActionSpec{Name: "save", Label: "Save Virtual Machine", Description: "Saves the VM state to disk", Options: forceOpt},
			Category:         newapi.ActionCategoryMaintenance,
			InvalidatesKinds: []plugin.Kind{plugin.KindVM},
		},
	}
}

// Actions enumerates mutation actions supported by the Hyper-V plugin.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// ValidateAction validates options for a Hyper-V action against its schema.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	normalized := make(map[string]any, len(opts)+1)
	for k, v := range opts {
		normalized[k] = v
	}
	if name, _ := normalized["name"].(string); strings.TrimSpace(name) == "" {
		if vmid, ok := normalized["vmid"].(string); ok && strings.TrimSpace(vmid) != "" {
			normalized["name"] = strings.TrimSpace(vmid)
		}
	}

	norm := strings.ToLower(strings.TrimSpace(action))
	for _, spec := range p.ManagementActions() {
		if strings.EqualFold(spec.Name, norm) {
			return newapi.ValidateManagementOptions(spec, normalized)
		}
	}
	// Aliases share the schema of their canonical action.
	if _, ok := actionStates[norm]; ok {
		return newapi.ValidateManagementOptions(newapi.ManagementActionSpec{
			ActionSpec: plugin.ActionSpec{Name: norm, Options: []plugin.OptionSchema{
				{Name: "name", Type: "string", Required: true},
			}},
		}, normalized)
	}
	return fmt.Errorf("unsupported Hyper-V action: %s", action)
}

// ContextMenuEntries provides VM-level context menu entries for Windows hosts.
func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	return newapi.NewContextMenuBuilder(PluginID).
		WithTarget(newapi.TargetVM).
		WithGroup(string(plugin.KindVM)).
		AddAction("hyperv-start", "Start Virtual Machine", "play_arrow", "start", 10).
		AddAction("hyperv-shutdown", "Shutdown Virtual Machine", "power_settings_new", "shutdown", 20).
		AddAction("hyperv-reboot", "Reboot Virtual Machine", "restart_alt", "reboot", 30).
		AddAction("hyperv-suspend", "Suspend Virtual Machine", "pause_circle", "suspend", 40).
		AddAction("hyperv-resume", "Resume Virtual Machine", "play_circle", "resume", 50).
		AddDangerAction("hyperv-destroy", "Force Stop Virtual Machine", "power_off", "destroy",
			"Force stop this virtual machine immediately? Unsaved guest data may be lost.", 90).
		Build()
}

// CompileTask adapts a typed v2 TaskRequest to the declarative TaskSpec compiler.
func (p *Plugin) CompileTask(ctx context.Context, h plugin.HostFacts, req newapi.TaskRequest) (plugin.TaskSpec, error) {
	action := strings.TrimSpace(req.Action)
	if action == "" && req.Params != nil {
		if a, ok := req.Params["action"].(string); ok {
			action = strings.TrimSpace(a)
		}
	}
	if action == "" {
		return plugin.TaskSpec{}, fmt.Errorf("action is required for plugin %s", PluginID)
	}
	return p.Compile(h, action, req.Params)
}

// Compile compiles a Hyper-V action into a microsoft.hyperv.hv_vm_state task.
// hv_vm_state is the native, certified Hyper-V module for power state, so no
// shell/command fallback is needed.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if opts == nil {
		opts = map[string]any{}
	}
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}

	norm := strings.ToLower(strings.TrimSpace(action))
	projection, ok := actionStates[norm]
	if !ok {
		return plugin.TaskSpec{}, fmt.Errorf("unsupported Hyper-V action: %s", action)
	}

	name, _ := opts["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		name, _ = opts["vmid"].(string)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return plugin.TaskSpec{}, fmt.Errorf("virtual machine name is required")
	}

	params := map[string]any{
		"name":  name,
		"state": projection.state,
	}
	force := projection.force
	if v, ok := opts["force"].(bool); ok {
		force = force || v
	}
	if force {
		params["force"] = true
	}

	return plugin.TaskSpec{
		Name: fmt.Sprintf("%s Hyper-V virtual machine %s", strings.Title(norm), name),
		Steps: []plugin.TaskStep{
			{
				Name:   fmt.Sprintf("%s VM %s", strings.Title(norm), name),
				Module: CollectionHyperV + ".hv_vm_state",
				Params: params,
			},
		},
	}, nil
}

// decodeEnvelope parses the readScript document, tolerating a BOM and
// surrounding whitespace.
func decodeEnvelope(raw string, target *readEnvelope) error {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if trimmed == "" {
		return fmt.Errorf("empty output")
	}
	return json.Unmarshal([]byte(trimmed), target)
}
