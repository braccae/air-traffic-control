// Package kubernetesapi exposes the read-only cross-host Kubernetes/K3s
// overview over HTTP.
//
// It aggregates only state the daemon already has: the hosts table and the
// cached `kubernetes` section written by the read-only system/kubernetes
// plugin. It never probes a host, runs kubectl, opens SSH or mutates a cluster;
// every store read is bounded by the request context and the output is fully
// sorted so repeated requests over the same cache return identical JSON.
package kubernetesapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

const (
	// Section is the host_section_cache section written by system/kubernetes.
	Section = "kubernetes"

	// requestTimeout bounds one aggregation request. The hostcache reads are
	// synchronous SQLite calls that take no context, so the context is checked
	// before and after every store call instead.
	requestTimeout = 10 * time.Second
)

// Options configures the Kubernetes overview API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only cross-host Kubernetes overview.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the Kubernetes overview API. A nil store is a configuration
// error so the daemon fails loudly at startup instead of serving an empty view.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("kubernetesapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the Kubernetes overview route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/kubernetes", a.handleOverview)
}

// Node is one cluster node from the cached plugin payload.
type Node struct {
	Name             string   `json:"name"`
	Ready            bool     `json:"ready"`
	Roles            []string `json:"roles,omitempty"`
	KubeletVersion   string   `json:"kubeletVersion,omitempty"`
	OSImage          string   `json:"osImage,omitempty"`
	ContainerRuntime string   `json:"containerRuntime,omitempty"`
	InternalIP       string   `json:"internalIP,omitempty"`
	Conditions       []string `json:"conditions,omitempty"`
}

// Workload is one Deployment, StatefulSet or DaemonSet replica summary.
type Workload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Desired   int    `json:"desired"`
	Ready     int    `json:"ready"`
	Available int    `json:"available"`
}

// UpgradePlan is one system-upgrade-controller Plan from the cached payload:
// the target version and concurrency the upgrade controller is configured with
// and whether its rollout is complete or progressing.
type UpgradePlan struct {
	Name               string `json:"name"`
	Namespace          string `json:"namespace"`
	Concurrency        int    `json:"concurrency"`
	Version            string `json:"version,omitempty"`
	LatestVersion      string `json:"latestVersion,omitempty"`
	LatestHash         string `json:"latestHash,omitempty"`
	Complete           bool   `json:"complete"`
	Progressing        bool   `json:"progressing"`
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
}

// Host is one inventory host that has a cached Kubernetes section.
type Host struct {
	HostID        string        `json:"hostId"`
	Hostname      string        `json:"hostname"`
	Datacenter    string        `json:"datacenter,omitempty"`
	ServerVersion string        `json:"serverVersion,omitempty"`
	Context       string        `json:"context,omitempty"`
	Nodes         []Node        `json:"nodes"`
	Workloads     []Workload    `json:"workloads"`
	UpgradePlans  []UpgradePlan `json:"upgradePlans"`
	Upgrade       UpgradeState  `json:"upgrade"`
	Warnings      []string      `json:"warnings,omitempty"`
}

// Totals aggregates the whole inventory.
//
//   - Hosts counts the hosts listed in the response (those with a cached
//     section, even when it is malformed) and HostsWithCluster the subset that
//     yielded usable cluster data.
//   - Nodes/NodesReady count node entries, NodesOutdated the nodes whose
//     kubelet version is behind or unparseable against their host's target
//     version (a node ahead is a skew note, not outdated).
//   - Workloads counts workload entries, WorkloadsReady those whose ready
//     replicas cover the desired ones and WorkloadsUnavailable the summed
//     missing available replicas.
//   - UpgradePlans counts the cached system-upgrade-controller Plan entries.
type Totals struct {
	Hosts                int `json:"hosts"`
	HostsWithCluster     int `json:"hostsWithCluster"`
	Nodes                int `json:"nodes"`
	NodesReady           int `json:"nodesReady"`
	NodesOutdated        int `json:"nodesOutdated"`
	Workloads            int `json:"workloads"`
	WorkloadsReady       int `json:"workloadsReady"`
	WorkloadsUnavailable int `json:"workloadsUnavailable"`
	UpgradePlans         int `json:"upgradePlans"`
}

