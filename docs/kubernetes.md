# Kubernetes / K3s inventory (`system/kubernetes`)

`system/kubernetes` is a Go plugin that inventories a Kubernetes or K3s
cluster through the portable `kubectl` client running on the managed host, and
declares exactly four gated actions (`cordon`, `uncordon`, `drain` and
`scale`). The read path only reports cluster nodes, workload health and the versions the
cluster runs; the actions only compile a declarative task that the operator
stages and runs through the mutation queue after confirming it (section 4).

| Piece | Location |
| --- | --- |
| Plugin | `backend-go/plugins/system/kubernetes/kubernetes.go` |
| Registered as | `system/kubernetes` (`plugin.KindSystem`) |
| Read tests | `backend-go/plugins/system/kubernetes/kubernetes_test.go` |
| Action tests | `backend-go/plugins/system/kubernetes/kubernetes_actions_test.go` |

The plugin is blank-imported in `backend-go/plugins/all/all.go`.

---

## 1. What it reads

One `Read` runs five fixed, constant-argv commands (joined with spaces, never
built from host or cluster data):

| Section | Command | Fields |
| --- | --- | --- |
| Server version | `kubectl version -o json` | `serverVersion` (`gitVersion`, falling back to `major.minor`) |
| Nodes | `kubectl get nodes -o json` | name, ready, roles, kubelet version, OS image, container runtime, internal IP, abnormal conditions |
| Workloads | `kubectl get deployments,statefulsets,daemonsets --all-namespaces -o json` | kind, namespace, name, desired/ready/available replicas |
| Upgrade plans | `kubectl get plans -A -o json` | name, namespace, concurrency, target version, latest version/hash, complete/progressing, service account |
| Context | `kubectl config current-context` | active kubeconfig context (empty when unavailable) |

The payload is a JSON-serializable `State`:

```json
{
  "serverVersion": "v1.29.4+k3s1",
  "context": "k3s-default",
  "nodes": [
    {
      "name": "worker-a",
      "ready": true,
      "roles": ["worker"],
      "kubeletVersion": "v1.29.4+k3s1",
      "osImage": "Debian GNU/Linux 12",
      "containerRuntime": "containerd://1.7.13-k3s1",
      "internalIP": "192.0.2.12",
      "conditions": ["MemoryPressure"]
    }
  ],
  "workloads": [
    { "kind": "Deployment", "namespace": "apps", "name": "web", "desired": 3, "ready": 2, "available": 2 }
  ],
  "upgradePlans": [
    { "name": "k3s-server", "namespace": "system-upgrade", "concurrency": 1, "version": "v1.30.1+k3s1", "latestVersion": "v1.29.4+k3s1", "complete": false, "progressing": true }
  ]
}
```

Parsing rules:

- **Ready** is true only when the `Ready` condition status is `True`. A node
  with no `Ready` condition, or with `Ready: Unknown`, is reported as not
  ready.
- **Roles** come from the `node-role.kubernetes.io/*` labels and are sorted.
- **Conditions** lists the other conditions whose status is `True` (for
  example `MemoryPressure`, `DiskPressure`, `KernelDeadlock`) and is sorted;
  a healthy node has none.
- **Workloads**: Deployments and StatefulSets use `spec.replicas` (default 1)
  with `readyReplicas`/`availableReplicas`; DaemonSets use
  `desiredNumberScheduled`, `numberReady` and `numberAvailable`.
- **Upgrade plans** are the `system-upgrade-controller`
  `plans.upgrade.cattle.io` resources: `concurrency` defaults to 1 when absent
  or below 1, and `complete`/`progressing` are true when the matching
  condition's status is `True`. An item without a name is skipped, a missing
  namespace is `""`, and a single malformed item is skipped instead of
  discarding the list. The CRD is optional: on a cluster without
  `system-upgrade-controller` the command fails and is reported as a warning
  while every other section is kept.
- Nodes are sorted by name, workloads by `(kind, namespace, name)` and plans
  by `(namespace, name)`, so the output never depends on map iteration order.
- Each section is parsed independently. A command that fails or returns
  malformed JSON is skipped with one warning carrying the real error text, and
  the other sections are kept. If no section yields data, `Read` returns an
  error instead of an empty "healthy" payload, and context cancellation always
  returns the context error. Plans are supplementary: a payload where only
  they succeeded is still an error.
- Nodes, workloads and plans are each capped at 500 entries with a truncation
  warning, so a very large cluster cannot blow up the payload.

