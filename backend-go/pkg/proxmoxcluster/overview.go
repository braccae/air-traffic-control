// Package proxmoxcluster turns already-decoded Proxmox VE cluster API
// payloads into a deterministic, read-only cluster overview.
//
// It is a pure package: no I/O, no HTTP, no secrets and no mutation. Callers
// (the vm/proxmox plugin) fetch the payloads through the PVE REST client and
// hand them to Build. Malformed or partial entries never panic; they become
// entries in Overview.Warnings instead.
package proxmoxcluster

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Node health levels reported in NodeHealth.Level.
const (
	LevelOK      = "ok"
	LevelWarning = "warning"
	LevelError   = "error"
	LevelOffline = "offline"
)

// MigrationTaskTypes is the single allowlist of PVE task types that represent
// a guest migration. Only tasks whose type is in this list become Migration
// rows. qmigrate moves QEMU/KVM guests, vzmigrate moves LXC containers.
var MigrationTaskTypes = []string{"qmigrate", "vzmigrate"}

// IsMigrationTaskType reports whether a PVE task type is a guest migration.
// It is the only place the allowlist is consulted.
func IsMigrationTaskType(taskType string) bool {
	want := strings.ToLower(strings.TrimSpace(taskType))
	for _, allowed := range MigrationTaskTypes {
		if want == allowed {
			return true
		}
	}
	return false
}

// ClusterStatusEntry is one row of /cluster/status. Rows describe either the
// cluster itself (Type "cluster", carrying the quorum flag) or a member
// (Type "node", carrying the online flag).
type ClusterStatusEntry struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Online  int    `json:"online"`
	Local   int    `json:"local"`
	Quorate *int   `json:"quorate,omitempty"`
}

// NodeInfo is one cluster member as already decoded from PVE. Name and Online
// normally come from the /cluster/status node rows; the remaining fields come
// from /nodes/{node}/status. Every field except Name is optional.
type NodeInfo struct {
	Name       string    `json:"name"`
	Online     bool      `json:"online"`
	HAState    string    `json:"haState,omitempty"`
	CPUUsage   float64   `json:"cpuUsage,omitempty"` // 0..1 fraction as reported by PVE
	CPUCores   int       `json:"cpuCores,omitempty"`
	MemUsed    int64     `json:"memUsed,omitempty"`
	MemTotal   int64     `json:"memTotal,omitempty"`
	LoadAvg    []float64 `json:"loadAvg,omitempty"`
	Uptime     int64     `json:"uptime,omitempty"`
	PVEVersion string    `json:"pveVersion,omitempty"`
}

// HAResourceInfo is one row of /cluster/ha/resources (the HA configuration).
type HAResourceInfo struct {
	SID     string `json:"sid"`
	Type    string `json:"type"`
	State   string `json:"state"`
	Group   string `json:"group"`
	Node    string `json:"node"`
	Status  string `json:"status"`
	Comment string `json:"comment"`
}

// HAStatusInfo is one row of /cluster/ha/status/current (the HA runtime
// status). Rows with Type "service" describe an HA resource; rows with Type
// "node" describe a cluster member.
type HAStatusInfo struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	SID      string `json:"sid"`
	Node     string `json:"node"`
	State    string `json:"state"`
	Status   string `json:"status"`
	CRMState string `json:"crm_state"`
}

// TaskInfo is one row of /cluster/tasks. TargetNode and VMName are optional
// enrichments: PVE does not always report a migration target, and the caller
// may fill VMName from /cluster/resources.
type TaskInfo struct {
	UPID       string `json:"upid"`
	Node       string `json:"node"`
	Type       string `json:"type"`
	ID         string `json:"id"`
	User       string `json:"user"`
	Status     string `json:"status"`
	StartTime  int64  `json:"starttime"`
	EndTime    int64  `json:"endtime"`
	TargetNode string `json:"target,omitempty"`
	VMName     string `json:"name,omitempty"`
}

// Input groups the already-decoded PVE payloads Build consumes. Any slice may
// be nil.
type Input struct {
	ClusterStatus []ClusterStatusEntry
	Nodes         []NodeInfo
	HAResources   []HAResourceInfo
	HAStatus      []HAStatusInfo
	Tasks         []TaskInfo
}