// Result is the payload of GET /api/kubernetes.
type Result struct {
	Hosts    []Host   `json:"hosts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
}

// Snapshot builds the overview from the current cache contents. It is the same
// code path the HTTP handler serves, exported so tests and future consumers can
// reuse it without going through the wire.
//
// A host without a cached section is skipped silently. A malformed or partial
// section becomes a per-host warning and never fails the whole response.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	result := Result{Hosts: []Host{}, Warnings: []string{}}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		entry, ok, err := a.store.GetHostSection(h.ID, Section)
		if err != nil {
			return Result{}, fmt.Errorf("read kubernetes section for %s: %w", h.ID, err)
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if !ok || len(entry.DataJSON) == 0 {
			continue
		}

		host := Host{
			HostID:       h.ID,
			Hostname:     hostnameOf(h),
			Datacenter:   datacenterOf(h.NodeJSON),
			Nodes:        []Node{},
			Workloads:    []Workload{},
			UpgradePlans: []UpgradePlan{},
		}
		state, warnings := decodeSection(entry.DataJSON)
		host.ServerVersion = state.ServerVersion
		host.Context = state.Context
		host.Nodes = state.Nodes
		host.Workloads = state.Workloads
		host.UpgradePlans = state.UpgradePlans
		host.Upgrade = buildUpgradeState(host.ServerVersion, host.Nodes, host.UpgradePlans)
		host.Warnings = warnings
		result.Hosts = append(result.Hosts, host)
	}

	sort.Slice(result.Hosts, func(i, j int) bool { return hostLess(result.Hosts[i], result.Hosts[j]) })
	result.Totals = totalsFor(result.Hosts)
	return result, nil
}

func (a *API) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	result, err := a.Snapshot(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		Result
	}{Success: true, Result: result})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// hostnameOf prefers the operator-visible name and falls back to the short
// name and finally the id so a host is never rendered nameless.
func hostnameOf(h hostcache.NodeRecord) string {
	if name := strings.TrimSpace(h.Name); name != "" {
		return name
	}
	if name := strings.TrimSpace(h.ShortName); name != "" {
		return name
	}
	return h.ID
}

// datacenterOf reads the datacenter from the host's node_json blob. A
// malformed blob must not take the whole overview down, so it yields "".
func datacenterOf(nodeJSON json.RawMessage) string {
	if len(nodeJSON) == 0 {
		return ""
	}
	var meta struct {
		Datacenter string `json:"datacenter"`
	}
	if err := json.Unmarshal(nodeJSON, &meta); err != nil {
		return ""
	}
	return strings.TrimSpace(meta.Datacenter)
}

func hostLess(a, b Host) bool {
	an, bn := strings.ToLower(a.Hostname), strings.ToLower(b.Hostname)
	if an != bn {
		return an < bn
	}
	if a.Hostname != b.Hostname {
		return a.Hostname < b.Hostname
	}
	return a.HostID < b.HostID
}

func totalsFor(hosts []Host) Totals {
	var t Totals
	t.Hosts = len(hosts)
	for _, h := range hosts {
		if hostHasCluster(h) {
			t.HostsWithCluster++
		}
		t.Nodes += len(h.Nodes)
		for _, n := range h.Nodes {
			if n.Ready {
				t.NodesReady++
			}
		}
		t.NodesOutdated += h.Upgrade.NodesBehind + h.Upgrade.NodesUnknown
		t.Workloads += len(h.Workloads)
		for _, w := range h.Workloads {
			if w.Ready >= w.Desired {
				t.WorkloadsReady++
			}
			if w.Desired > w.Available {
				t.WorkloadsUnavailable += w.Desired - w.Available
			}
		}
		t.UpgradePlans += len(h.UpgradePlans)
	}
	return t
}

// hostHasCluster reports whether a host produced usable cluster data rather
// than only warnings.
func hostHasCluster(h Host) bool {
	return h.ServerVersion != "" || h.Context != "" || len(h.Nodes) > 0 || len(h.Workloads) > 0
}

// state is the tolerant local shape of the plugin payload. It is deliberately a
// copy instead of the plugin type so this API keeps decoding older or newer
// payloads instead of inheriting the plugin's struct changes.
type state struct {
	ServerVersion string
	Context       string
	Nodes         []Node
	Workloads     []Workload
	UpgradePlans  []UpgradePlan
}

// cachedNode is the subset of a cached node entry we consume. Unknown fields
// are ignored by encoding/json.
type cachedNode struct {
	Name             string   `json:"name"`
	Ready            bool     `json:"ready"`
	Roles            []string `json:"roles"`
	KubeletVersion   string   `json:"kubeletVersion"`
	OSImage          string   `json:"osImage"`
	ContainerRuntime string   `json:"containerRuntime"`
	InternalIP       string   `json:"internalIP"`
	Conditions       []string `json:"conditions"`
}

// cachedWorkload is the subset of a cached workload entry we consume.
type cachedWorkload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Desired   int    `json:"desired"`
	Ready     int    `json:"ready"`
	Available int    `json:"available"`
}

// cachedPlan is the subset of a cached upgrade plan entry we consume.
type cachedPlan struct {
	Name               string `json:"name"`
	Namespace          string `json:"namespace"`
	Concurrency        int    `json:"concurrency"`
	Version            string `json:"version"`
	LatestVersion      string `json:"latestVersion"`
	LatestHash         string `json:"latestHash"`
	Complete           bool   `json:"complete"`
	Progressing        bool   `json:"progressing"`
	ServiceAccountName string `json:"serviceAccountName"`
}

// decodeSection decodes one cached section defensively. Every top-level field
// is decoded independently so a malformed list does not discard the rest, and
// each failure becomes a warning instead of an error.
func decodeSection(raw json.RawMessage) (state, []string) {
	out := state{Nodes: []Node{}, Workloads: []Workload{}, UpgradePlans: []UpgradePlan{}}
	warnings := []string{}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return out, []string{fmt.Sprintf("malformed kubernetes section: %v", err)}
	}

	if value, ok := fields["serverVersion"]; ok {
		if err := json.Unmarshal(value, &out.ServerVersion); err != nil {
			warnings = append(warnings, fmt.Sprintf("serverVersion: %v", err))
		} else {
			out.ServerVersion = strings.TrimSpace(out.ServerVersion)
		}
	}

	if value, ok := fields["context"]; ok {
		if err := json.Unmarshal(value, &out.Context); err != nil {
			warnings = append(warnings, fmt.Sprintf("context: %v", err))
		} else {
			out.Context = strings.TrimSpace(out.Context)
		}
	}

	if value, ok := fields["nodes"]; ok {
		var nodes []cachedNode
		if err := json.Unmarshal(value, &nodes); err != nil {
			warnings = append(warnings, fmt.Sprintf("nodes: %v", err))
		} else {
			out.Nodes = normalizeNodes(nodes)
		}
	}

	if value, ok := fields["workloads"]; ok {
		var workloads []cachedWorkload
		if err := json.Unmarshal(value, &workloads); err != nil {
			warnings = append(warnings, fmt.Sprintf("workloads: %v", err))
		} else {
			out.Workloads = normalizeWorkloads(workloads)
		}
	}

	if value, ok := fields["upgradePlans"]; ok {
		var plans []cachedPlan
		if err := json.Unmarshal(value, &plans); err != nil {
			warnings = append(warnings, fmt.Sprintf("upgradePlans: %v", err))
		} else {
			out.UpgradePlans = normalizePlans(plans)
		}
	}

	return out, warnings
}

// normalizeNodes trims entries, drops nameless ones, dedupes and sorts the text
// lists and returns the list sorted by name.
func normalizeNodes(in []cachedNode) []Node {
	out := make([]Node, 0, len(in))
	for _, n := range in {
		name := strings.TrimSpace(n.Name)
		if name == "" {
			continue
		}
		out = append(out, Node{
			Name:             name,
			Ready:            n.Ready,
			Roles:            cleanList(n.Roles),
			KubeletVersion:   strings.TrimSpace(n.KubeletVersion),
			OSImage:          strings.TrimSpace(n.OSImage),
			ContainerRuntime: strings.TrimSpace(n.ContainerRuntime),
			InternalIP:       strings.TrimSpace(n.InternalIP),
			Conditions:       cleanList(n.Conditions),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// normalizeWorkloads trims entries, drops nameless ones, clamps negative
// replica counts and sorts by (kind, namespace, name).
func normalizeWorkloads(in []cachedWorkload) []Workload {
	out := make([]Workload, 0, len(in))
	for _, w := range in {
		name := strings.TrimSpace(w.Name)
		if name == "" {
			continue
		}
		out = append(out, Workload{
			Kind:      strings.TrimSpace(w.Kind),
			Namespace: strings.TrimSpace(w.Namespace),
			Name:      name,
			Desired:   nonNegative(w.Desired),
			Ready:     nonNegative(w.Ready),
			Available: nonNegative(w.Available),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	return out
}

// normalizePlans trims entries, drops nameless ones, defaults the concurrency
// to 1 and sorts by (namespace, name).
func normalizePlans(in []cachedPlan) []UpgradePlan {
	out := make([]UpgradePlan, 0, len(in))
	for _, p := range in {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		concurrency := p.Concurrency
		if concurrency < 1 {
			concurrency = 1
		}
		out = append(out, UpgradePlan{
			Name:               name,
			Namespace:          strings.TrimSpace(p.Namespace),
			Concurrency:        concurrency,
			Version:            strings.TrimSpace(p.Version),
			LatestVersion:      strings.TrimSpace(p.LatestVersion),
			LatestHash:         strings.TrimSpace(p.LatestHash),
			Complete:           p.Complete,
			Progressing:        p.Progressing,
			ServiceAccountName: strings.TrimSpace(p.ServiceAccountName),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// cleanList trims, drops empties, dedupes and sorts a text list.
func cleanList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, value := range in {
		v := strings.TrimSpace(value)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func nonNegative(v int) int {
	if v < 0 {
		return 0
	}
	return v
}