---

## 2. kubectl and kubeconfig expectations

The plugin runs the plain `kubectl` binary in the same non-interactive session
as the rest of the host commands, so it inherits that user's environment:

- **Kubernetes**: `kubectl` on `PATH`, with a kubeconfig at `$KUBECONFIG` or
  `~/.kube/config` that points at the cluster and grants read access to nodes,
  deployments, statefulsets, daemonsets, plans (when the CRD exists) and
  version.
- **K3s**: K3s ships the same client as `k3s kubectl`. Either make `kubectl`
  available (K3s normally installs a `kubectl` symlink) or point
  `KUBECONFIG` at `/etc/rancher/k3s/k3s.yaml` (world-readable copy or a
  user-scoped copy, since the original is root-only).
- **Permissions**: a ServiceAccount or user with `get`/`list` on nodes and the
  three workload kinds is enough for the read path. The `cordon`/`uncordon`
  actions additionally need `patch` on nodes. `drain` also needs `list`/`delete`
  on pods plus `create` on pods/evictions, because it evicts the node's pods.
  `scale` needs `patch` on `deployments` and `statefulsets` (apps group) in the
  target namespaces.

`Requirements()` declares no host package and no Ansible Galaxy collection:
`kubectl` installation varies by distribution (and K3s provides it through the
`k3s` binary), so it is documented here instead of guessed per package manager.

---

## 3. Detection

`Probe`:

1. Returns `OFFLINE` when the runner is nil (it never panics).
2. Runs `command -v kubectl`; a missing binary reports `UNAVAILABLE` with
   "kubectl not found on host".
3. Runs `kubectl version -o json` with the caller's context (no extra timeout
   is added here). A reachable cluster reports `ONLINE` with the kubectl path
   as details; an unreachable cluster or missing kubeconfig reports
   `UNAVAILABLE` with the real reason.

`Probe` never returns an error and never fabricates a detection.

---

## 4. Actions (gated mutations)

The read path is unchanged and still read-only: `Read`, `Probe` and the
aggregation API only run `version`, `get` and `config current-context`. The
plugin additionally implements `newapi.ManagementPlugin` with **exactly four**
actions:

| Action | Label | Confirmation prompt |
| --- | --- | --- |
| `cordon` | Cordon Node | Cordon this node? New pods will no longer be scheduled on it. |
| `uncordon` | Uncordon Node | Uncordon this node? New pods may be scheduled on it again. |
| `drain` | Drain Node | Drain this node? Its pods will be evicted and rescheduled elsewhere; the node stays unschedulable until uncordoned. |
| `scale` | Scale Workload | Scale this workload? Every pod above the new replica count is stopped immediately; scaling to zero stops all of them. |

The node actions are `maintenance`; `scale` is `configuration`. All four are
marked dangerous (they mutate cluster state, so the UI confirmation is the
gate) and invalidate the `system` cache. `cordon`, `uncordon` and `scale` are
idempotent (the replica count is declarative desired state); `drain` is not
idempotent (a second run can evict more pods). No other mutation exists: the
plugin declares no `delete`, `apply` or upgrade action. `cordon`/`uncordon`
never evict pods; `drain` and a scale-down do, which is exactly why they are
dangerous and operator-confirmed.

### Node name validation

The `node` option must be a Go string holding a valid Kubernetes node name, a
DNS-1123 subdomain: lowercase alphanumerics, `-` and `.`, at most 253
characters, every dot-separated label non-empty and starting and ending with an
alphanumeric. `ValidateAction` checks the required field, the Go type and this
rule before anything is compiled, which is what keeps `--all`,
`; rm -rf /`, `$(id)`, backticks and spaces out of the argv. Anything else is
rejected with an error naming the rule.

### Drain options

`drain` declares three optional flags next to the required `node`:

| Option | Type | Default | Meaning |
| --- | --- | --- | --- |
| `deleteEmptyDirData` | `bool` | `false` | Delete pods whose only storage is emptyDir (passes `--delete-emptydir-data`) |
| `force` | `bool` | `false` | Continue even when a pod is not managed by a controller (passes `--force`) |
| `timeoutSeconds` | `int` | `300` | Seconds before the drain gives up, 30-1800 |

