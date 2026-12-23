import React, { useEffect, useMemo, useState } from 'react';
import type { NodeItem } from '../types/index.ts';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import {
  KUBERNETES_NODE_ACTIONS,
  findNodeForHost,
  kubernetesNodeActionTitle,
  stageKubernetesNodeAction,
  type KubernetesNodeAction,
} from '../utils/kubernetesNodeActions.ts';
import {
  kubernetesScaleActionTitle,
  parseReplicaInput,
  scalableWorkloadKind,
  stageKubernetesWorkloadScale,
} from '../utils/kubernetesWorkloadActions.ts';

/**
 * Cross-host Kubernetes / K3s overview as returned by `GET /api/kubernetes`.
 *
 * The daemon aggregates the cached `kubernetes` section of every host and
 * never probes a cluster for this view. Every field is optional on the wire
 * except the identifying ones, because an older daemon may not send newer
 * fields yet; {@link parseKubernetesResponse} normalizes them.
 */
export interface KubernetesNode {
  name: string;
  ready: boolean;
  roles: string[];
  kubeletVersion?: string;
  osImage?: string;
  containerRuntime?: string;
  internalIP?: string;
  conditions: string[];
}

export interface KubernetesWorkload {
  kind: string;
  namespace: string;
  name: string;
  desired: number;
  ready: number;
  available: number;
}

/** One advisory step of the ordered upgrade plan (no drain, cordon or reboot command). */
export interface KubernetesUpgradeStep {
  order: number;
  node: string;
  role: string;
  from: string;
  to: string;
  ready: boolean;
}

/**
 * One cached `system-upgrade-controller` Plan (`plans.upgrade.cattle.io`):
 * the versions and concurrency the upgrade controller is configured with and
 * whether its rollout is complete or progressing. Read-only: it carries no
 * command to apply, pause or resume an upgrade.
 */
export interface KubernetesUpgradePlan {
  name: string;
  namespace: string;
  concurrency: number;
  version?: string;
  latestVersion?: string;
  latestHash?: string;
  complete: boolean;
  progressing: boolean;
  serviceAccountName?: string;
}

/**
 * Read-only upgrade assessment of one host's cluster, computed by the daemon
 * from the cached server and kubelet versions. It is advisory: the plan only
 * orders the work.
 */
export interface KubernetesUpgradeState {
  targetVersion?: string;
  /** Where the target came from: a cached upgrade Plan or the observed cluster. */
  targetSource?: 'plan' | 'observed';
  nodesTotal: number;
  nodesCurrent: number;
  nodesBehind: number;
  nodesAhead: number;
  nodesUnknown: number;
  outdated: boolean;
  plan: KubernetesUpgradeStep[];
}

export interface KubernetesHost {
  hostId: string;
  hostname: string;
  datacenter?: string;
  serverVersion?: string;
  context?: string;
  nodes: KubernetesNode[];
  workloads: KubernetesWorkload[];
  upgradePlans: KubernetesUpgradePlan[];
  upgrade: KubernetesUpgradeState;
  warnings: string[];
}

export interface KubernetesTotals {
  hosts: number;
  hostsWithCluster: number;
  nodes: number;
  nodesReady: number;
  nodesOutdated: number;
  workloads: number;
  workloadsReady: number;
  workloadsUnavailable: number;
  upgradePlans: number;
}

export interface KubernetesData {
  hosts: KubernetesHost[];
  totals: KubernetesTotals;
  warnings: string[];
}

export const EMPTY_KUBERNETES_UPGRADE: KubernetesUpgradeState = {
  nodesTotal: 0,
  nodesCurrent: 0,
  nodesBehind: 0,
  nodesAhead: 0,
  nodesUnknown: 0,
  outdated: false,
  plan: [],
};

export const EMPTY_KUBERNETES_TOTALS: KubernetesTotals = {
  hosts: 0,
  hostsWithCluster: 0,
  nodes: 0,
  nodesReady: 0,
  nodesOutdated: 0,
  workloads: 0,
  workloadsReady: 0,
  workloadsUnavailable: 0,
  upgradePlans: 0,
};

export const EMPTY_KUBERNETES_DATA: KubernetesData = {
  hosts: [],
  totals: EMPTY_KUBERNETES_TOTALS,
  warnings: [],
};

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

function toNumber(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) return Math.max(0, value);
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) {
    return Math.max(0, Number(value));
  }
  return 0;
}

function toBoolean(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'string') return value.trim().toLowerCase() === 'true';
  return false;
}

function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((entry): entry is string => typeof entry === 'string')
    .map(entry => entry.trim())
    .filter(Boolean);
}

/** Tolerant parser for one cluster node. Nodes without a name are dropped. */
export function parseKubernetesNode(raw: unknown): KubernetesNode | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;
  return {
    name,
    ready: toBoolean(obj.ready),
    roles: toStringList(obj.roles),
    kubeletVersion: toText(obj.kubeletVersion) || undefined,
    osImage: toText(obj.osImage) || undefined,
    containerRuntime: toText(obj.containerRuntime) || undefined,
    internalIP: toText(obj.internalIP) || undefined,
    conditions: toStringList(obj.conditions),
  };
}

/** Tolerant parser for one workload. Workloads without a name are dropped. */
export function parseKubernetesWorkload(raw: unknown): KubernetesWorkload | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;
  return {
    kind: toText(obj.kind),
    namespace: toText(obj.namespace),
    name,
    desired: toNumber(obj.desired),
    ready: toNumber(obj.ready),
    available: toNumber(obj.available),
  };
}

/**
 * Tolerant parser for one `system-upgrade-controller` Plan. Never throws:
 * entries without a name are dropped, and `concurrency` falls back to 1
 * because the daemon guarantees at least one node at a time.
 */
