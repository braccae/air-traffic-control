package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// fakeRunner is an offline command runner: scripted output and errors, no
// host, no shell and no kubectl.
type fakeRunner struct {
	calls []string
	fn    func(ctx context.Context, cmd string) (string, error)
}

func (f *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.fn == nil {
		return "", nil
	}
	return f.fn(ctx, cmd)
}

// commandResponse is the scripted result for one fixed command.
type commandResponse struct {
	out string
	err error
}

// scriptedRunner answers the given fixed commands and fails on anything else,
// proving the plugin never builds commands from host or cluster data.
func scriptedRunner(responses map[string]commandResponse) *fakeRunner {
	return &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		resp, ok := responses[cmd]
		if !ok {
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
		return resp.out, resp.err
	}}
}

func healthyResponses() map[string]commandResponse {
	return map[string]commandResponse{
		cmdVersion.String():        {out: versionFixture},
		cmdNodes.String():          {out: nodesFixture},
		cmdWorkloads.String():      {out: workloadsFixture},
		cmdPlans.String():          {out: plansFixture},
		cmdCurrentContext.String(): {out: "k3s-default\n"},
	}
}

func linuxFacts() plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "server-1",
		OSFamily:         "linux",
		HostRoute:        "192.0.2.10",
		ActiveConnection: "connection/ssh",
	}
}

// readState runs Read and returns the typed payload.
func readState(t *testing.T, r plugin.Runner) State {
	t.Helper()
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	state, ok := got.(State)
	if !ok {
		t.Fatalf("payload type = %T", got)
	}
	return state
}

const versionFixture = `{
  "clientVersion": {"major": "1", "minor": "30", "gitVersion": "v1.30.2"},
  "serverVersion": {"major": "1", "minor": "29", "gitVersion": "v1.29.4+k3s1"}
}`

const nodesFixture = `{
  "items": [
    {
      "metadata": {"name": "worker-b", "labels": {"node-role.kubernetes.io/worker": ""}},
      "status": {
        "addresses": [
          {"type": "Hostname", "address": "worker-b"},
          {"type": "InternalIP", "address": "192.0.2.12"}
        ],
        "conditions": [
          {"type": "MemoryPressure", "status": "False"},
          {"type": "Ready", "status": "True"}
        ],
        "nodeInfo": {
          "kubeletVersion": "v1.29.4+k3s1",
          "osImage": "Debian GNU/Linux 12",
          "containerRuntimeVersion": "containerd://1.7.13-k3s1"
        }
      }
    },
    {
      "metadata": {
        "name": "control-a",
        "labels": {
          "node-role.kubernetes.io/control-plane": "",
          "node-role.kubernetes.io/etcd": "",
          "kubernetes.io/hostname": "control-a"
        }
      },
      "status": {
        "addresses": [{"type": "InternalIP", "address": "192.0.2.11"}],
        "conditions": [
          {"type": "Ready", "status": "True"},
          {"type": "DiskPressure", "status": "True"},
          {"type": "MemoryPressure", "status": "True"}
        ],
        "nodeInfo": {
          "kubeletVersion": "v1.29.4+k3s1",
          "osImage": "Debian GNU/Linux 12",
          "containerRuntimeVersion": "containerd://1.7.13-k3s1"
        }
      }
    },
    {
      "metadata": {"name": "worker-a"},
      "status": {"conditions": [{"type": "MemoryPressure", "status": "False"}]}
    }
  ]
}`

const workloadsFixture = `{
  "items": [
    {
      "kind": "StatefulSet",
      "metadata": {"name": "db", "namespace": "data"},
      "spec": {"replicas": 2},
      "status": {"readyReplicas": 1}
    },
    {
      "kind": "Deployment",
      "metadata": {"name": "web", "namespace": "apps"},
      "spec": {"replicas": 3},
      "status": {"readyReplicas": 2, "availableReplicas": 2}
    },
    {
      "kind": "DaemonSet",
      "metadata": {"name": "agent", "namespace": "kube-system"},
      "status": {"desiredNumberScheduled": 4, "numberReady": 4, "numberAvailable": 3}
    }
  ]
}`