`ValidateAction` checks the node name exactly as for cordon/uncordon (the same
DNS-1123 rule and error text) and then: the two booleans must be Go `bool`
values (a string such as `"true"`, a number, or `nil` is rejected), and
`timeoutSeconds` must be a whole number in `[30, 1800]` - `int`, `int64` and an
integral `float64` are accepted (JSON numbers decode to `float64`), while a
string, a bool, `nil`, a fractional value (`30.5`) and out-of-range values
(`29`, `1801`) are rejected with an error naming the option and its range.

### Scale options

`scale` sets a Deployment's or StatefulSet's desired replica count:

| Option | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `kind` | `select` | no | `deployment` | Workload kind to scale: `deployment` or `statefulset` |
| `namespace` | `string` | yes | - | Kubernetes namespace (DNS-1123 label) |
| `name` | `string` | yes | - | Workload name (DNS-1123 subdomain) |
| `replicas` | `int` | yes | - | Desired replica count, 0-1000 |

`ValidateAction` requires `namespace`, `name` and `replicas`, then checks:
`kind`, when present, is a Go string from the declared enum; `namespace` is a
DNS-1123 label (1-63 lowercase alphanumerics or `-`, starting and ending with an
alphanumeric, no dot); `name` is a DNS-1123 subdomain, the same rule as a node
name; and `replicas` is a whole number in `[0, 1000]` (`int`, `int64` and an
integral `float64` are accepted; a string, bool, `nil`, fractional or
out-of-range value is rejected with an error naming the option and its range).

### Compiled task

`Compile` re-runs `ValidateAction` and returns exactly one step:

| Field | Value |
| --- | --- |
| Module | `ansible.builtin.command` (never `ansible.builtin.shell`) |
| Params | `argv: ["kubectl", "<cordon or uncordon>", "<node>"]` for cordon/uncordon; drain and scale argv below |
| Become | unset (inherits the play setting) |
| Task name | `Cordon Kubernetes node <node>` / `Uncordon Kubernetes node <node>` / `Drain Kubernetes node <node>` / `Scale Kubernetes <kind> <namespace>/<name>` |

For `drain` the single step is named `kubectl drain <node>` and its argv is
`["kubectl", "drain", "<node>", "--ignore-daemonsets", "--timeout=<N>s"]`,
followed by `--delete-emptydir-data` when `deleteEmptyDirData` is true and then
`--force` when `force` is true (a fixed order). `--ignore-daemonsets` is always
present because daemonset pods are node-local and stay. `<N>` is the resolved
integer (default 300) rendered with `strconv.Itoa`: no user string reaches the
timeout.

For `scale` the single step is named `kubectl scale <kind> <name>` and its argv
is `["kubectl", "scale", "<kind>", "<name>", "--replicas=<N>", "--namespace=<namespace>"]`;
`<kind>` defaults to `deployment`, `<N>` is the validated integer rendered with
`strconv.Itoa`, and the flag order is fixed and deterministic.

No other option is interpolated into the argv, so extra options never reach the
command.

### Gating flow

1. The action is compiled to a declarative `TaskSpec` (`ManagementActions` ->
   `Compile`, which validates first).
2. The operator stages it in the mutation queue (`POST /api/queue/task`).
3. The operator confirms and runs it (`POST /api/queue/execute`), one task at a
   time, halting on failure.
4. The API audit log records the calls.

The plugin executes nothing itself: it starts no kubectl process, no SSH
session and no Ansible run. The actions pair with the advisory upgrade plan in
section 5, which remains read-only.

---

## 5. Aggregation API (`GET /api/kubernetes`)

`backend-go/pkg/kubernetesapi` exposes a read-only cross-host overview of the
cached payloads from section 1, so cluster health can be inspected once for the
whole inventory instead of host by host.

| Piece | Location |
| --- | --- |
| API | `backend-go/pkg/kubernetesapi/api.go` |
| Tests | `backend-go/pkg/kubernetesapi/api_test.go` |
| Route | `GET /api/kubernetes` (registered in `backend-go/main.go`) |

It reads **only** existing state through `hostcache`: the `hosts` table
(`GetAllHosts`) and `host_section_cache` rows with `section = kubernetes`
(`GetHostSection`). It never probes a host, runs `kubectl`, opens SSH, executes
a shell command or mutates a cluster. The handler bounds the request with a
10 second context and checks it around every store call.

Response shape:

```json
{
  "success": true,
  "hosts": [
    {
      "hostId": "node-a",
      "hostname": "alpha",
      "datacenter": "dc-1",
      "serverVersion": "v1.29.4+k3s1",
      "context": "k3s-default",
      "nodes": [
        { "name": "worker-a", "ready": true, "roles": ["worker"], "kubeletVersion": "v1.29.4+k3s1", "internalIP": "192.0.2.12" }
      ],
      "workloads": [
        { "kind": "Deployment", "namespace": "apps", "name": "web", "desired": 3, "ready": 2, "available": 2 }
      ],
      "upgradePlans": [
        { "name": "k3s-server", "namespace": "system-upgrade", "concurrency": 1, "version": "v1.30.1+k3s1", "latestVersion": "v1.29.4+k3s1", "complete": false, "progressing": true }
      ],
      "upgrade": { "targetVersion": "v1.30.1+k3s1", "targetSource": "plan", "nodesTotal": 1, "nodesCurrent": 0, "nodesBehind": 1, "nodesAhead": 0, "nodesUnknown": 0, "outdated": true, "plan": [{ "order": 1, "node": "worker-a", "role": "worker", "from": "v1.29.4+k3s1", "to": "v1.30.1+k3s1", "ready": true }] },
      "warnings": ["workloads: invalid character 'o' in literal null"]
    }
  ],
  "totals": {
    "hosts": 1,
    "hostsWithCluster": 1,
    "nodes": 1,
    "nodesReady": 1,
    "nodesOutdated": 1,
    "workloads": 1,
    "workloadsReady": 0,
    "workloadsUnavailable": 1,
    "upgradePlans": 1
  },
  "warnings": []
}
```

Parsing and aggregation rules:

- **Cached-only, tolerant decode.** Each section is decoded into local structs
  owned by the API (not the plugin package), so unknown fields are ignored and
  the API keeps working when the plugin payload evolves.
- **Per-host isolation.** A host with no cached section is skipped silently. A
  malformed section becomes a per-host `warnings` entry with empty cluster
  fields; a partial section keeps the fields that did parse (for example nodes
  survive when only the workloads list is malformed). Neither can turn the
  whole response into an error.
- **Totals.** `hosts` counts the hosts listed in the response (those with a
  cached section, even a malformed one) and `hostsWithCluster` the subset that
  yielded usable cluster data. `nodes`/`nodesReady` count node entries,
  `workloads`/`workloadsReady` count workload entries whose ready replicas
  cover the desired ones, `workloadsUnavailable` sums the missing available
  replicas (`max(desired - available, 0)`) and `upgradePlans` counts the
  cached `system-upgrade-controller` plans.
- **Upgrade plans.** `hosts[].upgradePlans` is decoded into the API's own
  `UpgradePlan` type (nameless entries dropped, concurrency at least 1, sorted
  by `(namespace, name)`); an absent key is an empty slice, a wrong-typed one a
  per-host warning, never a failed snapshot.
- **Deterministic output.** Hosts are sorted by hostname (case-insensitive)
  then host id, nodes by name and workloads by `(kind, namespace, name)`; no
  map iteration reaches the JSON, so the same cache contents produce
  byte-identical responses.
- **Errors.** A store failure returns `500` with a JSON
  `{success:false, error}` body; a non-`GET` request returns `405`.

### Upgrade state

Each host carries an `upgrade` object computed purely from the cached
`serverVersion` and every node's `kubeletVersion` - no new probe, no `kubectl`,
no SSH, no mutation:

- **Tolerant version parsing.** A leading `v` is optional, `major.minor` counts
  as `major.minor.0`, and the `+k3s1` build flavor and `-rc1` prerelease
  suffixes are split off before the numeric comparison. The flavor never
  affects ordering and a release sorts after its prereleases; an empty or
  non-numeric version is reported as unknown, never guessed and never a panic.
- **Target and source.** The target is the highest parseable
  `system-upgrade-controller` Plan `spec.version` (the intended upgrade) when
  any Plan carries one, and `targetSource` is `"plan"`; otherwise it is the
  highest version observed in the cluster (server and nodes) and
  `targetSource` is `"observed"`. `latestVersion` is display-only and never
  used. The target is rendered normalized as `vX.Y.Z[-pre][+flavor]`; with
  nothing parseable it is empty, `targetSource` is omitted and the whole state
  stays zero with `outdated: false`.
- **Per-node counters.** `nodesCurrent` equals the target, `nodesBehind` is
  lower, `nodesAhead` is higher (a skew note: the node is already newer than
  the Plan intends), `nodesUnknown` could not be parsed and `outdated` is true
  only when a node is behind or unknown.