export function parseKubernetesUpgradePlan(raw: unknown): KubernetesUpgradePlan | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;
  return {
    name,
    namespace: toText(obj.namespace),
    concurrency: toNumber(obj.concurrency) || 1,
    version: toText(obj.version) || undefined,
    latestVersion: toText(obj.latestVersion) || undefined,
    latestHash: toText(obj.latestHash) || undefined,
    complete: toBoolean(obj.complete),
    progressing: toBoolean(obj.progressing),
    serviceAccountName: toText(obj.serviceAccountName) || undefined,
  };
}

/**
 * Tolerant parser for one host's upgrade assessment. Never throws: absent or
 * malformed input collapses to {@link EMPTY_KUBERNETES_UPGRADE}. Plan entries
 * without a node name are dropped and the rest are sorted by `order` then node;
 * their order numbers are kept exactly as sent (never renumbered).
 */
export function parseKubernetesUpgrade(raw: unknown): KubernetesUpgradeState {
  const obj = asRecord(raw);

  const plan: KubernetesUpgradeStep[] = [];
  if (Array.isArray(obj.plan)) {
    for (const entry of obj.plan) {
      const step = asRecord(entry);
      const node = toText(step.node);
      if (!node) continue;
      plan.push({
        order: toNumber(step.order),
        node,
        role: toText(step.role),
        from: toText(step.from),
        to: toText(step.to),
        ready: toBoolean(step.ready),
      });
    }
  }
  plan.sort((a, b) => a.order - b.order || a.node.localeCompare(b.node));

  // Unknown target sources are dropped rather than trusted, so an older or
  // newer daemon cannot make the view render a hint it does not understand.
  const targetSource = toText(obj.targetSource);
  const source = targetSource === 'plan' || targetSource === 'observed' ? targetSource : undefined;

  return {
    targetVersion: toText(obj.targetVersion) || undefined,
    targetSource: source,
    nodesTotal: toNumber(obj.nodesTotal),
    nodesCurrent: toNumber(obj.nodesCurrent),
    nodesBehind: toNumber(obj.nodesBehind),
    nodesAhead: toNumber(obj.nodesAhead),
    nodesUnknown: toNumber(obj.nodesUnknown),
    outdated: toBoolean(obj.outdated),
    plan,
  };
}

/**
 * Tolerant parser for one host entry. Hosts without any identity are dropped;
 * a hostname falls back to the host id so a card is never nameless.
 */
export function parseKubernetesHost(raw: unknown): KubernetesHost | null {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const hostname = toText(obj.hostname) || hostId;
  if (!hostId && !hostname) return null;

  const nodes = Array.isArray(obj.nodes)
    ? obj.nodes.map(parseKubernetesNode).filter((n): n is KubernetesNode => n !== null)
    : [];
  nodes.sort((a, b) => a.name.localeCompare(b.name));

  const workloads = Array.isArray(obj.workloads)
    ? obj.workloads.map(parseKubernetesWorkload).filter((w): w is KubernetesWorkload => w !== null)
    : [];
  workloads.sort(
    (a, b) => a.kind.localeCompare(b.kind) || a.namespace.localeCompare(b.namespace) || a.name.localeCompare(b.name),
  );

  const upgradePlans = Array.isArray(obj.upgradePlans)
    ? obj.upgradePlans
        .map(parseKubernetesUpgradePlan)
        .filter((p): p is KubernetesUpgradePlan => p !== null)
    : [];
  upgradePlans.sort(
    (a, b) => a.namespace.localeCompare(b.namespace) || a.name.localeCompare(b.name),
  );

  return {
    hostId: hostId || hostname,
    hostname,
    datacenter: toText(obj.datacenter) || undefined,
    serverVersion: toText(obj.serverVersion) || undefined,
    context: toText(obj.context) || undefined,
    nodes,
    workloads,
    upgradePlans,
    upgrade: parseKubernetesUpgrade(obj.upgrade),
    warnings: toStringList(obj.warnings),
  };
}

/** Totals recomputed from the host entries, used when the daemon omits them. */
export function computeKubernetesTotals(hosts: KubernetesHost[]): KubernetesTotals {
  const totals: KubernetesTotals = { ...EMPTY_KUBERNETES_TOTALS, hosts: hosts.length };
  for (const host of hosts) {
    if (
      host.serverVersion ||
      host.context ||
      host.nodes.length > 0 ||
      host.workloads.length > 0 ||
      host.upgradePlans.length > 0
    ) {
      totals.hostsWithCluster += 1;
    }
    totals.nodes += host.nodes.length;
    for (const node of host.nodes) {
      if (node.ready) totals.nodesReady += 1;
    }
    totals.nodesOutdated += host.upgrade.nodesBehind + host.upgrade.nodesUnknown;
    totals.upgradePlans += host.upgradePlans.length;
    totals.workloads += host.workloads.length;
    for (const workload of host.workloads) {
      if (workload.ready >= workload.desired) totals.workloadsReady += 1;
      if (workload.desired > workload.available) {
        totals.workloadsUnavailable += workload.desired - workload.available;
      }
    }
  }
  return totals;
}

/**
 * Tolerant normalizer for the `/api/kubernetes` payload. Never throws: a
 * daemon that is down, returns HTML or omits fields all collapse to an empty
 * overview.
 */
export function parseKubernetesResponse(raw: unknown): KubernetesData {
  const obj = asRecord(raw);

  const hosts = Array.isArray(obj.hosts)
    ? obj.hosts.map(parseKubernetesHost).filter((h): h is KubernetesHost => h !== null)
    : [];
  hosts.sort(
    (a, b) =>
      a.hostname.toLowerCase().localeCompare(b.hostname.toLowerCase()) ||
      a.hostname.localeCompare(b.hostname) ||
      a.hostId.localeCompare(b.hostId),
  );

  const computed = computeKubernetesTotals(hosts);
  const totalsRaw = asRecord(obj.totals);
  const totals: KubernetesTotals = {
    hosts: toNumber(totalsRaw.hosts) || computed.hosts,
    hostsWithCluster: toNumber(totalsRaw.hostsWithCluster) || computed.hostsWithCluster,
    nodes: toNumber(totalsRaw.nodes) || computed.nodes,
    nodesReady: toNumber(totalsRaw.nodesReady) || computed.nodesReady,
    nodesOutdated: toNumber(totalsRaw.nodesOutdated) || computed.nodesOutdated,
    workloads: toNumber(totalsRaw.workloads) || computed.workloads,
    workloadsReady: toNumber(totalsRaw.workloadsReady) || computed.workloadsReady,
    workloadsUnavailable: toNumber(totalsRaw.workloadsUnavailable) || computed.workloadsUnavailable,
    upgradePlans: toNumber(totalsRaw.upgradePlans) || computed.upgradePlans,
  };

  return {
    hosts,
    totals,
    warnings: toStringList(obj.warnings),
  };
}