// plansFixture lists the server plan before the agent plan so the test proves
// the (namespace, name) sort, and exercises the default concurrency and both
// condition mappings.
const plansFixture = `{
  "items": [
    {
      "metadata": {"name": "k3s-server", "namespace": "system-upgrade"},
      "spec": {"concurrency": 2, "version": "v1.30.1+k3s1", "serviceAccountName": "system-upgrade"},
      "status": {
        "latestVersion": "v1.29.4+k3s1",
        "latestHash": "sha256:aaaa",
        "conditions": [{"type": "Complete", "status": "True"}, {"type": "Progressing", "status": "False"}]
      }
    },
    {
      "metadata": {"name": "k3s-agent", "namespace": "system-upgrade"},
      "spec": {"version": "v1.30.1+k3s1"},
      "status": {"conditions": [{"type": "Progressing", "status": "True"}]}
    }
  ]
}`

func TestMeta(t *testing.T) {
	meta := New().Meta()
	if meta.ID != "system/kubernetes" || meta.Kind != plugin.KindSystem || meta.Name != "kubernetes" {
		t.Errorf("meta = %+v", meta)
	}
	if meta.Label != "Kubernetes" || meta.Icon != "hub" {
		t.Errorf("meta display = %+v", meta)
	}
	if meta.Description == "" {
		t.Error("description must not be empty")
	}
	if meta.Order <= 30 {
		t.Errorf("Order = %d, want after the BMC plugin (30)", meta.Order)
	}
}

