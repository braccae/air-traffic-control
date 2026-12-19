import React, { useEffect, useMemo, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Host/VM/container topology as returned by `GET /api/topology`.
 *
 * The daemon joins state it already cached (hosts, interfaces/VM sections,
 * container lists and mesh peer sections) into a graph. Every field except the
 * node id is optional on the wire because an older daemon may not send newer
 * fields yet; {@link parseTopologyResponse} normalizes them.
 */
export interface TopologyNode {
  id: string;
  kind: string;
  name: string;
  datacenter?: string;
  ip?: string;
  mac?: string;
  source: string;
  parentId?: string;
}

export interface TopologyEdge {
  from: string;
  to: string;
  kind: string;
  label?: string;
}

export interface TopologySkippedCount {
  reason: string;
  count: number;
}

export interface TopologySummary {
  nodes: number;
  edges: number;
  nodesByKind: Record<string, number>;
  edgesByKind: Record<string, number>;
  skipped: number;
  skippedByReason: TopologySkippedCount[];
}

export interface TopologyData {
  nodes: TopologyNode[];
  edges: TopologyEdge[];
  summary: TopologySummary;
}

export const EMPTY_TOPOLOGY_SUMMARY: TopologySummary = {
  nodes: 0,
  edges: 0,
  nodesByKind: {},
  edgesByKind: {},
  skipped: 0,
  skippedByReason: [],
};

export const EMPTY_TOPOLOGY_DATA: TopologyData = {
  nodes: [],
  edges: [],
  summary: EMPTY_TOPOLOGY_SUMMARY,
};

export const TOPOLOGY_KIND_ORDER = ['host', 'vm', 'container'] as const;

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
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) {
    return Number(value);
  }
  return 0;
}