/** A workload is degraded when fewer replicas are ready than desired. */
export function workloadDegraded(workload: KubernetesWorkload): boolean {
  return workload.ready < workload.desired;
}

/** A node is unhealthy when it is not ready or reports abnormal conditions. */
export function nodeUnhealthy(node: KubernetesNode): boolean {
  return !node.ready || node.conditions.length > 0;
}

/** Whether a host has anything worth flagging (nodes, replicas or warnings). */
export function hostHasIssues(host: KubernetesHost): boolean {
  return (
    host.warnings.length > 0 ||
    host.nodes.some(nodeUnhealthy) ||
    host.workloads.some(workloadDegraded)
  );
}

/**
 * Cluster identity of a host: its kubeconfig context when non-blank, else its
 * hostname, else its host id. Values are trimmed so a whitespace-only context
 * falls through to the next identity instead of grouping hosts under " ".
 */
export function clusterKey(host: KubernetesHost): string {
  const context = (host.context || '').trim();
  if (context) return context;
  const hostname = (host.hostname || '').trim();
  if (hostname) return hostname;
  return host.hostId;
}

export interface KubernetesFilters {
  query?: string;
  /** Keep only hosts with a not-ready node, a degraded workload or a warning. */
  notReadyOnly?: boolean;
  /**
   * Keep only hosts whose {@link clusterKey} is listed. Undefined or empty
   * means every cluster, so callers that do not filter pass nothing.
   */
  selectedClusters?: string[];
}

function hostSearchText(host: KubernetesHost): string {
  const parts: string[] = [
    host.hostname,
    host.hostId,
    host.datacenter || '',
    host.serverVersion || '',
    host.context || '',
    ...host.warnings,
  ];
  for (const node of host.nodes) {
    parts.push(
      node.name,
      node.kubeletVersion || '',
      node.internalIP || '',
      node.osImage || '',
      node.containerRuntime || '',
      ...node.roles,
      ...node.conditions,
    );
  }
  for (const workload of host.workloads) {
    parts.push(workload.kind, workload.namespace, workload.name);
  }
  for (const plan of host.upgradePlans) {
    parts.push(
      plan.namespace,
      plan.name,
      plan.version || '',
      plan.latestVersion || '',
      plan.serviceAccountName || '',
    );
  }
  return parts.join(' ').toLowerCase();
}

/** Pure filter used by the host list. Exported so it is testable without a DOM. */
export function filterKubernetesHosts(
  hosts: KubernetesHost[],
  filters: KubernetesFilters = {},
): KubernetesHost[] {
  const query = (filters.query || '').trim().toLowerCase();
  const selected = new Set(
    (filters.selectedClusters || []).map(key => key.trim()).filter(Boolean),
  );
  return hosts.filter(host => {
    if (selected.size > 0 && !selected.has(clusterKey(host))) return false;
    if (filters.notReadyOnly && !hostHasIssues(host)) return false;
    if (!query) return true;
    return hostSearchText(host).includes(query);
  });
}

const cellDash = <span className="text-[#575a68]">—</span>;

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

const readyBadge = 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30';
const notReadyBadge = 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30';
const warnBadge = 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30';

// Per-action presentation as data, so adding a fourth action is a table entry
// instead of another nested ternary in the row renderer.
const nodeActionLabels: Record<KubernetesNodeAction, string> = {
  cordon: 'Cordon',
  uncordon: 'Uncordon',
  drain: 'Drain',
};