func TestCompatible(t *testing.T) {
	p := New()
	cases := []struct {
		name string
		h    plugin.HostFacts
		want bool
	}{
		{"linux", plugin.HostFacts{OSFamily: "linux"}, true},
		{"windows", plugin.HostFacts{OSFamily: "windows"}, false},
		{"router switch", plugin.HostFacts{OSFamily: "router_switch"}, true},
		{"unknown", plugin.HostFacts{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Compatible(tc.h); got != tc.want {
				t.Errorf("Compatible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	if len(req.ControllerCollections) != 0 {
		t.Errorf("controller collections = %v, want none", req.ControllerCollections)
	}
	if len(req.HostPackages) != 0 {
		t.Errorf("host packages = %v, want none (documented in docs/kubernetes.md)", req.HostPackages)
	}
}

func TestCollectionContract(t *testing.T) {
	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindSystem); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	if got := p.CollectionSchedule(); got.Interval != 60*time.Second || got.TTL != 60*time.Second {
		t.Errorf("schedule = %+v, want the 60s system tier", got)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "kubernetes" || schema.Description == "" {
		t.Errorf("schema = %+v", schema)
	}
}

func TestReadOnlyNoMutationSurface(t *testing.T) {
	var p any = New()
	if _, ok := p.(plugin.Actor); ok {
		t.Error("plugin must not implement plugin.Actor in this increment")
	}
	if _, ok := p.(newapi.ManagementPlugin); ok {
		t.Error("plugin must not implement newapi.ManagementPlugin in this increment")
	}
}

func TestCommandsAreFixedArgv(t *testing.T) {
	cases := []struct {
		cmd  fixedCommand
		want string
	}{
		{cmdLookPath, "command -v kubectl"},
		{cmdVersion, "kubectl version -o json"},
		{cmdNodes, "kubectl get nodes -o json"},
		{cmdWorkloads, "kubectl get deployments,statefulsets,daemonsets --all-namespaces -o json"},
		{cmdPlans, "kubectl get plans -A -o json"},
		{cmdCurrentContext, "kubectl config current-context"},
	}
	for _, tc := range cases {
		rendered := tc.cmd.String()
		if rendered != tc.want {
			t.Errorf("command = %q, want %q", rendered, tc.want)
		}
		if strings.Contains(rendered, "$(") || strings.Contains(rendered, "`") {
			t.Errorf("command must not use command substitution: %q", rendered)
		}
	}
}

func TestProbeNilRunner(t *testing.T) {
	det, err := New().Probe(context.Background(), nil, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeKubectlMissing(t *testing.T) {
	r := scriptedRunner(map[string]commandResponse{
		cmdLookPath.String(): {out: ""},
	})
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "kubectl not found") {
		t.Errorf("detection = %+v", det)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls = %v, want only the command -v check", r.calls)
	}
}

func TestProbeLookPathError(t *testing.T) {
	r := scriptedRunner(map[string]commandResponse{
		cmdLookPath.String(): {err: errors.New("shell unavailable")},
	})
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeOnline(t *testing.T) {
	r := scriptedRunner(map[string]commandResponse{
		cmdLookPath.String(): {out: "/usr/bin/kubectl\n"},
		cmdVersion.String():  {out: versionFixture},
	})
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || det.Details != "/usr/bin/kubectl" {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeClusterUnreachable(t *testing.T) {
	r := scriptedRunner(map[string]commandResponse{
		cmdLookPath.String(): {out: "/usr/bin/kubectl"},
		cmdVersion.String():  {err: errors.New("The connection to the server 192.0.2.1:6443 was refused")},
	})
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "cluster unreachable") {
		t.Errorf("detection = %+v", det)
	}
}

func TestReadNilRunner(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, linuxFacts()); err == nil {
		t.Fatal("Read with a nil runner must fail")
	}
}

func TestReadHappyPath(t *testing.T) {
	r := scriptedRunner(healthyResponses())
	state := readState(t, r)

	if state.Context != "k3s-default" {
		t.Errorf("context = %q", state.Context)
	}
	if state.ServerVersion != "v1.29.4+k3s1" {
		t.Errorf("serverVersion = %q", state.ServerVersion)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("warnings = %v", state.Warnings)
	}

	if len(state.Nodes) != 3 {
		t.Fatalf("nodes = %+v", state.Nodes)
	}
	if got := []string{state.Nodes[0].Name, state.Nodes[1].Name, state.Nodes[2].Name}; fmt.Sprint(got) != "[control-a worker-a worker-b]" {
		t.Errorf("nodes not sorted by name: %v", got)
	}
	control := state.Nodes[0]
	if !control.Ready || control.InternalIP != "192.0.2.11" ||
		control.KubeletVersion != "v1.29.4+k3s1" ||
		control.OSImage != "Debian GNU/Linux 12" ||
		control.ContainerRuntime != "containerd://1.7.13-k3s1" {
		t.Errorf("control node = %+v", control)
	}
	if fmt.Sprint(control.Roles) != "[control-plane etcd]" {
		t.Errorf("control roles = %v", control.Roles)
	}
	if fmt.Sprint(control.Conditions) != "[DiskPressure MemoryPressure]" {
		t.Errorf("control conditions = %v", control.Conditions)
	}
	if state.Nodes[1].Ready || len(state.Nodes[1].Roles) != 0 || state.Nodes[1].InternalIP != "" {
		t.Errorf("worker-a = %+v, want no ready condition, no roles, no IP", state.Nodes[1])
	}

	if len(state.Workloads) != 3 {
		t.Fatalf("workloads = %+v", state.Workloads)
	}
	want := []Workload{
		{Kind: "DaemonSet", Namespace: "kube-system", Name: "agent", Desired: 4, Ready: 4, Available: 3},
		{Kind: "Deployment", Namespace: "apps", Name: "web", Desired: 3, Ready: 2, Available: 2},
		{Kind: "StatefulSet", Namespace: "data", Name: "db", Desired: 2, Ready: 1, Available: 0},
	}
	for i := range want {
		if state.Workloads[i] != want[i] {
			t.Errorf("workload[%d] = %+v, want %+v", i, state.Workloads[i], want[i])
		}
	}

	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	for _, key := range []string{`"serverVersion"`, `"context"`, `"nodes"`, `"workloads"`, `"upgradePlans"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("json = %s missing %s", raw, key)
		}
	}

	wantCalls := []string{
		cmdVersion.String(),
		cmdNodes.String(),
		cmdWorkloads.String(),
		cmdPlans.String(),
		cmdCurrentContext.String(),
	}
	if fmt.Sprint(r.calls) != fmt.Sprint(wantCalls) {
		t.Errorf("calls = %v, want %v", r.calls, wantCalls)
	}
}

func TestReadNodeWithoutReadyCondition(t *testing.T) {
	responses := healthyResponses()
	responses[cmdNodes.String()] = commandResponse{out: `{"items": [
      {
        "metadata": {"name": "odd-node"},
        "status": {"conditions": [
          {"type": "Ready", "status": "Unknown"},
          {"type": "KernelDeadlock", "status": "True"},
          {"type": "WeirdCondition", "status": "True"},
          {"type": "DiskPressure", "status": "False"}
        ]}
      },
      {"metadata": {"name": "bare-node"}, "status": {}}
    ]}`}
	state := readState(t, scriptedRunner(responses))

	if len(state.Nodes) != 2 {
		t.Fatalf("nodes = %+v", state.Nodes)
	}
	if state.Nodes[0].Name != "bare-node" || state.Nodes[0].Ready || len(state.Nodes[0].Conditions) != 0 {
		t.Errorf("bare-node = %+v", state.Nodes[0])
	}
	if state.Nodes[1].Name != "odd-node" || state.Nodes[1].Ready ||
		fmt.Sprint(state.Nodes[1].Conditions) != "[KernelDeadlock WeirdCondition]" {
		t.Errorf("odd-node = %+v", state.Nodes[1])
	}
}

func TestReadRolesExtractedAndSorted(t *testing.T) {
	responses := healthyResponses()
	responses[cmdNodes.String()] = commandResponse{out: `{"items": [
      {
        "metadata": {
          "name": "multi-role",
          "labels": {
            "node-role.kubernetes.io/worker": "",
            "node-role.kubernetes.io/etcd": "",
            "node-role.kubernetes.io/control-plane": "",
            "node-role.kubernetes.io/": "",
            "kubernetes.io/hostname": "multi-role"
          }
        },
        "status": {"conditions": [{"type": "Ready", "status": "True"}]}
      }
    ]}`}
	state := readState(t, scriptedRunner(responses))
	if len(state.Nodes) != 1 {
		t.Fatalf("nodes = %+v", state.Nodes)
	}
	if got := fmt.Sprint(state.Nodes[0].Roles); got != "[control-plane etcd worker]" {
		t.Errorf("roles = %v, want sorted [control-plane etcd worker]", got)
	}
}

func TestReadMalformedSectionKeepsOthers(t *testing.T) {
	responses := healthyResponses()
	responses[cmdVersion.String()] = commandResponse{out: `{"serverVersion": `}
	state := readState(t, scriptedRunner(responses))

	if state.ServerVersion != "" {
		t.Errorf("serverVersion = %q, want empty after malformed JSON", state.ServerVersion)
	}
	if len(state.Warnings) != 1 || !strings.Contains(state.Warnings[0], "version") ||
		!strings.Contains(state.Warnings[0], "malformed version JSON") {
		t.Errorf("warnings = %v", state.Warnings)
	}
	if len(state.Nodes) != 3 || len(state.Workloads) != 3 {
		t.Errorf("other sections must be kept: nodes=%d workloads=%d", len(state.Nodes), len(state.Workloads))
	}
}

func TestReadOneCommandFailsKeepsOthers(t *testing.T) {
	responses := healthyResponses()
	responses[cmdNodes.String()] = commandResponse{err: errors.New("exit status 1: connection refused")}
	state := readState(t, scriptedRunner(responses))

	if state.Nodes != nil {
		t.Errorf("nodes = %+v, want nil after the command failed", state.Nodes)
	}
	if len(state.Warnings) != 1 || !strings.Contains(state.Warnings[0], "nodes") ||
		!strings.Contains(state.Warnings[0], "connection refused") {
		t.Errorf("warnings = %v", state.Warnings)
	}
	if state.ServerVersion == "" || len(state.Workloads) != 3 {
		t.Errorf("other sections must be kept: version=%q workloads=%d", state.ServerVersion, len(state.Workloads))
	}
}

func TestReadContextUnavailable(t *testing.T) {
	responses := healthyResponses()
	responses[cmdCurrentContext.String()] = commandResponse{err: errors.New("no kubeconfig")}
	state := readState(t, scriptedRunner(responses))

	if state.Context != "" {
		t.Errorf("context = %q, want empty", state.Context)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("an optional context failure must not add warnings: %v", state.Warnings)
	}
}

func TestReadEveryCommandFails(t *testing.T) {
	responses := map[string]commandResponse{
		cmdVersion.String():        {err: errors.New("kubectl: command not found")},
		cmdNodes.String():          {err: errors.New("connection refused")},
		cmdWorkloads.String():      {err: errors.New("connection refused")},
		cmdPlans.String():          {err: errors.New("connection refused")},
		cmdCurrentContext.String(): {err: errors.New("connection refused")},
	}
	got, err := New().Read(context.Background(), scriptedRunner(responses), linuxFacts())
	if err == nil {
		t.Fatalf("Read = %+v, want an error instead of an empty healthy payload", got)
	}
	if !strings.Contains(err.Error(), "no Kubernetes data readable") || !strings.Contains(err.Error(), "version:") {
		t.Errorf("err = %v, want the first failure named", err)
	}
	if got != nil {
		t.Errorf("payload = %+v, want nil", got)
	}
}

func TestReadEmptyOutputIsError(t *testing.T) {
	responses := map[string]commandResponse{
		cmdVersion.String():        {out: ""},
		cmdNodes.String():          {out: "  \n"},
		cmdWorkloads.String():      {out: ""},
		cmdPlans.String():          {out: ""},
		cmdCurrentContext.String(): {out: ""},
	}
	if _, err := New().Read(context.Background(), scriptedRunner(responses), linuxFacts()); err == nil {
		t.Fatal("empty kubectl output must not be reported as a healthy payload")
	}
}

func TestReadCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := New().Read(ctx, scriptedRunner(healthyResponses()), linuxFacts())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestReadContextCancelledMidRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if cmd == cmdVersion.String() {
			cancel()
			return versionFixture, nil
		}
		return "", fmt.Errorf("unexpected command %q", cmd)
	}}
	_, err := New().Read(ctx, r, linuxFacts())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// workloadListJSON renders n generic Deployment items.
func workloadListJSON(n int) string {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"kind":"Deployment","metadata":{"name":"d-%03d","namespace":"ns"},"spec":{"replicas":1},"status":{"readyReplicas":1,"availableReplicas":1}}`, i)
	}
	b.WriteString(`]}`)
	return b.String()
}

func TestReadWorkloadsTruncated(t *testing.T) {
	responses := healthyResponses()
	responses[cmdWorkloads.String()] = commandResponse{out: workloadListJSON(maxItems + 1)}
	state := readState(t, scriptedRunner(responses))

	if len(state.Workloads) != maxItems {
		t.Fatalf("workloads = %d, want capped at %d", len(state.Workloads), maxItems)
	}
	if state.Workloads[0].Name != "d-000" || state.Workloads[maxItems-1].Name != fmt.Sprintf("d-%03d", maxItems-1) {
		t.Errorf("truncation must keep the sorted prefix: first=%q last=%q",
			state.Workloads[0].Name, state.Workloads[maxItems-1].Name)
	}
	found := false
	for _, warning := range state.Warnings {
		if strings.Contains(warning, "truncated") && strings.Contains(warning, "501") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want a truncation warning", state.Warnings)
	}
}

func TestReadNodesTruncated(t *testing.T) {
	var items []string
	for i := 0; i < maxItems+2; i++ {
		items = append(items, fmt.Sprintf(`{"metadata":{"name":"n-%03d"}, "status": {}}`, i))
	}
	responses := healthyResponses()
	responses[cmdNodes.String()] = commandResponse{out: `{"items":[` + strings.Join(items, ",") + `]}`}
	state := readState(t, scriptedRunner(responses))

	if len(state.Nodes) != maxItems {
		t.Fatalf("nodes = %d, want capped at %d", len(state.Nodes), maxItems)
	}
	found := false
	for _, warning := range state.Warnings {
		if strings.Contains(warning, "nodes: truncated") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want a nodes truncation warning", state.Warnings)
	}
}

func TestReadUpgradePlans(t *testing.T) {
	state := readState(t, scriptedRunner(healthyResponses()))

	if len(state.UpgradePlans) != 2 {
		t.Fatalf("upgradePlans = %+v, want 2", state.UpgradePlans)
	}
	// Sorted by (namespace, name): k3s-agent before k3s-server.
	agent, server := state.UpgradePlans[0], state.UpgradePlans[1]
	if agent.Name != "k3s-agent" || server.Name != "k3s-server" {
		t.Fatalf("plans not sorted: %+v", state.UpgradePlans)
	}
	if agent.Concurrency != 1 {
		t.Errorf("agent concurrency = %d, want the default 1", agent.Concurrency)
	}
	if server.Concurrency != 2 {
		t.Errorf("server concurrency = %d, want 2", server.Concurrency)
	}
	if !agent.Progressing || agent.Complete {
		t.Errorf("agent = complete:%v progressing:%v, want progressing only", agent.Complete, agent.Progressing)
	}
	if !server.Complete || server.Progressing {
		t.Errorf("server = complete:%v progressing:%v, want complete only", server.Complete, server.Progressing)
	}
	if server.Namespace != "system-upgrade" || server.Version != "v1.30.1+k3s1" ||
		server.LatestVersion != "v1.29.4+k3s1" || server.LatestHash != "sha256:aaaa" ||
		server.ServiceAccountName != "system-upgrade" {
		t.Errorf("server plan = %+v", server)
	}
}

func TestParsePlansTolerant(t *testing.T) {
	out := `{"items": [
		{"metadata": {"name": "no-namespace"}, "spec": {"concurrency": 0}},
		{"metadata": {"name": "  "}},
		{"metadata": {"name": "wrong-types"}, "spec": {"concurrency": "two"}},
		{"metadata": {"name": "kept", "namespace": "ns"}, "spec": {"concurrency": -3}, "status": {"conditions": [{"type": "Complete", "status": "true"}]}}
	]}`
	plans, err := parsePlans(out)
	if err != nil {
		t.Fatalf("parsePlans: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("plans = %+v, want the nameless and wrong-typed items skipped", plans)
	}
	if plans[0].Name != "no-namespace" || plans[0].Namespace != "" || plans[0].Concurrency != 1 {
		t.Errorf("no-namespace plan = %+v, want empty namespace and concurrency 1", plans[0])
	}
	if plans[1].Name != "kept" || plans[1].Concurrency != 1 || !plans[1].Complete {
		t.Errorf("kept plan = %+v, want clamped concurrency and complete", plans[1])
	}
}

func TestReadMalformedPlansKeepsNodes(t *testing.T) {
	responses := healthyResponses()
	responses[cmdPlans.String()] = commandResponse{out: `{"items":`}
	state := readState(t, scriptedRunner(responses))

	if len(state.Nodes) != 3 || len(state.Workloads) != 3 || state.ServerVersion == "" {
		t.Errorf("other sections must be kept: nodes=%d workloads=%d version=%q",
			len(state.Nodes), len(state.Workloads), state.ServerVersion)
	}
	if state.UpgradePlans != nil {
		t.Errorf("upgradePlans = %+v, want nil after malformed JSON", state.UpgradePlans)
	}
	if len(state.Warnings) != 1 || !strings.Contains(state.Warnings[0], "plans") ||
		!strings.Contains(state.Warnings[0], "malformed plans JSON") {
		t.Errorf("warnings = %v", state.Warnings)
	}
}

func TestReadPlansCommandFailsWithoutCRD(t *testing.T) {
	responses := healthyResponses()
	responses[cmdPlans.String()] = commandResponse{err: errors.New(`the server doesn't have a resource type "plans"`)}
	state := readState(t, scriptedRunner(responses))

	if len(state.Nodes) != 3 || len(state.Workloads) != 3 {
		t.Errorf("other sections must be kept: nodes=%d workloads=%d", len(state.Nodes), len(state.Workloads))
	}
	if len(state.Warnings) != 1 || !strings.Contains(state.Warnings[0], "plans") ||
		!strings.Contains(state.Warnings[0], "resource type") {
		t.Errorf("warnings = %v", state.Warnings)
	}
}

// planListJSON renders n generic Plan items in reverse name order.
func planListJSON(n int) string {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"metadata":{"name":"p-%03d","namespace":"ns"},"spec":{"concurrency":1}}`, n-1-i)
	}
	b.WriteString(`]}`)
	return b.String()
}

func TestReadPlansTruncated(t *testing.T) {
	responses := healthyResponses()
	responses[cmdPlans.String()] = commandResponse{out: planListJSON(maxItems + 1)}
	state := readState(t, scriptedRunner(responses))

	if len(state.UpgradePlans) != maxItems {
		t.Fatalf("upgradePlans = %d, want capped at %d", len(state.UpgradePlans), maxItems)
	}
	if state.UpgradePlans[0].Name != "p-000" {
		t.Errorf("truncation must keep the sorted prefix: first = %q", state.UpgradePlans[0].Name)
	}
	found := false
	for _, warning := range state.Warnings {
		if strings.Contains(warning, "plans: truncated") && strings.Contains(warning, "501") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want a plans truncation warning", state.Warnings)
	}
}

// TestReadPlansAloneIsNotHealthy documents the final check: plans are
// supplementary, so a payload where only they succeeded is still an error.
func TestReadPlansAloneIsNotHealthy(t *testing.T) {
	responses := map[string]commandResponse{
		cmdVersion.String():        {err: errors.New("connection refused")},
		cmdNodes.String():          {err: errors.New("connection refused")},
		cmdWorkloads.String():      {err: errors.New("connection refused")},
		cmdPlans.String():          {out: plansFixture},
		cmdCurrentContext.String(): {out: ""},
	}
	if got, err := New().Read(context.Background(), scriptedRunner(responses), linuxFacts()); err == nil {
		t.Fatalf("Read = %+v, want an error when only plans yielded data", got)
	}
}

func TestParseServerVersionFallbacks(t *testing.T) {
	if got, err := parseServerVersion(`{"serverVersion":{"major":"1","minor":"28"}}`); err != nil || got != "1.28" {
		t.Errorf("major/minor fallback = %q, %v", got, err)
	}
	if _, err := parseServerVersion(`{}`); err == nil {
		t.Error("missing server version must be an error")
	}
	if _, err := parseServerVersion(`not json`); err == nil {
		t.Error("malformed JSON must be an error")
	}
}