/** Identifier text: only real strings count, numbers are not coerced. */
function toLabel(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/** Tolerant parser for one graph node. Nodes without an id are dropped. */
export function parseTopologyNode(raw: unknown): TopologyNode | null {
  const obj = asRecord(raw);
  const id = toText(obj.id);
  if (!id) return null;
  const kind = toLabel(obj.kind) || 'unknown';
  return {
    id,
    kind,
    name: toText(obj.name) || id,
    datacenter: toText(obj.datacenter) || undefined,
    ip: toText(obj.ip) || undefined,
    mac: toText(obj.mac) || undefined,
    source: toLabel(obj.source) || kind,
    parentId: toText(obj.parentId) || undefined,
  };
}

/** Tolerant parser for one graph edge. Edges without both endpoints are dropped. */
export function parseTopologyEdge(raw: unknown): TopologyEdge | null {
  const obj = asRecord(raw);
  const from = toText(obj.from);
  const to = toText(obj.to);
  if (!from || !to) return null;
  return {
    from,
    to,
    kind: toLabel(obj.kind) || 'link',
    label: toText(obj.label) || undefined,
  };
}

/**
 * Tolerant normalizer for the `/api/topology` payload. Never throws: a daemon
 * that is down, returns HTML or omits fields all collapse to an empty graph.
 */
export function parseTopologyResponse(raw: unknown): TopologyData {
  const obj = asRecord(raw);

  const nodes = Array.isArray(obj.nodes)
    ? obj.nodes.map(parseTopologyNode).filter((n): n is TopologyNode => n !== null)
    : [];
  const edges = Array.isArray(obj.edges)
    ? obj.edges.map(parseTopologyEdge).filter((e): e is TopologyEdge => e !== null)
    : [];

  const summaryRaw = asRecord(obj.summary);
  const countMap = (value: unknown): Record<string, number> => {
    const out: Record<string, number> = {};
    for (const [key, count] of Object.entries(asRecord(value))) {
      const n = toNumber(count);
      if (key && n > 0) out[key] = n;
    }
    return out;
  };
  const nodesByKind = countMap(summaryRaw.nodesByKind);
  const edgesByKind = countMap(summaryRaw.edgesByKind);
  const skippedByReason = Array.isArray(summaryRaw.skippedByReason)
    ? summaryRaw.skippedByReason
        .map(entry => {
          const e = asRecord(entry);
          return { reason: toText(e.reason), count: toNumber(e.count) };
        })
        .filter(entry => entry.reason && entry.count > 0)
    : [];

  return {
    nodes,
    edges,
    summary: {
      nodes: toNumber(summaryRaw.nodes) || nodes.length,
      edges: toNumber(summaryRaw.edges) || edges.length,
      nodesByKind,
      edgesByKind,
      skipped: toNumber(summaryRaw.skipped),
      skippedByReason,
    },
  };
}

/** A network-link edge seen from one host card. */
export interface TopologyLink {
  edge: TopologyEdge;
  peerId: string;
  peerName: string;
  direction: 'outgoing' | 'incoming';
}

/** One host card with its workload children and network links. */
export interface TopologyGroup {
  host: TopologyNode;
  children: TopologyNode[];
  links: TopologyLink[];
}

function kindRank(kind: string): number {
  const index = (TOPOLOGY_KIND_ORDER as readonly string[]).indexOf(kind);
  return index === -1 ? TOPOLOGY_KIND_ORDER.length : index;
}

function compareNodes(a: TopologyNode, b: TopologyNode): number {
  const rank = kindRank(a.kind) - kindRank(b.kind);
  if (rank !== 0) return rank;
  const byName = a.name.toLowerCase().localeCompare(b.name.toLowerCase());
  if (byName !== 0) return byName;
  return a.id.localeCompare(b.id);
}

/**
 * Groups nodes into host cards. Children attach to their parent; a child whose
 * parent is missing becomes its own root card so real data is never hidden.
 * Network-link edges are attached to both endpoints as badges.
 */
export function groupTopologyNodes(nodes: TopologyNode[], edges: TopologyEdge[] = []): TopologyGroup[] {
  const byId = new Map<string, TopologyNode>();
  for (const node of nodes) {
    if (!byId.has(node.id)) byId.set(node.id, node);
  }

  const childrenByParent = new Map<string, TopologyNode[]>();
  const roots: TopologyNode[] = [];
  for (const node of nodes) {
    if (node.parentId && byId.has(node.parentId) && node.parentId !== node.id) {
      const list = childrenByParent.get(node.parentId) || [];
      list.push(node);
      childrenByParent.set(node.parentId, list);
    } else {
      roots.push(node);
    }
  }

  const linksByHost = new Map<string, TopologyLink[]>();
  const addLink = (hostId: string, link: TopologyLink) => {
    const list = linksByHost.get(hostId) || [];
    if (list.some(l => l.edge.kind === link.edge.kind && l.edge.label === link.edge.label && l.peerId === link.peerId)) {
      return;
    }
    list.push(link);
    linksByHost.set(hostId, list);
  };
  for (const edge of edges) {
    if (edge.kind !== 'network-link') continue;
    const fromNode = byId.get(edge.from);
    const toNode = byId.get(edge.to);
    addLink(edge.from, {
      edge,
      peerId: edge.to,
      peerName: toNode?.name || edge.to,
      direction: 'outgoing',
    });
    addLink(edge.to, {
      edge,
      peerId: edge.from,
      peerName: fromNode?.name || edge.from,
      direction: 'incoming',
    });
  }

  const groups = roots.map(host => ({
    host,
    children: (childrenByParent.get(host.id) || []).slice().sort(compareNodes),
    links: (linksByHost.get(host.id) || []).slice().sort((a, b) => {
      const byLabel = (a.edge.label || '').localeCompare(b.edge.label || '');
      return byLabel !== 0 ? byLabel : a.peerName.localeCompare(b.peerName);
    }),
  }));

  return groups.sort((a, b) => {
    const rank = kindRank(a.host.kind) - kindRank(b.host.kind);
    if (rank !== 0) return rank;
    const byName = a.host.name.toLowerCase().localeCompare(b.host.name.toLowerCase());
    return byName !== 0 ? byName : a.host.id.localeCompare(b.host.id);
  });
}

export interface TopologyFilters {
  query?: string;
  /** Exact datacenter match; empty or `all` keeps every datacenter. */
  datacenter?: string;
  /** Exact node kind match; empty or `all` keeps every kind. */
  kind?: string;
}

function nodeMatchesQuery(node: TopologyNode, query: string): boolean {
  if (!query) return true;
  return [node.name, node.id, node.kind, node.source, node.ip, node.mac, node.datacenter].some(value =>
    (value || '').toLowerCase().includes(query)
  );
}

function nodeMatchesFilters(node: TopologyNode, filters: TopologyFilters, fallbackDatacenter = ''): boolean {
  const query = (filters.query || '').trim().toLowerCase();
  const datacenter = filters.datacenter && filters.datacenter !== 'all' ? filters.datacenter : '';
  const kind = filters.kind && filters.kind !== 'all' ? filters.kind : '';
  if (kind && node.kind !== kind) return false;
  if (datacenter && (node.datacenter || fallbackDatacenter || '') !== datacenter) return false;
  return nodeMatchesQuery(node, query);
}

/**
 * Pure filter used by the map. A host card stays visible when the host itself
 * or one of its children matches; when only a child matches, just that child is
 * kept. Network links are decoration on a visible host card. `all` is the
 * neutral value for the facet filters. Exported so it is testable without a DOM.
 */
export function filterTopologyGroups(groups: TopologyGroup[], filters: TopologyFilters = {}): TopologyGroup[] {
  const kind = filters.kind && filters.kind !== 'all' ? filters.kind : '';
  const result: TopologyGroup[] = [];

  for (const group of groups) {
    const hostMatches = nodeMatchesFilters(group.host, filters);
    const matchingChildren = group.children.filter(child =>
      nodeMatchesFilters(child, filters, group.host.datacenter || '')
    );
    if (!hostMatches && matchingChildren.length === 0) continue;

    result.push({
      host: group.host,
      // A matching host keeps its whole card unless a kind facet narrows it.
      children: hostMatches && !kind ? group.children : matchingChildren,
      links: hostMatches ? group.links.filter(link => !kind || link.edge.kind === kind) : [],
    });
  }
  return result;
}

/** Sorted distinct datacenters present in the graph. */
export function listTopologyDatacenters(nodes: TopologyNode[]): string[] {
  return Array.from(new Set(nodes.map(n => n.datacenter || '').filter(Boolean))).sort();
}

/** Distinct node kinds present in the graph, in display order. */
export function listTopologyKinds(nodes: TopologyNode[]): string[] {
  const present = new Set(nodes.map(n => n.kind).filter(Boolean));
  return Array.from(present).sort((a, b) => {
    const rank = kindRank(a) - kindRank(b);
    return rank !== 0 ? rank : a.localeCompare(b);
  });
}

/** Human label for a node kind (`vm` -> `VM`). */
export function formatTopologyKind(kind: string): string {
  switch (kind) {
    case 'host':
      return 'Host';
    case 'vm':
      return 'VM';
    case 'container':
      return 'Container';
    default:
      return kind ? kind.charAt(0).toUpperCase() + kind.slice(1) : 'Unknown';
  }
}

/** Human label for a stable skip reason (`unknown-host` -> `unknown host`). */
export function formatTopologyReason(reason: string): string {
  return reason ? reason.replace(/-/g, ' ') : 'unknown';
}

const KIND_TONES: Record<string, string> = {
  host: 'bg-[#182030] text-[#b0c9ff] border-[#b0c9ff]/30',
  vm: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  container: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
};

/** Badge tone for a node kind; unknown kinds fall back to the neutral chip. */
export function topologyKindTone(kind: string): string {
  return KIND_TONES[kind] || KIND_TONES.container;
}

const LINK_TONES: Record<string, string> = {
  tailscale: 'bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30',
  wireguard: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
};

/** Badge tone for a network-link label; unknown labels stay neutral. */
export function topologyLinkTone(label: string): string {
  return LINK_TONES[label] || KIND_TONES.container;
}

const KIND_ICONS: Record<string, string> = {
  host: 'dns',
  vm: 'deployed_code',
  container: 'widgets',
};

const cellDash = <span className="text-[#575a68]">—</span>;

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

/**
 * Presentational topology map. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const TopologyMap: React.FC<{
  data: TopologyData;
  loading?: boolean;
  error?: string;
  /** Optional starting filters; production uses the defaults (everything). */
  initialFilters?: TopologyFilters;
}> = ({ data, loading = false, error = '', initialFilters }) => {
  const [query, setQuery] = useState(initialFilters?.query || '');
  const [datacenter, setDatacenter] = useState(initialFilters?.datacenter || 'all');
  const [kind, setKind] = useState(initialFilters?.kind || 'all');

  const datacenters = useMemo(() => listTopologyDatacenters(data.nodes), [data.nodes]);
  const kinds = useMemo(() => listTopologyKinds(data.nodes), [data.nodes]);
  const groups = useMemo(() => groupTopologyNodes(data.nodes, data.edges), [data.nodes, data.edges]);
  const visible = useMemo(
    () => filterTopologyGroups(groups, { query, datacenter, kind }),
    [groups, query, datacenter, kind]
  );

  const hosts = data.summary.nodesByKind.host || 0;
  const vms = data.summary.nodesByKind.vm || 0;
  const containers = data.summary.nodesByKind.container || 0;
  const networkLinks = data.summary.edgesByKind['network-link'] || 0;

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="topology-view">
      {/* Aggregate stats */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">account_tree</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Topology Map</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>

          <div className="flex items-center gap-2">
            <div className="px-3 py-1.5 rounded-md bg-[#171a2d] border border-[#26293c] flex items-center gap-2 text-xs font-mono">
              <span className="text-[#8d909b]">NODES:</span>
              <span className="font-bold text-[#8cd6cb]">{data.summary.nodes}</span>
            </div>
            <div className="px-3 py-1.5 rounded-md bg-[#171a2d] border border-[#26293c] flex items-center gap-2 text-xs font-mono">
              <span className="text-[#8d909b]">EDGES:</span>
              <span className="font-bold text-[#b0c9ff]">{data.summary.edges}</span>
            </div>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-2 border-t border-[#26293c]/60">
          {[
            { label: 'Hosts', value: hosts, color: 'text-[#b0c9ff]' },
            { label: 'VMs', value: vms, color: 'text-[#ffd580]' },
            { label: 'Containers', value: containers, color: 'text-[#8d909b]' },
            { label: 'Network links', value: networkLinks, color: 'text-[#d9b9ff]' },
            { label: 'Skipped', value: data.summary.skipped, color: 'text-[#ffd580]' },
          ].map(stat => (
            <div
              key={stat.label}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.color}`}>{stat.value}</span>
            </div>
          ))}
        </div>

        {data.summary.skippedByReason.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono text-[#8d909b]">
            <span className="uppercase tracking-wider">Skipped entries:</span>
            {data.summary.skippedByReason.map(entry => (
              <span
                key={entry.reason}
                data-testid={`topology-skip-${entry.reason}`}
                className="px-1.5 py-0.5 rounded bg-[#171a2d] border border-[#26293c] text-[#ffd580]"
              >
                {formatTopologyReason(entry.reason)} × {entry.count}
              </span>
            ))}
          </div>
        )}
      </div>

      {/* Filters + map */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
            <span className="material-symbols-outlined text-[16px] text-[#8d909b]">search</span>
            <input
              type="text"
              value={query}
              onChange={e => setQuery(e.target.value)}
              placeholder="Filter host, VM, container, IP, MAC…"
              data-testid="topology-filter-query"
              className={`${filterInputClass} w-full`}
            />
          </div>

          <select
            value={datacenter}
            onChange={e => setDatacenter(e.target.value)}
            data-testid="topology-filter-datacenter"
            className={filterInputClass}
            aria-label="Filter by datacenter"
          >
            <option value="all">All datacenters</option>
            {datacenters.map(dc => (
              <option key={dc} value={dc}>
                {dc}
              </option>
            ))}
          </select>

          <select
            value={kind}
            onChange={e => setKind(e.target.value)}
            data-testid="topology-filter-kind"
            className={filterInputClass}
            aria-label="Filter by node kind"
          >
            <option value="all">All kinds</option>
            {kinds.map(k => (
              <option key={k} value={k}>
                {formatTopologyKind(k)}
              </option>
            ))}
          </select>
        </div>

        {loading ? (
          <div
            data-testid="topology-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the topology graph from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="topology-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.nodes.length === 0 ? (
          <div
            data-testid="topology-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No hosts recorded yet. The graph fills in once the inventory has at least one host.
          </div>
        ) : visible.length === 0 ? (
          <div
            data-testid="topology-no-matches"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No nodes match the current filters.
          </div>
        ) : (
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-3">
            {visible.map(group => (
              <div
                key={group.host.id}
                data-testid="topology-host-group"
                data-node-id={group.host.id}
                className="rounded-lg bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2"
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className={`material-symbols-outlined text-[18px] ${group.host.kind === 'host' ? 'text-[#b0c9ff]' : 'text-[#8d909b]'}`}>
                      {KIND_ICONS[group.host.kind] || 'help'}
                    </span>
                    <span className="text-sm font-mono font-bold text-[#dfe1fa] truncate" title={group.host.name}>
                      {group.host.name}
                    </span>
                    <span className={`px-1.5 py-0.5 rounded text-[10px] font-bold border ${topologyKindTone(group.host.kind)}`}>
                      {formatTopologyKind(group.host.kind)}
                    </span>
                    {group.host.datacenter && (
                      <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#8d909b] border border-[#26293c]">
                        {group.host.datacenter}
                      </span>
                    )}
                  </div>
                  <div className="flex items-center gap-2 text-[10px] font-mono text-[#8d909b] shrink-0">
                    {group.host.ip && <span className="text-[#c3c6d2]">{group.host.ip}</span>}
                    {group.host.mac && <span className="text-[#575a68]">{group.host.mac}</span>}
                  </div>
                </div>

                {group.links.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {group.links.map(link => (
                      <span
                        key={`${link.edge.kind}:${link.edge.label || ''}:${link.peerId}`}
                        data-testid="topology-link-badge"
                        className={`px-1.5 py-0.5 rounded text-[10px] font-mono font-bold border flex items-center gap-1 ${topologyLinkTone(
                          link.edge.label || ''
                        )}`}
                        title={`${link.direction === 'outgoing' ? 'to' : 'from'} ${link.peerName}`}
                      >
                        <span className="material-symbols-outlined text-[12px]">cable</span>
                        {link.edge.label || link.edge.kind} · {link.peerName}
                      </span>
                    ))}
                  </div>
                )}

                {group.children.length > 0 ? (
                  <div className="flex flex-col gap-1 pt-1 border-t border-[#26293c]/60">
                    {group.children.map(child => (
                      <div
                        key={child.id}
                        data-testid="topology-child-node"
                        data-node-id={child.id}
                        className="flex items-center justify-between gap-2 px-2 py-1 rounded bg-[#121528] border border-[#26293c]/70"
                      >
                        <div className="flex items-center gap-1.5 min-w-0">
                          <span className="material-symbols-outlined text-[14px] text-[#575a68]">subdirectory_arrow_right</span>
                          <span className="text-[11px] font-mono text-[#c3c6d2] truncate" title={child.name}>
                            {child.name}
                          </span>
                          <span className={`px-1 py-0.2 rounded text-[9px] font-bold border ${topologyKindTone(child.kind)}`}>
                            {formatTopologyKind(child.kind)}
                          </span>
                        </div>
                        <span className="text-[10px] font-mono text-[#8d909b] shrink-0">{child.ip || cellDash}</span>
                      </div>
                    ))}
                  </div>
                ) : (
                  <div className="text-[10px] font-mono text-[#575a68]">No VMs or containers cached for this host.</div>
                )}
              </div>
            ))}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            Showing {visible.length} of {groups.length} host group{groups.length === 1 ? '' : 's'}
            {data.summary.skipped > 0
              ? ` • ${data.summary.skipped} entr${data.summary.skipped === 1 ? 'y' : 'ies'} skipped without a usable identity`
              : ''}
          </span>
          <span>Read-only • gathered from cached host, interface, VM, container and peer state • no host is probed</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Datacenter-level topology page. Fetches once from the read-only daemon route
 * and renders {@link TopologyMap}; all DOM access stays inside the effect so
 * the view is SSR-safe.
 */
export const TopologyView: React.FC = () => {
  const [data, setData] = useState<TopologyData>(EMPTY_TOPOLOGY_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/topology', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load the topology graph from the daemon');
        setLoading(false);
        return;
      }
      setData(parseTopologyResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <TopologyMap data={data} loading={loading} error={error} />;
};

export default TopologyView;
