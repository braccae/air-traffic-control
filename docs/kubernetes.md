# Kubernetes / K3s inventory (`system/kubernetes`)

`system/kubernetes` is a read-only Go plugin that inventories a Kubernetes or
K3s cluster through the portable `kubectl` client running on the managed host.
This first increment reports cluster nodes, workload health and the versions
the cluster runs; it never mutates the cluster.

| Piece | Location |
| --- | --- |
| Plugin | `backend-go/plugins/system/kubernetes/kubernetes.go` |
| Registered as | `system/kubernetes` (`plugin.KindSystem`) |
| Tests | `backend-go/plugins/system/kubernetes/kubernetes_test.go` |

The plugin is blank-imported in `backend-go/plugins/all/all.go`.

---

## 1. What it reads

One `Read` runs four fixed, constant-argv commands (joined with spaces, never
built from host or cluster data):

| Section | Command | Fields |
| --- | --- | --- |
| Server version | `kubectl version -o json` | `serverVersion` (`gitVersion`, falling back to `major.minor`) |
| Nodes | `kubectl get nodes -o json` | name, ready, roles, kubelet version, OS image, container runtime, internal IP, abnormal conditions |
| Workloads | `kubectl get deployments,statefulsets,daemonsets --all-namespaces -o json` | kind, namespace, name, desired/ready/available replicas |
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
- Nodes are sorted by name and workloads by `(kind, namespace, name)`, so the
  output never depends on map iteration order.
- Each section is parsed independently. A command that fails or returns
  malformed JSON is skipped with one warning carrying the real error text, and
  the other sections are kept. If no section yields data, `Read` returns an
  error instead of an empty "healthy" payload, and context cancellation always
  returns the context error.
- Nodes and workloads are each capped at 500 entries with a truncation warning,
  so a very large cluster cannot blow up the payload.

---

## 2. kubectl and kubeconfig expectations

The plugin runs the plain `kubectl` binary in the same non-interactive session
as the rest of the host commands, so it inherits that user's environment:

- **Kubernetes**: `kubectl` on `PATH`, with a kubeconfig at `$KUBECONFIG` or
  `~/.kube/config` that points at the cluster and grants read access to nodes,
  deployments, statefulsets, daemonsets and version.
- **K3s**: K3s ships the same client as `k3s kubectl`. Either make `kubectl`
  available (K3s normally installs a `kubectl` symlink) or point
  `KUBECONFIG` at `/etc/rancher/k3s/k3s.yaml` (world-readable copy or a
  user-scoped copy, since the original is root-only).
- **Permissions**: a ServiceAccount or user with `get`/`list` on nodes and the
  three workload kinds is enough. Nothing needs write access.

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

## 4. Read-only scope

This increment implements only `plugin.Plugin`, `plugin.Reader` and
`newapi.DataCollectionPlugin`. It declares **no actions and no Ansible task
modules**, and it only runs `version`, `get` and `config current-context`.
Nothing in this package can `apply`, `delete`, `scale`, `cordon`, `drain` or
otherwise mutate the cluster.

---

## 5. Planned follow-ups

- API aggregation (`GET /api/kubernetes`) and a frontend view under
  Datacenter Settings.
- Multi-cluster / kubeconfig selection (per-node overrides).
- K3s upgrade plan based on `system-upgrade-controller` `Plan` resources.
- Mutations (cordon, drain, scale) only behind an approval gate with the
  Ansible mutation queue.

---

## 6. Tests

Offline only, with a fake runner (no host, no cluster, no `kubectl`):

```bash
cd backend-go && go test -race -count=1 -cover ./plugins/system/kubernetes/
```

The tests cover positive and negative probes (nil runner, missing kubectl,
unreachable cluster), the happy path with deterministic sorting, nodes without
a `Ready` condition, role extraction from labels, malformed JSON in one
section, one failing command, every command failing, empty output, context
cancellation (before and during a read), and the 500-entry truncation caps.
