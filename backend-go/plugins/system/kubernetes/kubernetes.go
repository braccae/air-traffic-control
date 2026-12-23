// Package kubernetes is the compile-time `system/kubernetes` plugin: it
// inventories Kubernetes/K3s cluster nodes, workloads and versions through the
// portable kubectl client (K3s ships the same client as `k3s kubectl`).
//
// Reads are READ-ONLY: the plugin only runs `kubectl version`, `kubectl get`
// and `kubectl config current-context`. The only declared actions are `cordon`,
// `uncordon`, `drain` and `scale`: each compiles one declarative
// `ansible.builtin.command` step with a fixed argv (`kubectl`, the literal
// subcommand and validated names and numbers, plus drain's fixed flags) for the
// operator to stage in the mutation queue and confirm. The plugin itself
// executes nothing.
package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

const (
	// PluginID is the canonical identifier of the Kubernetes/K3s inventory plugin.
	PluginID = "system/kubernetes"

	kubectlBinary = "kubectl"

	// maxItems caps each inventory list so a huge cluster cannot blow up the payload.
	maxItems = 500

	// roleLabelPrefix is the well-known prefix for Kubernetes node role labels.
	roleLabelPrefix = "node-role.kubernetes.io/"
)

// fixedCommand is one fixed argv. Commands are package constants and are only
// ever rendered by joining the argv with single spaces; no host or cluster
// input is interpolated into a shell string.
type fixedCommand []string

// String renders the argv for the shell runner.
func (c fixedCommand) String() string { return strings.Join(c, " ") }

var (
	cmdLookPath       = fixedCommand{"command", "-v", kubectlBinary}
	cmdVersion        = fixedCommand{kubectlBinary, "version", "-o", "json"}
	cmdNodes          = fixedCommand{kubectlBinary, "get", "nodes", "-o", "json"}
	cmdWorkloads      = fixedCommand{kubectlBinary, "get", "deployments,statefulsets,daemonsets", "--all-namespaces", "-o", "json"}
	cmdPlans          = fixedCommand{kubectlBinary, "get", "plans", "-A", "-o", "json"}
	cmdCurrentContext = fixedCommand{kubectlBinary, "config", "current-context"}
)

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
	_ newapi.ManagementPlugin     = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements read-only Kubernetes/K3s cluster inventory.
type Plugin struct{}

// New returns a new Kubernetes plugin.
func New() *Plugin { return &Plugin{} }

// Node is one cluster node parsed from `kubectl get nodes -o json`.
type Node struct {
	Name             string   `json:"name"`
	Ready            bool     `json:"ready"`
	Roles            []string `json:"roles,omitempty"` // from node-role.kubernetes.io/* labels, sorted
	KubeletVersion   string   `json:"kubeletVersion,omitempty"`
	OSImage          string   `json:"osImage,omitempty"`
	ContainerRuntime string   `json:"containerRuntime,omitempty"`
	InternalIP       string   `json:"internalIP,omitempty"`
	Conditions       []string `json:"conditions,omitempty"` // abnormal conditions that are True (e.g. MemoryPressure), sorted
}

// Workload is one Deployment, StatefulSet or DaemonSet replica summary.
type Workload struct {
	Kind      string `json:"kind"` // Deployment, StatefulSet, DaemonSet
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Desired   int    `json:"desired"`
	Ready     int    `json:"ready"`
	Available int    `json:"available"`
}

// UpgradePlan is one system-upgrade-controller Plan (plans.upgrade.cattle.io):
// the target version and concurrency the cluster's upgrade controller is
// configured with, plus whether its rollout is complete or progressing.
type UpgradePlan struct {
	Name               string `json:"name"`
	Namespace          string `json:"namespace"`
	Concurrency        int    `json:"concurrency"` // spec.concurrency, at least 1
	Version            string `json:"version,omitempty"`
	LatestVersion      string `json:"latestVersion,omitempty"`
	LatestHash         string `json:"latestHash,omitempty"`
	Complete           bool   `json:"complete"`
	Progressing        bool   `json:"progressing"`
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
}