const nodeActionColors: Record<KubernetesNodeAction, string> = {
  cordon: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30 hover:bg-[#3a3422]',
  uncordon: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30 hover:bg-[#223444]',
  drain: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30 hover:bg-[#3a3422]',
};

const workloadActionClass = 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30 hover:bg-[#3a3422]';

const workloadInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-1.5 py-0.5 text-[#dfe1fa] text-[10px] font-mono w-14 focus:border-[#b0c9ff] outline-none disabled:opacity-50 disabled:cursor-not-allowed';

const hostMissingHint = 'Host is not in the node list; cannot stage an action';

/** Why a workload row's scale button is disabled, by cached kind. */
function unsupportedScaleHint(kind: string): string {
  return (kind || '').trim().toLowerCase() === 'daemonset'
    ? 'DaemonSets cannot be scaled'
    : 'This workload kind cannot be scaled';
}

export interface KubernetesNodeActionNoticeState {
  kind: 'ok' | 'err';
  text: string;
}

/**
 * Stable row key for a workload's staging notice: host id plus the workload's
 * cached identity, so two hosts reporting the same workload stay independent.
 */
export function workloadKey(
  host: { hostId: string },
  workload: { kind: string; namespace: string; name: string },
): string {
  return `${host.hostId}:${workload.kind}:${workload.namespace}:${workload.name}`;
}

/**
 * Per-host or per-workload result of a staged action. Small and presentational
 * so an SSR test can assert both kinds with `renderToString` and no DOM.
 */
export const KubernetesNodeActionNotice: React.FC<{
  notice?: KubernetesNodeActionNoticeState;
  testId?: string;
}> = ({ notice, testId = 'kubernetes-node-action-notice' }) => {
  if (!notice) return null;
  return (
    <div
      data-testid={testId}
      data-kind={notice.kind}
      className={`text-[10px] font-mono rounded border px-2 py-1 flex items-center gap-1.5 ${
        notice.kind === 'ok'
          ? 'text-[#8cd6cb] bg-[#1b2a38] border-[#8cd6cb]/30'
          : 'text-[#ffb4ab] bg-[#311c1c] border-[#ffb4ab]/30'
      }`}
    >
      <span className="material-symbols-outlined text-[12px]">
        {notice.kind === 'ok' ? 'check_circle' : 'error'}
      </span>
      <span>{notice.text}</span>
    </div>
  );
};

/**
 * Presentational cross-host overview. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects. `initialQuery`/`initialNotReadyOnly` seed the filter state for deep
 * links and SSR tests; `initialActionNotices` and `initialWorkloadNotices` do
 * the same for the staging notices so both kinds can be asserted without a
 * click.
 */
export const KubernetesOverview: React.FC<{
  data: KubernetesData;
  loading?: boolean;
  error?: string;
  nodes?: NodeItem[];
  initialQuery?: string;
  initialNotReadyOnly?: boolean;
  initialSelectedClusters?: string[];
  initialActionNotices?: Record<string, KubernetesNodeActionNoticeState>;
  initialWorkloadNotices?: Record<string, KubernetesNodeActionNoticeState>;
}> = ({
  data,
  loading = false,
  error = '',
  nodes = [],
  initialQuery = '',
  initialNotReadyOnly = false,
  initialSelectedClusters,
  initialActionNotices,
  initialWorkloadNotices,
}) => {
  const [query, setQuery] = useState(initialQuery);
  const [notReadyOnly, setNotReadyOnly] = useState(initialNotReadyOnly);
  const [selectedClusters, setSelectedClusters] = useState<string[]>(() => initialSelectedClusters ?? []);
  const [actionNotices, setActionNotices] = useState<Record<string, KubernetesNodeActionNoticeState>>(
    () => initialActionNotices ?? {},
  );
  const [workloadNotices, setWorkloadNotices] = useState<Record<string, KubernetesNodeActionNoticeState>>(
    () => initialWorkloadNotices ?? {},
  );
  const [pendingAction, setPendingAction] = useState<{
    hostId: string;
    nodeName: string;
    action: KubernetesNodeAction;
  } | null>(null);
  // Edited replica inputs by workload row key. A row without an entry shows its
  // cached desired count, so a payload arriving after mount still seeds them.
  const [replicaInputs, setReplicaInputs] = useState<Record<string, string>>({});
  const [pendingScale, setPendingScale] = useState<string | null>(null);

  const clusterCounts = new Map<string, number>();
  for (const host of data.hosts) {
    const key = clusterKey(host);
    clusterCounts.set(key, (clusterCounts.get(key) || 0) + 1);
  }
  const clusterKeys = [...clusterCounts.keys()].sort((a, b) => a.localeCompare(b));
  const multiCluster = clusterKeys.length > 1;
  // An empty selection means "all clusters" to the filter, so the chips and the
  // summary read it the same way instead of showing nothing selected.
  const isClusterSelected = (key: string) =>
    selectedClusters.length === 0 || selectedClusters.includes(key);
  const activeClusterKeys = selectedClusters.length === 0 ? clusterKeys : selectedClusters;

  const visible = useMemo(
    () => filterKubernetesHosts(data.hosts, { query, notReadyOnly, selectedClusters }),
    [data.hosts, query, notReadyOnly, selectedClusters],
  );

  const toggleCluster = (key: string) => {
    setSelectedClusters(prev => {
      const base = prev.length === 0 ? clusterKeys : prev;
      const next = base.includes(key) ? base.filter(entry => entry !== key) : [...base, key];
      // Keep at least one cluster selected: an empty selection means "all".
      return next.length > 0 ? next : prev;
    });
  };

  const clearFilters = () => {
    setQuery('');
    setSelectedClusters(clusterKeys);
  };

  // Stages only: nothing runs until the operator executes the task in the
  // Global Tasks drawer. A host missing from the node list cannot stage.
  const stageNodeAction = async (
    host: KubernetesHost,
    clusterNode: string,
    action: KubernetesNodeAction,
  ) => {
    const target = findNodeForHost(nodes, host.hostId);
    if (!target || pendingAction) return;
    setPendingAction({ hostId: host.hostId, nodeName: clusterNode, action });
    const result = await stageKubernetesNodeAction(target, action, clusterNode);
    setPendingAction(null);
    setActionNotices(prev => ({
      ...prev,
      [host.hostId]: result.success
        ? {
            kind: 'ok',
            text: `${
              result.title || kubernetesNodeActionTitle(action, clusterNode, target.shortName || target.name)
            } staged in the mutation queue. Run it from the Global Tasks drawer.`,
          }
        : { kind: 'err', text: result.error || 'Failed to stage the Kubernetes node action' },
    }));
  };

  // Stages only, like the node actions: nothing runs until the operator
  // executes the task in the Global Tasks drawer. A host missing from the node
  // list cannot stage, and one staging at a time keeps the queue order clear.
  const stageWorkloadScale = async (
    host: KubernetesHost,
    workload: KubernetesWorkload,
    replicas: number,
  ) => {
    const key = workloadKey(host, workload);
    const target = findNodeForHost(nodes, host.hostId);
    if (!target || pendingScale) return;
    setPendingScale(key);
    const result = await stageKubernetesWorkloadScale(target, workload, replicas);
    setPendingScale(null);
    setWorkloadNotices(prev => ({
      ...prev,
      [key]: result.success
        ? {
            kind: 'ok',
            text: `${
              result.title ||
              kubernetesScaleActionTitle(
                workload.kind,
                workload.namespace,
                workload.name,
                replicas,
                target.shortName || target.name,
              )
            } staged in the mutation queue. Run it from the Global Tasks drawer.`,
          }
        : { kind: 'err', text: result.error || 'Failed to stage the Kubernetes workload scale' },
    }));
  };

  const queryActive = query.trim() !== '';
  const selectionActive = selectedClusters.length > 0 && selectedClusters.length < clusterKeys.length;
  const noMatchMessage = selectionActive
    ? queryActive
      ? 'No hosts match the selected clusters and query.'
      : 'No hosts match the selected clusters.'
    : 'No hosts match the current filters.';

  // With one cluster the daemon totals are the selection; with several the
  // cards must follow the selected cluster set instead of the whole inventory.
  const summary = multiCluster
    ? computeKubernetesTotals(data.hosts.filter(host => activeClusterKeys.includes(clusterKey(host))))
    : data.totals;
  const stats: Array<{
    id: string;
    /** Overrides the default `kubernetes-summary-<id>` test id. */
    testId?: string;
    label: string;
    value: number;
    hint: string;
    color: string;
  }> = [
    {
      id: 'hosts',
      label: 'Hosts reporting',
      value: summary.hostsWithCluster,
      hint: `${data.hosts.length} cached`,
      color: 'text-[#b0c9ff]',
    },
    { id: 'nodes', label: 'Nodes', value: summary.nodes, hint: '', color: 'text-[#dfe1fa]' },
    {
      id: 'nodes-ready',
      label: 'Nodes ready',
      value: summary.nodesReady,
      hint: `${Math.max(0, summary.nodes - summary.nodesReady)} not ready`,
      color: summary.nodesReady < summary.nodes ? 'text-[#ffd580]' : 'text-[#8cd6cb]',
    },
    { id: 'workloads', label: 'Workloads', value: summary.workloads, hint: '', color: 'text-[#dfe1fa]' },
    {
      id: 'workloads-ready',
      label: 'Workloads ready',
      value: summary.workloadsReady,
      hint: `${Math.max(0, summary.workloads - summary.workloadsReady)} degraded`,
      color: summary.workloadsReady < summary.workloads ? 'text-[#ffd580]' : 'text-[#8cd6cb]',
    },
    {
      id: 'unavailable',
      label: 'Unavailable replicas',
      value: summary.workloadsUnavailable,
      hint: '',
      color: summary.workloadsUnavailable > 0 ? 'text-[#ffb4ab]' : 'text-[#8cd6cb]',
    },
    {
      id: 'outdated',
      label: 'Nodes outdated',
      value: summary.nodesOutdated,
      hint: 'behind or unknown',
      color: summary.nodesOutdated > 0 ? 'text-[#ffd580]' : 'text-[#8cd6cb]',
    },
    {
      id: 'upgrade-plans',
      testId: 'kubernetes-totals-upgrade-plans',
      label: 'Upgrade plans',
      value: summary.upgradePlans,
      hint: '',
      color: 'text-[#dfe1fa]',
    },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="kubernetes-view">
      {/* Aggregate stats */}
      <div
        className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
        data-testid="kubernetes-summary"
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">hub</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Kubernetes Clusters
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
          <div className="text-[10px] font-mono text-[#8d909b]">
            aggregated from cached host sections • no cluster is queried
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.label}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5"
            >
              <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">{stat.label}</span>
              <div className="flex items-baseline gap-1.5">
                <span
                  data-testid={stat.testId ?? `kubernetes-summary-${stat.id}`}
                  className={`text-sm font-mono font-bold ${stat.color}`}
                >
                  {stat.value}
                </span>
                {stat.hint && <span className="text-[9px] font-mono text-[#575a68]">{stat.hint}</span>}
              </div>
            </div>
          ))}
        </div>
      </div>

      {/* Inventory-level warnings (reserved today, rendered when present) */}
      {data.warnings.length > 0 && (
        <div
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-3 shadow-md flex flex-col gap-1"
          data-testid="kubernetes-warnings"
        >
          {data.warnings.map((warning, index) => (
            <div key={index} className="text-[11px] font-mono text-[#ffd580] flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[14px]">warning</span>
              <span>{warning}</span>
            </div>
          ))}
        </div>
      )}

      {/* Filters + host list */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
            <span className="material-symbols-outlined text-[16px] text-[#8d909b]">search</span>
            <input
              type="text"
              value={query}
              onChange={e => setQuery(e.target.value)}
              placeholder="Filter host, node, namespace, workload, version…"
              data-testid="kubernetes-filter-query"
              className={`${filterInputClass} w-full`}
            />
          </div>

          <button
            type="button"
            onClick={() => setNotReadyOnly(prev => !prev)}
            aria-pressed={notReadyOnly}
            data-testid="kubernetes-filter-not-ready"
            className={`px-2.5 py-1.5 rounded text-[11px] font-mono border transition-colors cursor-pointer ${
              notReadyOnly
                ? 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/40'
                : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
            }`}
          >
            Not ready only
          </button>
        </div>

        {!loading && !error && multiCluster && (
          <div
            className="flex flex-wrap items-center gap-1.5"
            data-testid="kubernetes-cluster-selector"
          >
            <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">Clusters</span>
            <button
              type="button"
              onClick={() => setSelectedClusters(clusterKeys)}
              aria-pressed={selectedClusters.length === 0 || selectedClusters.length === clusterKeys.length}
              data-testid="kubernetes-cluster-all"
              className="px-2 py-0.5 rounded text-[10px] font-mono border bg-[#171a2d] text-[#b0c9ff] border-[#b0c9ff]/30 hover:bg-[#182030] transition-colors cursor-pointer"
            >
              All
            </button>
            {clusterKeys.map(key => {
              const pressed = isClusterSelected(key);
              return (
                <button
                  key={key}
                  type="button"
                  onClick={() => toggleCluster(key)}
                  aria-pressed={pressed}
                  data-testid="kubernetes-cluster-chip"
                  data-cluster-key={key}
                  data-host-count={clusterCounts.get(key) || 0}
                  className={`px-2 py-0.5 rounded text-[10px] font-mono border transition-colors cursor-pointer ${
                    pressed
                      ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40'
                      : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
                  }`}
                >
                  {key} <span className="text-[#575a68]">{clusterCounts.get(key) || 0}</span>
                </button>
              );
            })}
          </div>
        )}

        {loading ? (
          <div
            data-testid="kubernetes-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the Kubernetes overview from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="kubernetes-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.hosts.length === 0 ? (
          <div
            data-testid="kubernetes-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No Kubernetes or K3s clusters cached yet. A host appears here after its read-only Kubernetes
            inventory has run (kubectl and a reachable kubeconfig are required on that host).
          </div>
        ) : visible.length === 0 ? (
          <div
            data-testid="kubernetes-no-matches"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] flex flex-col items-center gap-2"
          >
            <span>{noMatchMessage}</span>
            <button
              type="button"
              onClick={clearFilters}
              data-testid="kubernetes-clear-filters"
              className="px-2.5 py-1.5 rounded text-[11px] font-mono border bg-[#171a2d] text-[#b0c9ff] border-[#b0c9ff]/30 hover:bg-[#182030] transition-colors cursor-pointer"
            >
              Clear selection and query
            </button>
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {visible.map(host => (
              <div
                key={host.hostId}
                data-testid="kubernetes-host-card"
                data-host-id={host.hostId}
                className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-3"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">dns</span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={host.hostname}>
                      {host.hostname}
                    </span>
                    {host.datacenter && (
                      <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/30">
                        {host.datacenter}
                      </span>
                    )}
                    <span className="text-[10px] font-mono text-[#575a68] truncate" title={host.hostId}>
                      {host.hostId}
                    </span>
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
                      server <span className="text-[#8cd6cb]">{host.serverVersion || 'unknown'}</span>
                    </span>
                    <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
                      context <span className="text-[#b0c9ff]">{host.context || 'unknown'}</span>
                    </span>
                  </div>
                </div>

                <KubernetesNodeActionNotice notice={actionNotices[host.hostId]} />

                {host.warnings.length > 0 && (
                  <div className="flex flex-col gap-1">
                    {host.warnings.map((warning, index) => (
                      <div
                        key={index}
                        data-testid="kubernetes-host-warning"
                        className="text-[10px] font-mono text-[#ffd580] bg-[#2d281b] border border-[#ffd580]/30 rounded px-2 py-1 flex items-center gap-1.5"
                      >
                        <span className="material-symbols-outlined text-[12px]">warning</span>
                        <span>{warning}</span>
                      </div>
                    ))}
                  </div>
                )}

                {/* Nodes */}
                <div className="flex flex-col gap-1.5">
                  <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">
                    Nodes ({host.nodes.length})
                  </div>
                  {host.nodes.length === 0 ? (
                    <div className="text-[10px] font-mono text-[#575a68]">No nodes cached for this host.</div>
                  ) : (
                    <div className="overflow-x-auto rounded border border-[#26293c]">
                      <table className="w-full text-left border-collapse font-mono text-[11px]">
                        <thead>
                          <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                            <th className="py-1.5 px-2">Node</th>
                            <th className="py-1.5 px-2">Ready</th>
                            <th className="py-1.5 px-2">Roles</th>
                            <th className="py-1.5 px-2">Kubelet</th>
                            <th className="py-1.5 px-2">Internal IP</th>
                            <th className="py-1.5 px-2">Conditions</th>
                            <th className="py-1.5 px-2">Actions</th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[#26293c]/60">
                          {host.nodes.map(node => {
                            const hostNode = findNodeForHost(nodes, host.hostId);
                            const rowPending =
                              pendingAction?.hostId === host.hostId && pendingAction.nodeName === node.name;
                            return (
                              <tr key={node.name} data-testid="kubernetes-node-row" data-node-name={node.name}>
                                <td className="py-1.5 px-2 text-[#dfe1fa] font-bold">{node.name}</td>
                                <td className="py-1.5 px-2">
                                  <span
                                    data-testid={
                                      node.ready ? 'kubernetes-node-ready' : 'kubernetes-node-not-ready'
                                    }
                                    className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${node.ready ? readyBadge : notReadyBadge}`}
                                  >
                                    {node.ready ? 'Ready' : 'Not ready'}
                                  </span>
                                </td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">
                                  {node.roles.length > 0 ? node.roles.join(', ') : cellDash}
                                </td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{node.kubeletVersion || cellDash}</td>
                                <td className="py-1.5 px-2 text-[#b0c9ff]">{node.internalIP || cellDash}</td>
                                <td className="py-1.5 px-2">
                                  {node.conditions.length > 0 ? (
                                    <span className="text-[#ffd580]">{node.conditions.join(', ')}</span>
                                  ) : (
                                    <span className="text-[#575a68]">none</span>
                                  )}
                                </td>
                                <td className="py-1.5 px-2">
                                  <div className="flex items-center gap-1">
                                    {KUBERNETES_NODE_ACTIONS.map(action => {
                                      const pending = rowPending && pendingAction?.action === action;
                                      return (
                                        <button
                                          key={action}
                                          type="button"
                                          data-testid={`kubernetes-node-action-${action}`}
                                          data-node-name={node.name}
                                          disabled={!hostNode || rowPending}
                                          title={
                                            !hostNode
                                              ? hostMissingHint
                                              : kubernetesNodeActionTitle(
                                                  action,
                                                  node.name,
                                                  hostNode.shortName || hostNode.name,
                                                )
                                          }
                                          onClick={() => {
                                            if (hostNode && !rowPending) {
                                              void stageNodeAction(host, node.name, action);
                                            }
                                          }}
                                          className={`px-1.5 py-0.5 rounded text-[9px] font-mono border transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${nodeActionColors[action]} ${hostNode ? 'cursor-pointer' : 'cursor-not-allowed'}`}
                                        >
                                          {pending ? 'Staging...' : nodeActionLabels[action]}
                                        </button>
                                      );
                                    })}
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>

                {/* Upgrade assessment (read-only, computed by the daemon) */}
                <div className="flex flex-col gap-1.5" data-testid="kubernetes-upgrade">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">Upgrade</div>
                    {host.upgrade.outdated && (
                      <span
                        data-testid="kubernetes-upgrade-outdated"
                        className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${warnBadge}`}
                      >
                        Outdated
                      </span>
                    )}
                    {host.upgrade.targetVersion && (
                      <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
                        target <span className="text-[#8cd6cb]">{host.upgrade.targetVersion}</span>
                        {host.upgrade.targetSource === 'plan' && (
                          <span
                            data-testid="kubernetes-upgrade-target-source"
                            className="ml-1 text-[#8d909b]"
                          >
                            from upgrade plan
                          </span>
                        )}
                      </span>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    {[
                      { label: 'total', value: host.upgrade.nodesTotal },
                      { label: 'current', value: host.upgrade.nodesCurrent },
                      { label: 'behind', value: host.upgrade.nodesBehind },
                      { label: 'ahead', value: host.upgrade.nodesAhead },
                      { label: 'unknown', value: host.upgrade.nodesUnknown },
                    ].map(counter => (
                      <span
                        key={counter.label}
                        className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#8d909b] border border-[#26293c]"
                      >
                        {counter.label} <span className="text-[#dfe1fa] font-bold">{counter.value}</span>
                      </span>
                    ))}
                  </div>

                  {!host.upgrade.targetVersion && host.upgrade.plan.length === 0 && (
                    <div data-testid="kubernetes-upgrade-empty" className="text-[10px] font-mono text-[#575a68]">
                      No upgrade assessment (no parseable version).
                    </div>
                  )}

                  {host.upgrade.plan.length > 0 && (
                    <div className="flex flex-col gap-1">
                      <div className="text-[10px] font-mono text-[#8d909b]">
                        Upgrade plan (advisory)
                      </div>
                      <div className="overflow-x-auto rounded border border-[#26293c]">
                        <table className="w-full text-left border-collapse font-mono text-[11px]">
                          <thead>
                            <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                              <th className="py-1.5 px-2">Order</th>
                              <th className="py-1.5 px-2">Node</th>
                              <th className="py-1.5 px-2">Role</th>
                              <th className="py-1.5 px-2">From</th>
                              <th className="py-1.5 px-2">To</th>
                              <th className="py-1.5 px-2">Ready</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[#26293c]/60">
                            {host.upgrade.plan.map(step => (
                              <tr
                                key={`${step.order}:${step.node}`}
                                data-testid="kubernetes-upgrade-plan-row"
                                data-node-name={step.node}
                              >
                                <td className="py-1.5 px-2 text-[#8d909b]">{step.order}</td>
                                <td className="py-1.5 px-2 text-[#dfe1fa] font-bold">{step.node}</td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{step.role || cellDash}</td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{step.from || cellDash}</td>
                                <td className="py-1.5 px-2 text-[#8cd6cb]">{step.to || cellDash}</td>
                                <td className="py-1.5 px-2">
                                  <span
                                    className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${step.ready ? readyBadge : notReadyBadge}`}
                                  >
                                    {step.ready ? 'Ready' : 'Not ready'}
                                  </span>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                      <div className="text-[10px] font-mono text-[#575a68]">
                        Advisory only: it orders the work (control plane first) and executes nothing - no
                        drain, cordon, reboot or upgrade.
                      </div>
                    </div>
                  )}
                </div>

                {/* system-upgrade-controller plans (read-only, cached) */}
                {host.upgradePlans.length > 0 && (
                  <div className="flex flex-col gap-1.5" data-testid="kubernetes-upgrade-plans">
                    <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">
                      Upgrade plans ({host.upgradePlans.length})
                    </div>
                    <div className="flex flex-col gap-1">
                      {host.upgradePlans.map(plan => {
                        const version =
                          plan.version && plan.latestVersion
                            ? `${plan.version} → ${plan.latestVersion}`
                            : plan.version || plan.latestVersion || '';
                        return (
                          <div
                            key={`${plan.namespace}/${plan.name}`}
                            data-testid="kubernetes-upgrade-plan-row"
                            data-plan-name={plan.name}
                            className="flex flex-wrap items-center gap-1.5 rounded border border-[#26293c] bg-[#121528] px-2 py-1 text-[10px] font-mono"
                          >
                            <span className="text-[#dfe1fa] font-bold">
                              {plan.namespace ? `${plan.namespace}/` : ''}
                              {plan.name}
                            </span>
                            {version && <span className="text-[#8cd6cb]">{version}</span>}
                            <span className="text-[#c3c6d2]">×{plan.concurrency}</span>
                            {plan.complete ? (
                              <span
                                data-testid="kubernetes-upgrade-plan-complete"
                                className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${readyBadge}`}
                              >
                                Complete
                              </span>
                            ) : plan.progressing ? (
                              <span
                                data-testid="kubernetes-upgrade-plan-progressing"
                                className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${warnBadge}`}
                              >
                                Progressing
                              </span>
                            ) : null}
                            {plan.serviceAccountName && (
                              <span className="text-[#8d909b]">sa {plan.serviceAccountName}</span>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  </div>
                )}

                {/* Workloads */}
                <div className="flex flex-col gap-1.5">
                  <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">
                    Workloads ({host.workloads.length})
                  </div>
                  {host.workloads.length === 0 ? (
                    <div className="text-[10px] font-mono text-[#575a68]">No workloads cached for this host.</div>
                  ) : (
                    <div className="overflow-x-auto rounded border border-[#26293c]">
                      <table className="w-full text-left border-collapse font-mono text-[11px]">
                        <thead>
                          <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                            <th className="py-1.5 px-2">Kind</th>
                            <th className="py-1.5 px-2">Namespace</th>
                            <th className="py-1.5 px-2">Name</th>
                            <th className="py-1.5 px-2">Desired</th>
                            <th className="py-1.5 px-2">Ready</th>
                            <th className="py-1.5 px-2">Available</th>
                            <th className="py-1.5 px-2">Health</th>
                            <th className="py-1.5 px-2">Actions</th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[#26293c]/60">
                          {host.workloads.map(workload => {
                            const degraded = workloadDegraded(workload);
                            const rowKey = workloadKey(host, workload);
                            const scalable = scalableWorkloadKind(workload.kind);
                            const inputValue = replicaInputs[rowKey] ?? String(workload.desired);
                            const parsedReplicas = parseReplicaInput(inputValue);
                            const rowPending = pendingScale === rowKey;
                            const hostNode = findNodeForHost(nodes, host.hostId);
                            const scaleTitle = !hostNode
                              ? hostMissingHint
                              : !scalable
                                ? unsupportedScaleHint(workload.kind)
                                : parsedReplicas === null
                                  ? 'Replicas must be a whole number between 0 and 1000'
                                  : kubernetesScaleActionTitle(
                                      scalable,
                                      workload.namespace,
                                      workload.name,
                                      parsedReplicas,
                                      hostNode.shortName || hostNode.name,
                                    );
                            return (
                              <tr
                                key={rowKey}
                                data-testid="kubernetes-workload-row"
                                data-workload-name={workload.name}
                              >
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{workload.kind || cellDash}</td>
                                <td className="py-1.5 px-2 text-[#8d909b]">{workload.namespace || cellDash}</td>
                                <td className="py-1.5 px-2 text-[#dfe1fa] font-bold">{workload.name}</td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{workload.desired}</td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{workload.ready}</td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{workload.available}</td>
                                <td className="py-1.5 px-2">
                                  {degraded ? (
                                    <span
                                      data-testid="kubernetes-workload-degraded"
                                      className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${warnBadge}`}
                                    >
                                      Degraded
                                    </span>
                                  ) : (
                                    <span
                                      className={`px-1.5 py-0.5 rounded text-[9px] font-bold border uppercase ${readyBadge}`}
                                    >
                                      Ready
                                    </span>
                                  )}
                                </td>
                                <td className="py-1.5 px-2">
                                  <div className="flex items-center gap-1">
                                    {scalable && (
                                      <input
                                        type="number"
                                        min={0}
                                        max={1000}
                                        step={1}
                                        data-testid="kubernetes-workload-replicas-input"
                                        data-workload-name={workload.name}
                                        aria-label={`Replicas for ${workload.namespace}/${workload.name}`}
                                        value={inputValue}
                                        disabled={!hostNode || rowPending}
                                        onChange={e =>
                                          setReplicaInputs(prev => ({ ...prev, [rowKey]: e.target.value }))
                                        }
                                        className={workloadInputClass}
                                      />
                                    )}
                                    <button
                                      type="button"
                                      data-testid="kubernetes-workload-action-scale"
                                      data-workload-name={workload.name}
                                      disabled={!hostNode || rowPending || !scalable || parsedReplicas === null}
                                      title={scaleTitle}
                                      onClick={() => {
                                        if (hostNode && !rowPending && scalable && parsedReplicas !== null) {
                                          void stageWorkloadScale(host, workload, parsedReplicas);
                                        }
                                      }}
                                      className={`px-1.5 py-0.5 rounded text-[9px] font-mono border transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${workloadActionClass} ${hostNode ? 'cursor-pointer' : 'cursor-not-allowed'}`}
                                    >
                                      {rowPending ? 'Staging...' : 'Scale'}
                                    </button>
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}
                  {host.workloads.map(workload => {
                    const key = workloadKey(host, workload);
                    return (
                      <KubernetesNodeActionNotice
                        key={key}
                        notice={workloadNotices[key]}
                        testId="kubernetes-workload-action-notice"
                      />
                    );
                  })}
                </div>
              </div>
            ))}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            Showing {visible.length} of {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'}
            {data.totals.workloadsUnavailable > 0
              ? ` • ${data.totals.workloadsUnavailable} unavailable replica${data.totals.workloadsUnavailable === 1 ? '' : 's'}`
              : ''}
          </span>
          <span>Read-only • gathered from cached Kubernetes sections • no host or cluster is queried</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Tolerant `/api/nodes` normalizer: accepts the bare array and the
 * `{nodes: [...]}` envelope and keeps only entries that are objects with a
 * non-empty string id (the host-cache key the Kubernetes API reports as
 * `hostId`). Everything else is dropped instead of trusted.
 */
export function parseNodeList(raw: unknown): NodeItem[] {
  const list = Array.isArray(raw)
    ? raw
    : raw && typeof raw === 'object' && !Array.isArray(raw) && Array.isArray((raw as Record<string, unknown>).nodes)
      ? ((raw as Record<string, unknown>).nodes as unknown[])
      : [];
  return list.filter((entry): entry is NodeItem => {
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) return false;
    const id = (entry as Record<string, unknown>).id;
    return typeof id === 'string' && id.trim() !== '';
  });
}

/**
 * Datacenter-level Kubernetes page. Fetches once from the read-only daemon
 * route plus the node list used to enable the staging buttons, and renders
 * {@link KubernetesOverview}; all DOM access stays inside the effects so the
 * view is SSR-safe.
 */
export const KubernetesView: React.FC = () => {
  const [data, setData] = useState<KubernetesData>(EMPTY_KUBERNETES_DATA);
  const [nodes, setNodes] = useState<NodeItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/kubernetes', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load the Kubernetes overview from the daemon');
        setLoading(false);
        return;
      }
      setData(parseKubernetesResponse(res.data));
      setError('');
      setLoading(false);
    });

    // A failed node fetch keeps the empty list: the overview still renders the
    // Kubernetes data, only the action buttons stay disabled with their hint.
    safeFetchJson<unknown>('/api/nodes', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      setNodes(res.success ? parseNodeList(res.data) : []);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <KubernetesOverview data={data} loading={loading} error={error} nodes={nodes} />;
};

export default KubernetesView;