- **Plan.** One step per node that needs action: behind the target or with an
  unparseable version (`from` is the normalized version, or the raw text when
  unknown; `to` is the target), with `ready` copied from the node. A node ahead
  of the target gets no step, so the plan never renders a downgrade row. Steps
  are ordered control plane first (sorted by node name), then workers, then
  unknown roles, with a dense 1-based `order` - the documented K3s upgrade
  order encoding "one node at a time". It is advisory only: no drain, reboot
  or upgrade command, and nothing here touches a cluster (cordon/uncordon/drain/scale
  are separate gated actions, section 4).
- **Totals.** `totals.nodesOutdated` sums the behind and unknown nodes across
  all hosts; an ahead node is excluded.

---

## 6. Datacenter view

`src/components/KubernetesView.tsx` is the datacenter-level page for the API
above, reachable from **Datacenter Settings → System & Clock → Kubernetes /
K3s** (`#/datacenter/settings/system/kubernetes`).

- **Summary cards:** hosts reporting (with the cached host count),
  nodes, nodes ready, nodes outdated, workloads, workloads ready,
  unavailable replicas and upgrade plans.
- **Per-host cards:** server version and context, one row per node (name,
  ready badge, roles, kubelet version, internal IP, abnormal conditions) and one
  row per workload (kind, namespace, name, desired/ready/available with a
  `Degraded` badge when `ready < desired`). An upgrade block sits between the
  node and workload tables (see below).
- **Filters:** free text across hosts, nodes, namespaces, workloads, versions
  and warnings, plus a "Not ready only" toggle (not-ready node, degraded
  workload or host warning) and - when the overview has more than one cluster -
  a multi-select strip with one chip per cluster (host count) and an "All"
  action. Chips toggle one cluster, every cluster is selected by default, and
  the summary cards follow the selected set while the footer still reports the
  full host count. When the selection and query hide everything, a button
  clears both.
- **Cluster identity:** `clusterKey(host)` groups hosts by kubeconfig context,
  falling back to hostname and then host id, so hosts that share a context are
  treated as one cluster.
- **States:** loading, error, empty (no cached cluster) and no-match are
  distinct.
- **SSR-safe:** the fetch happens in an effect and the presentational
  `KubernetesOverview` plus the pure `parseKubernetesResponse`,
  `computeKubernetesTotals`, `clusterKey` and `filterKubernetesHosts` helpers
  are exported for tests that render with `renderToString` and never touch
  `window`/`document`.

### Upgrade state and plan

Each host card renders the `upgrade` object from section 5; every field is
normalized by the tolerant `parseKubernetesUpgrade` parser, so an older daemon
or a malformed entry cannot break the view:

- **Target.** `targetVersion` is the highest cached Plan version when one
  parsed (the intended upgrade), else the highest observed version in the
  cluster (server and nodes). `targetSource` says which: when it is `plan` the
  target chip carries a small "from upgrade plan" hint; `observed` adds
  nothing. The target is unset when nothing parsed, and then the card shows
  "No upgrade assessment (no parseable version)." instead of numbers.
- **Counters.** `nodesTotal`, `nodesCurrent` (equal to the target),
  `nodesBehind`, `nodesAhead` and `nodesUnknown` are shown as small chips;
  `outdated` (a node behind or unknown - an ahead node is a skew note, not
  outdated) drives the `Outdated` badge.
- **Plan.** `Upgrade plan (advisory)` lists one row per step that needs action
  (`order`, node, role, from, to, ready), ordered by the daemon: control plane
  first, then workers, then unknown roles. A node ahead of the target has no
  row, so no downgrade step is shown. The view only displays that order; it
  never renumbers or reorders the entries beyond sorting by `order` for safety.