// State is the JSON-serializable snapshot returned by Read.
type State struct {
	ServerVersion string        `json:"serverVersion,omitempty"`
	Context       string        `json:"context,omitempty"` // kubectl config current-context, empty if unavailable
	Nodes         []Node        `json:"nodes"`
	Workloads     []Workload    `json:"workloads"`
	UpgradePlans  []UpgradePlan `json:"upgradePlans,omitempty"`
	Warnings      []string      `json:"warnings,omitempty"`
}

// Meta returns metadata for the Kubernetes/K3s inventory plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "kubernetes",
		Label:       "Kubernetes",
		Icon:        "hub",
		Description: "Kubernetes/K3s cluster nodes, workloads and versions",
		Order:       40,
	}
}

// Compatible reports whether the host OS can run kubectl. Availability of the
// binary and a reachable cluster is decided by Probe.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows"
}

// Requirements declares no host package or Galaxy collection: kubectl
// installation varies by distribution (and K3s ships it as `k3s kubectl`), so
// it is documented in docs/kubernetes.md instead of guessed per package manager.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{HostPackages: map[string][]string{}}
}

// CollectionSchedule returns the standard system-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindSystem)
}

// CollectionSchema documents the v2 payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "kubernetes",
		Description: "Cluster nodes, workload replica health, server version and current context",
	}
}

// Probe checks for kubectl and then asks the cluster for its version. The
// caller bounds the context; this probe adds no timeout of its own and never
// returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}

	out, err := r.RunCommand(ctx, cmdLookPath.String())
	if err != nil || strings.TrimSpace(out) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "kubectl not found on host",
		}, nil
	}

	if _, err := r.RunCommand(ctx, cmdVersion.String()); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("kubectl present but cluster unreachable: %v", err),
		}, nil
	}

	return plugin.Detection{Detected: true, Status: "ONLINE", Details: strings.TrimSpace(out)}, nil
}