// NodeHealth is the per-member view rendered by the cluster panel.
type NodeHealth struct {
	Name       string    `json:"name"`
	Online     bool      `json:"online"`
	HAState    string    `json:"haState,omitempty"`
	CPUUsage   float64   `json:"cpuUsage"`
	CPUCores   int       `json:"cpuCores"`
	MemUsed    int64     `json:"memUsed"`
	MemTotal   int64     `json:"memTotal"`
	LoadAvg    []float64 `json:"loadAvg,omitempty"`
	Uptime     int64     `json:"uptime"`
	PVEVersion string    `json:"pveVersion,omitempty"`
	Level      string    `json:"level"`
}

// HAResource is the merged HA configuration + runtime view.
type HAResource struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	State         string `json:"state"`
	ActiveNode    string `json:"activeNode,omitempty"`
	RequestedNode string `json:"requestedNode,omitempty"`
	StatusText    string `json:"statusText,omitempty"`
	Error         bool   `json:"error"`
}

// Migration is one migration task from /cluster/tasks.
type Migration struct {
	TaskID     string `json:"taskId"`
	Type       string `json:"type"`
	SourceNode string `json:"sourceNode,omitempty"`
	TargetNode string `json:"targetNode,omitempty"`
	VMID       int    `json:"vmid,omitempty"`
	VMName     string `json:"vmName,omitempty"`
	User       string `json:"user,omitempty"`
	StartTime  int64  `json:"startTime,omitempty"`
	EndTime    int64  `json:"endTime,omitempty"`
	Running    bool   `json:"running"`
	Failed     bool   `json:"failed"`
	OK         bool   `json:"ok"`
	Status     string `json:"status,omitempty"`
}

// Overview is the read-only cluster picture.
type Overview struct {
	Quorate     bool         `json:"quorate"`
	QuorumKnown bool         `json:"quorumKnown"`
	Nodes       []NodeHealth `json:"nodes"`
	HAResources []HAResource `json:"haResources"`
	Migrations  []Migration  `json:"migrations"`
	Warnings    []string     `json:"warnings"`
}

