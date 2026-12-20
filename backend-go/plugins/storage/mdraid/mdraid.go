// Package mdraid reports Linux md software RAID health from /proc/mdstat.
package mdraid

import (
	"context"
	"fmt"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "storage/mdraid"

func init() {
	_ = plugin.Register(New())
}

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Member is one block device belonging to an md array.
type Member struct {
	Device      string `json:"device"`
	Slot        int    `json:"slot"`
	Failed      bool   `json:"failed,omitempty"`
	Spare       bool   `json:"spare,omitempty"`
	Replacement bool   `json:"replacement,omitempty"`
}

// Rebuild is the progress line of an array that is resyncing, recovering,
// reshaping, checking or repairing.
type Rebuild struct {
	Action        string  `json:"action"`
	Percent       float64 `json:"percent,omitempty"`
	FinishMinutes float64 `json:"finishMinutes,omitempty"`
	Speed         string  `json:"speed,omitempty"` // raw mdstat value, e.g. "36448K/sec"
}

// Array is one md device block from /proc/mdstat.
type Array struct {
	Name           string   `json:"name"`
	Level          string   `json:"level,omitempty"`
	State          []string `json:"state"`
	RaidDevices    int      `json:"raidDevices"`
	WorkingDevices int      `json:"workingDevices"`
	FailedDevices  int      `json:"failedDevices"`
	SpareDevices   int      `json:"spareDevices"`
	Degraded       bool     `json:"degraded"`
	SizeBlocks     int64    `json:"sizeBlocks"` // 1 KiB kernel blocks
	Rebuild        *Rebuild `json:"rebuild,omitempty"`
	Devices        []Member `json:"devices"`
}

// Summary aggregates the array list.
type Summary struct {
	Arrays        int `json:"arrays"`
	Degraded      int `json:"degraded"`
	Rebuilding    int `json:"rebuilding"`
	FailedDevices int `json:"failedDevices"`
}

// State is the structured payload returned by Read.
type State struct {
	Source   string   `json:"source"`
	Arrays   []Array  `json:"arrays"`
	Summary  Summary  `json:"summary"`
	Warnings []string `json:"warnings,omitempty"`
}

// Plugin implements the read-only mdraid capability.
type Plugin struct{}

// New returns a new mdraid plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for Linux md software RAID health.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindStorage,
		Name:        "mdraid",
		Label:       "Software RAID (mdraid)",
		Icon:        "storage",
		Order:       40,
		Description: "Linux md software RAID array health from /proc/mdstat",
	}
}

// Compatible reports whether the host can expose /proc/mdstat.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: /proc/mdstat is provided by the kernel, so
// no host package is needed and mdadm is deliberately never invoked.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule returns the standard storage-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindStorage)
}

// CollectionSchema documents the v2 payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "arrays",
		Description: "Linux md RAID arrays from /proc/mdstat with member slots, redundancy and rebuild progress",
	}
}

// Probe checks that /proc/mdstat is readable. It never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, "test -r /proc/mdstat"); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("/proc/mdstat is not readable: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "/proc/mdstat"}, nil
}

// Read collects md array state from /proc/mdstat. A command failure is a
// warning with an empty array list; only context cancellation or deadline
// expiry is an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{Source: "mdstat", Arrays: []Array{}}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	out, err := r.RunCommand(ctx, "cat /proc/mdstat")
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		state.Warnings = append(state.Warnings, fmt.Sprintf("cat /proc/mdstat failed: %v", err))
		return state, nil
	}

	state.Arrays, state.Warnings = parseMdstat(out)
	state.Summary = summarize(state.Arrays)
	return state, nil
}