// Read collects one read-only cluster snapshot. Each kubectl section is parsed
// independently; a section that fails is reported in Warnings with its real
// error text and the other sections are kept. If no section yields data, Read
// returns an error instead of an empty "healthy" payload.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	state := State{}
	var firstFailure string
	warn := func(section string, err error) {
		msg := fmt.Sprintf("%s: %v", section, err)
		state.Warnings = append(state.Warnings, msg)
		if firstFailure == "" {
			firstFailure = msg
		}
	}

	out, err := r.RunCommand(ctx, cmdVersion.String())
	if err != nil {
		warn("version", err)
	} else if version, parseErr := parseServerVersion(out); parseErr != nil {
		warn("version", parseErr)
	} else {
		state.ServerVersion = version
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out, err = r.RunCommand(ctx, cmdNodes.String())
	if err != nil {
		warn("nodes", err)
	} else if nodes, parseErr := parseNodes(out); parseErr != nil {
		warn("nodes", parseErr)
	} else {
		if len(nodes) > maxItems {
			state.Warnings = append(state.Warnings, fmt.Sprintf("nodes: truncated to %d of %d", maxItems, len(nodes)))
			nodes = nodes[:maxItems]
		}
		state.Nodes = nodes
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out, err = r.RunCommand(ctx, cmdWorkloads.String())
	if err != nil {
		warn("workloads", err)
	} else if workloads, parseErr := parseWorkloads(out); parseErr != nil {
		warn("workloads", parseErr)
	} else {
		if len(workloads) > maxItems {
			state.Warnings = append(state.Warnings, fmt.Sprintf("workloads: truncated to %d of %d", maxItems, len(workloads)))
			workloads = workloads[:maxItems]
		}
		state.Workloads = workloads
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out, err = r.RunCommand(ctx, cmdPlans.String())
	if err != nil {
		// The Plan CRD is optional: a cluster without system-upgrade-controller
		// fails this command, which is a warning and keeps every other section.
		warn("plans", err)
	} else if plans, parseErr := parsePlans(out); parseErr != nil {
		warn("plans", parseErr)
	} else {
		if len(plans) > maxItems {
			state.Warnings = append(state.Warnings, fmt.Sprintf("plans: truncated to %d of %d", maxItems, len(plans)))
			plans = plans[:maxItems]
		}
		state.UpgradePlans = plans
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	state.Context = currentContext(ctx, r)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Plans are supplementary: a cluster whose version, nodes and workloads all
	// failed is not "healthy" just because the Plan CRD answered.
	if state.ServerVersion == "" && state.Nodes == nil && state.Workloads == nil {
		if firstFailure == "" {
			firstFailure = "kubectl returned no usable output"
		}
		return nil, fmt.Errorf("no Kubernetes data readable: %s", firstFailure)
	}
	return state, nil
}

// currentContext returns the active kubeconfig context, or "" when kubectl
// cannot determine one. It is optional metadata, so a failure is not a warning.
func currentContext(ctx context.Context, r plugin.Runner) string {
	out, err := r.RunCommand(ctx, cmdCurrentContext.String())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// versionOutput is the subset of `kubectl version -o json` we consume.
type versionOutput struct {
	ServerVersion struct {
		GitVersion string `json:"gitVersion"`
		Major      string `json:"major"`
		Minor      string `json:"minor"`
	} `json:"serverVersion"`
}

// parseServerVersion extracts the server version, preferring gitVersion and
// falling back to major.minor.
func parseServerVersion(out string) (string, error) {
	var v versionOutput
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", fmt.Errorf("malformed version JSON: %w", err)
	}
	if git := strings.TrimSpace(v.ServerVersion.GitVersion); git != "" {
		return git, nil
	}
	major := strings.TrimSpace(v.ServerVersion.Major)
	minor := strings.TrimSpace(v.ServerVersion.Minor)
	if major != "" && minor != "" {
		return major + "." + minor, nil
	}
	return "", fmt.Errorf("server version missing from kubectl output")
}

// condition is one node condition entry.
type condition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// address is one node address entry.
type address struct {
	Type    string `json:"type"`
	Address string `json:"address"`
}

// nodeItem is the subset of a Node object we consume.
type nodeItem struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Addresses  []address   `json:"addresses"`
		Conditions []condition `json:"conditions"`
		NodeInfo   struct {
			KubeletVersion          string `json:"kubeletVersion"`
			OSImage                 string `json:"osImage"`
			ContainerRuntimeVersion string `json:"containerRuntimeVersion"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

// parseNodes parses `kubectl get nodes -o json` and returns nodes sorted by
// name. Missing fields are tolerated; malformed JSON is an error.
func parseNodes(out string) ([]Node, error) {
	var list struct {
		Items []nodeItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("malformed nodes JSON: %w", err)
	}
	nodes := make([]Node, 0, len(list.Items))
	for _, item := range list.Items {
		name := strings.TrimSpace(item.Metadata.Name)
		if name == "" {
			continue
		}
		ready, abnormal := nodeHealth(item.Status.Conditions)
		nodes = append(nodes, Node{
			Name:             name,
			Ready:            ready,
			Roles:            nodeRoles(item.Metadata.Labels),
			KubeletVersion:   strings.TrimSpace(item.Status.NodeInfo.KubeletVersion),
			OSImage:          strings.TrimSpace(item.Status.NodeInfo.OSImage),
			ContainerRuntime: strings.TrimSpace(item.Status.NodeInfo.ContainerRuntimeVersion),
			InternalIP:       internalIP(item.Status.Addresses),
			Conditions:       abnormal,
		})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	return nodes, nil
}

// nodeRoles extracts sorted role names from node-role.kubernetes.io/* labels.
func nodeRoles(labels map[string]string) []string {
	roles := make([]string, 0, len(labels))
	for key := range labels {
		role, ok := strings.CutPrefix(key, roleLabelPrefix)
		if !ok || role == "" {
			continue
		}
		roles = append(roles, role)
	}
	sort.Strings(roles)
	return roles
}

// nodeHealth reports whether the Ready condition is True and lists the other
// conditions that are True (pressure or other abnormal states), sorted.
func nodeHealth(conditions []condition) (bool, []string) {
	ready := false
	abnormal := make([]string, 0, len(conditions))
	seen := make(map[string]bool, len(conditions))
	for _, c := range conditions {
		typ := strings.TrimSpace(c.Type)
		if typ == "" {
			continue
		}
		isTrue := strings.EqualFold(strings.TrimSpace(c.Status), "true")
		if typ == "Ready" {
			if isTrue {
				ready = true
			}
			continue
		}
		if isTrue && !seen[typ] {
			seen[typ] = true
			abnormal = append(abnormal, typ)
		}
	}
	sort.Strings(abnormal)
	return ready, abnormal
}

// internalIP returns the first InternalIP address, or "".
func internalIP(addresses []address) string {
	for _, a := range addresses {
		if a.Type == "InternalIP" {
			if ip := strings.TrimSpace(a.Address); ip != "" {
				return ip
			}
		}
	}
	return ""
}

// workloadItem is the subset of a Deployment/StatefulSet/DaemonSet we consume.
type workloadItem struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas          *int `json:"readyReplicas"`
		AvailableReplicas      *int `json:"availableReplicas"`
		DesiredNumberScheduled *int `json:"desiredNumberScheduled"`
		NumberReady            *int `json:"numberReady"`
		NumberAvailable        *int `json:"numberAvailable"`
	} `json:"status"`
}

// parseWorkloads parses the combined deployments/statefulsets/daemonsets list
// and returns workloads sorted by (kind, namespace, name).
func parseWorkloads(out string) ([]Workload, error) {
	var list struct {
		Items []workloadItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("malformed workloads JSON: %w", err)
	}
	workloads := make([]Workload, 0, len(list.Items))
	for _, item := range list.Items {
		w := Workload{
			Kind:      strings.TrimSpace(item.Kind),
			Namespace: strings.TrimSpace(item.Metadata.Namespace),
			Name:      strings.TrimSpace(item.Metadata.Name),
		}
		if w.Name == "" {
			continue
		}
		if w.Kind == "DaemonSet" {
			w.Desired = intOr(item.Status.DesiredNumberScheduled, 0)
			w.Ready = intOr(item.Status.NumberReady, 0)
			w.Available = intOr(item.Status.NumberAvailable, 0)
		} else {
			// Deployments and StatefulSets default to one replica when unset.
			w.Desired = intOr(item.Spec.Replicas, 1)
			w.Ready = intOr(item.Status.ReadyReplicas, 0)
			w.Available = intOr(item.Status.AvailableReplicas, 0)
		}
		workloads = append(workloads, w)
	}
	sort.Slice(workloads, func(i, j int) bool {
		a, b := workloads[i], workloads[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	return workloads, nil
}

// planItem is the subset of a Plan object we consume.
type planItem struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Concurrency        int    `json:"concurrency"`
		Version            string `json:"version"`
		ServiceAccountName string `json:"serviceAccountName"`
	} `json:"spec"`
	Status struct {
		LatestVersion string      `json:"latestVersion"`
		LatestHash    string      `json:"latestHash"`
		Conditions    []condition `json:"conditions"`
	} `json:"status"`
}

// parsePlans parses `kubectl get plans -A -o json` and returns the plans sorted
// by (namespace, name). Items are decoded one by one so a single malformed item
// is skipped instead of discarding the whole list; a missing concurrency
// defaults to 1.
func parsePlans(out string) ([]UpgradePlan, error) {
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("malformed plans JSON: %w", err)
	}
	plans := make([]UpgradePlan, 0, len(list.Items))
	for _, raw := range list.Items {
		var item planItem
		if err := json.Unmarshal(raw, &item); err != nil {
			continue
		}
		name := strings.TrimSpace(item.Metadata.Name)
		if name == "" {
			continue
		}
		concurrency := item.Spec.Concurrency
		if concurrency < 1 {
			concurrency = 1
		}
		plans = append(plans, UpgradePlan{
			Name:               name,
			Namespace:          strings.TrimSpace(item.Metadata.Namespace),
			Concurrency:        concurrency,
			Version:            strings.TrimSpace(item.Spec.Version),
			LatestVersion:      strings.TrimSpace(item.Status.LatestVersion),
			LatestHash:         strings.TrimSpace(item.Status.LatestHash),
			Complete:           hasCondition(item.Status.Conditions, "Complete"),
			Progressing:        hasCondition(item.Status.Conditions, "Progressing"),
			ServiceAccountName: strings.TrimSpace(item.Spec.ServiceAccountName),
		})
	}
	sort.Slice(plans, func(i, j int) bool {
		if plans[i].Namespace != plans[j].Namespace {
			return plans[i].Namespace < plans[j].Namespace
		}
		return plans[i].Name < plans[j].Name
	})
	return plans, nil
}

// hasCondition reports whether a condition of the given type is True.
func hasCondition(conditions []condition, typ string) bool {
	for _, c := range conditions {
		if strings.TrimSpace(c.Type) == typ && strings.EqualFold(strings.TrimSpace(c.Status), "true") {
			return true
		}
	}
	return false
}

// intOr dereferences v, returning fallback when it is nil.
func intOr(v *int, fallback int) int {
	if v == nil {
		return fallback
	}
	return *v
}

// --- Gated node actions ---
//
// The actions below only COMPILE a declarative task: this package never runs
// kubectl itself. The TaskSpec is staged in the mutation queue and run by the
// queue executor only after the operator confirms it.

// maxNodeNameLen is the DNS-1123 subdomain limit shared by Kubernetes node and
// workload names.
const maxNodeNameLen = 253

// maxNamespaceNameLen is the DNS-1123 label limit for a Kubernetes namespace.
const maxNamespaceNameLen = 63

// scaleMaxReplicas bounds the scale replica count.
const scaleMaxReplicas = 1000

// drainTimeoutMin, drainTimeoutMax and drainDefaultTimeout bound and default
// the drain --timeout flag.
const (
	drainTimeoutMin     = 30
	drainTimeoutMax     = 1800
	drainDefaultTimeout = 300
)

// ManagementActions returns the only mutations this plugin declares: cordon,
// uncordon, drain and scale. The node actions are maintenance actions that take
// one required node name; cordon and uncordon are reversible, drain evicts pods
// and leaves the node unschedulable until it is uncordoned. Scale sets a
// workload's declarative desired replica count.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "cordon",
				Label:       "Cordon Node",
				Description: "Mark a node unschedulable so new pods are not placed on it",
				Options: []plugin.OptionSchema{
					{Name: "node", Type: "string", Required: true, Description: "Kubernetes node name (DNS-1123 subdomain)"},
				},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Cordon this node? New pods will no longer be scheduled on it.",
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "uncordon",
				Label:       "Uncordon Node",
				Description: "Mark a node schedulable again so new pods may be placed on it",
				Options: []plugin.OptionSchema{
					{Name: "node", Type: "string", Required: true, Description: "Kubernetes node name (DNS-1123 subdomain)"},
				},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Uncordon this node? New pods may be scheduled on it again.",
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "drain",
				Label:       "Drain Node",
				Description: "Evict a node's pods and mark it unschedulable for maintenance",
				Options: []plugin.OptionSchema{
					{Name: "node", Type: "string", Required: true, Description: "Kubernetes node name (DNS-1123 subdomain)"},
					{Name: "deleteEmptyDirData", Type: "bool", Default: false, Description: "Delete pods whose only storage is emptyDir (passes --delete-emptydir-data)"},
					{Name: "force", Type: "bool", Default: false, Description: "Continue even when a pod is not managed by a controller (passes --force)"},
					{Name: "timeoutSeconds", Type: "int", Default: drainDefaultTimeout, Description: "Seconds before the drain gives up, 30-1800"},
				},
			},
			Category:         newapi.ActionCategoryMaintenance,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "Drain this node? Its pods will be evicted and rescheduled elsewhere; the node stays unschedulable until uncordoned.",
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "scale",
				Label:       "Scale Workload",
				Description: "Set a Deployment's or StatefulSet's desired replica count",
				Options: []plugin.OptionSchema{
					{Name: "kind", Type: "select", Default: "deployment", Enum: []string{"deployment", "statefulset"}, Description: "Workload kind to scale"},
					{Name: "namespace", Type: "string", Required: true, Description: "Kubernetes namespace (DNS-1123 label)"},
					{Name: "name", Type: "string", Required: true, Description: "Workload name (DNS-1123 subdomain)"},
					{Name: "replicas", Type: "int", Required: true, Description: "Desired replica count, 0-1000"},
				},
			},
			Category:         newapi.ActionCategoryConfiguration,
			Idempotent:       true,
			Dangerous:        true,
			ConfirmPrompt:    "Scale this workload? Every pod above the new replica count is stopped immediately; scaling to zero stops all of them.",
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

// managementAction returns the declared spec for the exact action name. The
// match is case-sensitive so the compiled argv always carries the literal
// lowercase kubectl subcommand.
func (p *Plugin) managementAction(action string) (newapi.ManagementActionSpec, bool) {
	for _, spec := range p.ManagementActions() {
		if spec.Name == action {
			return spec, true
		}
	}
	return newapi.ManagementActionSpec{}, false
}

// ValidateAction validates one action request: the action must be declared,
// the required options present, their values Go strings and the names valid
// Kubernetes names. The last check is what keeps shell syntax such as "--all",
// "; rm -rf /" or "$(id)" out of the compiled argv. Drain's optional flags and
// scale's kind and replica count are type- and range-checked here too, before
// anything is compiled.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	spec, ok := p.managementAction(action)
	if !ok {
		return fmt.Errorf("unsupported kubernetes action: %s", action)
	}
	if action == "scale" {
		return validateScaleOptions(spec, opts)
	}
	if err := newapi.ValidateManagementOptions(spec, opts); err != nil {
		return err
	}
	raw := opts["node"]
	node, ok := raw.(string)
	if !ok {
		return fmt.Errorf("option %q for action %q must be a string, got %T", "node", spec.Name, raw)
	}
	if !validDNS1123Subdomain(node) {
		return fmt.Errorf("invalid Kubernetes node name %q: must be a DNS-1123 subdomain (lowercase alphanumerics, '-' or '.', at most %d characters, each dot-separated label non-empty and starting/ending with an alphanumeric)", node, maxNodeNameLen)
	}
	if action == "drain" {
		return validateDrainOptions(opts)
	}
	return nil
}

// validateScaleOptions checks scale's options after their declaration: kind is
// a Go string from the declared enum, namespace a DNS-1123 label, name a
// DNS-1123 subdomain and replicas a whole number in [0, scaleMaxReplicas]. The
// kind type is checked before ValidateManagementOptions because that check
// stringifies enum values.
func validateScaleOptions(spec newapi.ManagementActionSpec, opts map[string]any) error {
	if raw, ok := opts["kind"]; ok {
		if _, ok := raw.(string); !ok {
			return fmt.Errorf("option %q for action %q must be a string, got %T", "kind", spec.Name, raw)
		}
	}
	if err := newapi.ValidateManagementOptions(spec, opts); err != nil {
		return err
	}
	namespace, ok := opts["namespace"].(string)
	if !ok {
		return fmt.Errorf("option %q for action %q must be a string, got %T", "namespace", spec.Name, opts["namespace"])
	}
	if !validNamespaceName(namespace) {
		return fmt.Errorf("invalid Kubernetes namespace %q: must be a DNS-1123 label (lowercase alphanumerics and '-', at most %d characters, starting and ending with an alphanumeric)", namespace, maxNamespaceNameLen)
	}
	name, ok := opts["name"].(string)
	if !ok {
		return fmt.Errorf("option %q for action %q must be a string, got %T", "name", spec.Name, opts["name"])
	}
	if !validDNS1123Subdomain(name) {
		return fmt.Errorf("invalid Kubernetes workload name %q: must be a DNS-1123 subdomain (lowercase alphanumerics, '-' or '.', at most %d characters, each dot-separated label non-empty and starting/ending with an alphanumeric)", name, maxNodeNameLen)
	}
	raw := opts["replicas"]
	if _, ok := boundedWholeNumber(raw, 0, scaleMaxReplicas); !ok {
		return fmt.Errorf("option %q for action %q must be a whole number between %d and %d, got %v (%T)", "replicas", spec.Name, 0, scaleMaxReplicas, raw, raw)
	}
	return nil
}

// validateDrainOptions checks drain's optional flags after the node name:
// deleteEmptyDirData and force must be Go bools, and timeoutSeconds a whole
// number of seconds in [drainTimeoutMin, drainTimeoutMax].
func validateDrainOptions(opts map[string]any) error {
	for _, name := range []string{"deleteEmptyDirData", "force"} {
		if raw, ok := opts[name]; ok {
			if _, ok := raw.(bool); !ok {
				return fmt.Errorf("option %q for action %q must be a bool, got %T", name, "drain", raw)
			}
		}
	}
	raw, ok := opts["timeoutSeconds"]
	if !ok {
		return nil
	}
	if _, ok := drainSeconds(raw); !ok {
		return fmt.Errorf("option %q for action %q must be a whole number of seconds between %d and %d, got %v (%T)", "timeoutSeconds", "drain", drainTimeoutMin, drainTimeoutMax, raw, raw)
	}
	return nil
}

// drainSeconds resolves a timeoutSeconds value to an int within
// [drainTimeoutMin, drainTimeoutMax].
func drainSeconds(value any) (int, bool) {
	return boundedWholeNumber(value, drainTimeoutMin, drainTimeoutMax)
}

// boundedWholeNumber coerces an option value to a whole number within
// [min, max]. Only int, int64 and integral float64 (JSON numbers decode to
// float64) are accepted; a string, bool, nil or fractional value is rejected.
func boundedWholeNumber(value any, min, max int) (int, bool) {
	switch v := value.(type) {
	case int:
		if v < min || v > max {
			return 0, false
		}
		return v, true
	case int64:
		if v < int64(min) || v > int64(max) {
			return 0, false
		}
		return int(v), true
	case float64:
		if math.Trunc(v) != v || v < float64(min) || v > float64(max) {
			return 0, false
		}
		return int(v), true
	}
	return 0, false
}

// Compile turns a validated action into exactly one declarative
// ansible.builtin.command step. Cordon/uncordon use a fixed three-element
// argv; drain adds its fixed flags and the resolved timeout; scale renders the
// validated kind, name, replica count and namespace. No shell is involved and
// no other option is interpolated.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}
	if action == "scale" {
		return scaleTask(opts), nil
	}
	node, _ := opts["node"].(string) // ValidateAction proved the type
	if action == "drain" {
		return drainTask(node, opts), nil
	}
	verb := "Cordon"
	if action == "uncordon" {
		verb = "Uncordon"
	}
	return plugin.TaskSpec{
		Name: fmt.Sprintf("%s Kubernetes node %s", verb, node),
		Steps: []plugin.TaskStep{
			{
				Name:   fmt.Sprintf("kubectl %s %s", action, node),
				Module: "ansible.builtin.command",
				Params: map[string]any{"argv": []string{kubectlBinary, action, node}},
			},
		},
	}, nil
}

// drainTask builds drain's single-step task. ValidateAction already proved
// every option's type and range, so this only resolves the defaults and the
// argv order: --delete-emptydir-data before --force.
func drainTask(node string, opts map[string]any) plugin.TaskSpec {
	timeout := drainDefaultTimeout
	if raw, ok := opts["timeoutSeconds"]; ok {
		if seconds, ok := drainSeconds(raw); ok {
			timeout = seconds
		}
	}
	argv := []string{
		kubectlBinary,
		"drain",
		node,
		"--ignore-daemonsets",
		"--timeout=" + strconv.Itoa(timeout) + "s",
	}
	if deleteEmptyDir, _ := opts["deleteEmptyDirData"].(bool); deleteEmptyDir {
		argv = append(argv, "--delete-emptydir-data")
	}
	if force, _ := opts["force"].(bool); force {
		argv = append(argv, "--force")
	}
	return plugin.TaskSpec{
		Name: fmt.Sprintf("Drain Kubernetes node %s", node),
		Steps: []plugin.TaskStep{
			{
				Name:   fmt.Sprintf("kubectl drain %s", node),
				Module: "ansible.builtin.command",
				Params: map[string]any{"argv": argv},
			},
		},
	}
}

// scaleTask builds scale's single-step task. ValidateAction already proved the
// option types, the kind enum and the replica range, so this only resolves the
// kind default and the fixed argv order.
func scaleTask(opts map[string]any) plugin.TaskSpec {
	kind := "deployment"
	if raw, ok := opts["kind"].(string); ok && raw != "" {
		kind = raw
	}
	namespace, _ := opts["namespace"].(string) // ValidateAction proved the type
	name, _ := opts["name"].(string)           // ValidateAction proved the type
	replicas, _ := boundedWholeNumber(opts["replicas"], 0, scaleMaxReplicas)
	argv := []string{
		kubectlBinary,
		"scale",
		kind,
		name,
		"--replicas=" + strconv.Itoa(replicas),
		"--namespace=" + namespace,
	}
	return plugin.TaskSpec{
		Name: fmt.Sprintf("Scale Kubernetes %s %s/%s", kind, namespace, name),
		Steps: []plugin.TaskStep{
			{
				Name:   fmt.Sprintf("kubectl scale %s %s", kind, name),
				Module: "ansible.builtin.command",
				Params: map[string]any{"argv": argv},
			},
		},
	}
}

// validDNS1123Subdomain reports whether name is a DNS-1123 subdomain, the
// shape Kubernetes node and workload names have: lowercase alphanumerics, '-'
// and '.', at most 253 characters, and every dot-separated label non-empty and
// starting and ending with an alphanumeric.
func validDNS1123Subdomain(name string) bool {
	if len(name) > maxNodeNameLen {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !isLowerAlnum(c) && c != '-' {
				return false
			}
		}
		if !isLowerAlnum(label[0]) || !isLowerAlnum(label[len(label)-1]) {
			return false
		}
	}
	return true
}

// validNamespaceName reports whether name is a DNS-1123 label, the shape a
// Kubernetes namespace has: 1 to 63 lowercase alphanumerics or '-', starting
// and ending with an alphanumeric. A namespace never contains a dot.
func validNamespaceName(name string) bool {
	if len(name) == 0 || len(name) > maxNamespaceNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !isLowerAlnum(c) && c != '-' {
			return false
		}
	}
	return isLowerAlnum(name[0]) && isLowerAlnum(name[len(name)-1])
}

// isLowerAlnum reports whether c is a lowercase ASCII letter or a digit.
func isLowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}