// Build assembles an Overview from already-decoded PVE payloads.
//
// Rules:
//   - output slices are always non-nil, deterministically sorted and never
//     depend on Go map iteration order;
//   - quorum comes from the "cluster" row of /cluster/status;
//   - node online state comes from the "node" rows of /cluster/status;
//   - HA state comes from /cluster/ha/status/current merged with
//     /cluster/ha/resources;
//   - migrations are the tasks whose type is in MigrationTaskTypes, newest
//     first with the task UPID as a stable tiebreak.
func Build(in Input) Overview {
	out := Overview{
		Nodes:       []NodeHealth{},
		HAResources: []HAResource{},
		Migrations:  []Migration{},
		Warnings:    []string{},
	}
	warn := func(format string, args ...any) {
		out.Warnings = append(out.Warnings, fmt.Sprintf(format, args...))
	}

	// --- Quorum and member online state from /cluster/status ---
	status := sortedClusterStatus(in.ClusterStatus)
	online := map[string]bool{}
	seenMember := map[string]bool{}
	sawClusterRow := false
	sawQuorumField := false
	for _, e := range status {
		switch strings.ToLower(strings.TrimSpace(e.Type)) {
		case "cluster":
			if sawClusterRow {
				warn("duplicate cluster entry in /cluster/status; ignoring extras")
				continue
			}
			sawClusterRow = true
			if e.Quorate != nil {
				sawQuorumField = true
				out.QuorumKnown = true
				out.Quorate = *e.Quorate != 0
			}
		case "node":
			name := strings.TrimSpace(e.Name)
			if name == "" {
				warn("cluster status node entry has no name; skipped")
				continue
			}
			if seenMember[name] {
				warn("duplicate cluster member %q in /cluster/status; keeping the first entry", name)
				continue
			}
			seenMember[name] = true
			online[name] = e.Online != 0
		}
	}
	if !sawClusterRow {
		warn("quorum state unavailable: /cluster/status has no cluster entry")
	} else if !sawQuorumField {
		warn("quorum state unavailable: cluster entry has no quorate field")
	}

	// --- HA runtime state per node ---
	haNodeState := map[string]string{}
	for _, s := range sortedHAStatus(in.HAStatus) {
		if !strings.EqualFold(strings.TrimSpace(s.Type), "node") {
			continue
		}
		name := firstNonEmpty(s.Node, s.ID, s.SID)
		if name == "" {
			warn("HA status node entry has no node name; skipped")
			continue
		}
		state := firstNonEmpty(s.State, s.CRMState, s.Status)
		if state == "" {
			continue
		}
		haNodeState[name] = state
	}

	// --- Node health ---
	nodeMetrics := map[string]NodeInfo{}
	nodeNames := make([]string, 0, len(in.Nodes)+len(online))
	for _, n := range in.Nodes {
		name := strings.TrimSpace(n.Name)
		if name == "" {
			warn("node info entry has no name; skipped")
			continue
		}
		if _, dup := nodeMetrics[name]; dup {
			warn("duplicate node info for %q; keeping the first entry", name)
			continue
		}
		nodeMetrics[name] = n
		nodeNames = append(nodeNames, name)
	}
	for name := range online {
		if _, ok := nodeMetrics[name]; !ok {
			nodeNames = append(nodeNames, name)
		}
	}
	sort.Strings(nodeNames)
	for _, name := range nodeNames {
		n := nodeMetrics[name]
		if isOnline, ok := online[name]; ok {
			// /cluster/status is authoritative for reachability.
			n.Online = isOnline
		}
		h := NodeHealth{
			Name:       name,
			Online:     n.Online,
			HAState:    firstNonEmpty(haNodeState[name], n.HAState),
			CPUUsage:   clampFraction(n.CPUUsage),
			CPUCores:   n.CPUCores,
			MemUsed:    maxInt64(n.MemUsed, 0),
			MemTotal:   maxInt64(n.MemTotal, 0),
			LoadAvg:    n.LoadAvg,
			Uptime:     maxInt64(n.Uptime, 0),
			PVEVersion: strings.TrimSpace(n.PVEVersion),
		}
		h.Level = nodeLevel(h)
		out.Nodes = append(out.Nodes, h)
	}

	// --- HA resources: configuration merged with runtime status ---
	byID := map[string]*HAResource{}
	resourceIDs := make([]string, 0, len(in.HAResources))
	for _, r := range sortedHAResources(in.HAResources) {
		sid := strings.TrimSpace(r.SID)
		if sid == "" {
			warn("HA resource entry has no sid; skipped")
			continue
		}
		if _, dup := byID[sid]; dup {
			warn("duplicate HA resource %q; keeping the first entry", sid)
			continue
		}
		resType := strings.TrimSpace(r.Type)
		if resType == "" {
			resType = typeFromSID(sid)
		}
		h := &HAResource{
			ID:            sid,
			Type:          resType,
			State:         strings.TrimSpace(r.State),
			RequestedNode: strings.TrimSpace(r.Node),
			StatusText:    strings.TrimSpace(r.Status),
		}
		h.Error = isHAErrorState(h.State, h.StatusText)
		byID[sid] = h
		resourceIDs = append(resourceIDs, sid)
	}
	for _, s := range sortedHAStatus(in.HAStatus) {
		if !strings.EqualFold(strings.TrimSpace(s.Type), "service") {
			continue
		}
		sid := firstNonEmpty(s.SID, s.ID)
		if sid == "" {
			warn("HA service status entry has no resource id; skipped")
			continue
		}
		h, ok := byID[sid]
		if !ok {
			h = &HAResource{ID: sid, Type: typeFromSID(sid)}
			byID[sid] = h
			resourceIDs = append(resourceIDs, sid)
			warn("HA status references resource %q that is missing from /cluster/ha/resources", sid)
		}
		if node := strings.TrimSpace(s.Node); node != "" {
			h.ActiveNode = node
		}
		if state := firstNonEmpty(s.State, s.CRMState); state != "" {
			h.State = state
		}
		if text := strings.TrimSpace(s.Status); text != "" {
			h.StatusText = text
		}
		h.Error = h.Error || isHAErrorState(h.State, h.StatusText)
	}
	sort.Strings(resourceIDs)
	for _, id := range resourceIDs {
		out.HAResources = append(out.HAResources, *byID[id])
	}

	// --- Migrations from the task list ---
	for _, t := range in.Tasks {
		if !IsMigrationTaskType(t.Type) {
			continue
		}
		upid := strings.TrimSpace(t.UPID)
		if upid == "" {
			warn("migration task of type %q has no UPID; skipped", strings.TrimSpace(t.Type))
			continue
		}
		m := Migration{
			TaskID:     upid,
			Type:       strings.ToLower(strings.TrimSpace(t.Type)),
			SourceNode: strings.TrimSpace(t.Node),
			TargetNode: strings.TrimSpace(t.TargetNode),
			VMID:       ParseVMID(t.ID),
			VMName:     strings.TrimSpace(t.VMName),
			User:       strings.TrimSpace(t.User),
			StartTime:  t.StartTime,
			EndTime:    t.EndTime,
			Status:     strings.TrimSpace(t.Status),
		}
		if m.VMID == 0 {
			warn("migration task %q has no parseable VMID (id %q)", upid, strings.TrimSpace(t.ID))
		}
		switch {
		case t.EndTime > 0 || isTerminalTaskStatus(m.Status):
			switch {
			case strings.EqualFold(m.Status, "OK"):
				m.OK = true
			default:
				m.Failed = true
				if m.Status == "" {
					warn("migration task %q finished without a status; treated as failed", upid)
				}
			}
		default:
			m.Running = true
		}
		out.Migrations = append(out.Migrations, m)
	}
	sort.SliceStable(out.Migrations, func(i, j int) bool {
		if out.Migrations[i].StartTime != out.Migrations[j].StartTime {
			return out.Migrations[i].StartTime > out.Migrations[j].StartTime // newest first
		}
		return out.Migrations[i].TaskID < out.Migrations[j].TaskID // stable tiebreak
	})

	out.Warnings = dedupeSorted(out.Warnings)
	return out
}