The plan is advisory and read-only: it carries no drain, reboot or upgrade
command. The view stages cordon, uncordon, drain and scale tasks (see "Node
actions from the view" and "Workload scale from the view" below) and nothing
else.

### Upgrade plans

When a host has cached `system-upgrade-controller` plans, its card renders an
`Upgrade plans` block: one row per plan with `namespace/name`,
`version → latestVersion` (or the one value that exists), `×concurrency`, a
`Complete` or `Progressing` badge and the service account when set. The rows
are normalized by `parseKubernetesUpgradePlan` and sorted by
`(namespace, name)`, and the summary's `Upgrade plans` counter totals them -
the block is read-only and offers no apply, pause or resume action.

The view never executes a cluster action: it displays cached state and, at
most, stages a cordon, uncordon, drain or scale task for the operator to run.

### Node actions from the view

Each node row has a `Cordon`, an `Uncordon` and a `Drain` button. They compile the action through
`POST /api/nodes/<nodeId>/plugins/system/kubernetes/actions/<action>` with
`{"options":{"node":"<cluster node>"}}` and stage the returned task in the mutation queue
(`POST /api/queue/task`) on the host that runs `kubectl`.

- Nothing runs from the view: the operator confirms and executes the task in the Global Tasks
  drawer (`POST /api/queue/execute`).
- Staging and execution are recorded by the queue and the API audit log.
- The host is resolved by exact id match against `GET /api/nodes`; a host missing from that
  list cannot stage, and its buttons render disabled with a hint.
- The cluster node name is sent as-is: the daemon validates it as a DNS-1123 subdomain, so the
  client does not duplicate that rule.
- `Drain` sends only the node name: the daemon applies its documented defaults
  (`--ignore-daemonsets`, a 300 second timeout). The view never passes `--force` or
  `--delete-emptydir-data`; an operator who needs either stages the task through the API.

### Workload scale from the view

Each workload row has an `Actions` cell. For a Deployment or StatefulSet it holds a replica
input seeded from the workload's desired count and a `Scale` button; a DaemonSet (or any other
kind) gets a disabled button with a hint instead, because the scale action only accepts
`deployment` and `statefulset`.

- `Scale` parses the input first: only whole numbers from 0 to 1000 are accepted, and an
  invalid value keeps the button disabled with a hint, so no request is made. The daemon
  validates the value again.
- The button stages `{"options":{"kind","namespace","name","replicas"}}` through the same
  compile endpoint and mutation queue as the node actions. Nothing runs until the operator
  executes the task in the Global Tasks drawer, and both staging and execution are recorded by
  the queue and the API audit log.
- The host must be present in `GET /api/nodes`; otherwise the input and the button are
  disabled with a hint.
- The row's result notice is rendered under the workload table.

---

## 7. Planned follow-ups

- Per-node kubeconfig overrides (the cluster selector groups by the active
  context, it does not switch contexts per host).
- Live cluster queries from the UI (the current view is cached-only).

---

## 8. Tests

Offline only, with a fake runner (no host, no cluster, no `kubectl`):

```bash
cd backend-go && go test -race -count=1 -cover ./plugins/system/kubernetes/
```

The tests cover positive and negative probes (nil runner, missing kubectl,
unreachable cluster), the happy path with deterministic sorting, nodes without
a `Ready` condition, role extraction from labels, malformed JSON in one
section, one failing command, every command failing, empty output, context
cancellation (before, during and after each section), upgrade plan parsing
(sorting, default concurrency, condition mapping, malformed items), the
optional Plan CRD failure and the 500-entry truncation caps.

The action tests (`kubernetes_actions_test.go`) cover the four declared specs
and their metadata (drain's and scale's option schemas, defaults, enum and
non-idempotency), the accepted node names (`worker-1`, `node1.k3s.local`, a
253-character name), the rejected ones (empty, missing, nil, int, uppercase,
space, `; rm -rf /`, `$(id)`, backticks, `--all`, `-node`, `node-`, `a/b`, `..`,
254 characters, newline), drain's and scale's accepted option types (`bool`,
`int`, `int64`, integral `float64`) and every rejection class (bad bool flag,
timeout or replicas type/range, bad namespace label, bad workload name, unknown
or non-string kind), the exact argv for cordon/uncordon, drain and scale
(defaults, conditional drain flags, kind default and determinism), the DNS-1123
subdomain and namespace label edge cases, the zero `TaskSpec` on invalid input,
extra options never reaching the argv and no compiled step using a shell.

The aggregation API is tested over a seeded SQLite store in a temp directory
(empty store, sorted healthy hosts, malformed and partial sections, a host
without a section, upgrade plans surfaced in the host and totals, an absent or
malformed `upgradePlans` key, 405/500 paths and byte-identical repeated
responses):

```bash
cd backend-go && go test -race -count=1 -cover ./pkg/kubernetesapi/
```

The datacenter view is tested with `renderToString` fixtures (loading shell,
full overview, empty, error, no-match, partial host, node and workload action
controls and notices, and the parser/filter helpers), and the action helpers
with injected compile/stage fakes:

```bash
node --import tsx --test src/utils/kubernetesNodeActions.test.ts src/utils/kubernetesWorkloadActions.test.ts src/components/KubernetesView.test.tsx
```