// ParseVMID extracts the leading integer from a PVE task id ("100" or
// "100:something"). It returns 0 when no leading number exists.
func ParseVMID(id string) int {
	s := strings.TrimSpace(id)
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// nodeLevel classifies a member for the panel:
// offline when PVE says it is not online, error when HA reports a failure
// state, warning when memory/CPU are at or above 90% or load exceeds cores,
// otherwise ok.
func nodeLevel(n NodeHealth) string {
	if !n.Online {
		return LevelOffline
	}
	if isHAErrorState(n.HAState, "") {
		return LevelError
	}
	if n.MemTotal > 0 && float64(n.MemUsed)/float64(n.MemTotal) >= 0.9 {
		return LevelWarning
	}
	if n.CPUUsage >= 0.9 {
		return LevelWarning
	}
	if n.CPUCores > 0 && len(n.LoadAvg) > 0 && n.LoadAvg[0] > float64(n.CPUCores) {
		return LevelWarning
	}
	return LevelOK
}

// isHAErrorState reports whether an HA state or status text describes a
// failure. PVE CRM states are started/stopped/disabled/ignored/queued/migrate/
// recovery/error/fence.
func isHAErrorState(state, status string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "error", "fence", "failed", "failure":
		return true
	}
	text := strings.ToLower(status)
	return strings.Contains(text, "error") || strings.Contains(text, "failed") || strings.Contains(text, "fence")
}

// isTerminalTaskStatus reports whether a task status string is a final result
// even when PVE omitted endtime.
func isTerminalTaskStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s != "" && s != "running"
}

func typeFromSID(sid string) string {
	if i := strings.Index(sid, ":"); i > 0 {
		return sid[:i]
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func clampFraction(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 1:
		return 1
	default:
		return v
	}
}

func maxInt64(v, min int64) int64 {
	if v < min {
		return min
	}
	return v
}

func sortedClusterStatus(in []ClusterStatusEntry) []ClusterStatusEntry {
	out := append([]ClusterStatusEntry(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func sortedHAResources(in []HAResourceInfo) []HAResourceInfo {
	out := append([]HAResourceInfo(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].SID < out[j].SID })
	return out
}

func sortedHAStatus(in []HAStatusInfo) []HAStatusInfo {
	out := append([]HAStatusInfo(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		if a.SID != b.SID {
			return a.SID < b.SID
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Node != b.Node {
			return a.Node < b.Node
		}
		return a.State < b.State
	})
	return out
}

func dedupeSorted(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	sort.Strings(in)
	out := in[:0]
	last := ""
	for i, s := range in {
		if i == 0 || s != last {
			out = append(out, s)
			last = s
		}
	}
	return out
}
