import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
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

/** How often the topology page re-reads the graph while auto-refresh is on. */
export const TOPOLOGY_REFRESH_MS = 30_000;

/**
 * `Updated HH:MM:SS` label (UTC) for the last successful refresh, or an empty
 * string when there has not been one yet. Pure epoch arithmetic - no `Date` -
 * so the same epoch always renders the same string in SSR and tests.
 */
export function formatUpdatedAt(epochSeconds: number): string {
  if (!Number.isFinite(epochSeconds) || epochSeconds <= 0) return '';
  const total = Math.floor(epochSeconds);
  const pad = (value: number) => String(value).padStart(2, '0');
  const hours = Math.floor(total / 3600) % 24;
  const minutes = Math.floor(total / 60) % 60;
  const seconds = total % 60;
  return `Updated ${pad(hours)}:${pad(minutes)}:${pad(seconds)}`;
}

/**
 * Next monotonic request generation (always >= 1). Every topology fetch takes
 * one, and only a response that still owns the newest generation may replace
 * the graph, so a slow older response can never overwrite newer data.
 */
export function nextTopologyGeneration(current: number): number {
  return Number.isFinite(current) && current > 0 ? Math.floor(current) + 1 : 1;
}

/** Whether a request that started at `generation` may still replace the graph. */
export function isTopologyGenerationCurrent(generation: number, current: number): boolean {
  return generation > 0 && generation === current;
}

/** Poll only while auto-refresh is on and the page is visible. */
export function shouldPollTopology(autoRefresh: boolean, pageVisible: boolean): boolean {
  return autoRefresh && pageVisible;
}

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

export interface TopologyLayoutNode {
  id: string;
  x: number;
  y: number;
  kind: string;
  label: string;
}

export interface TopologyLayoutEdge {
  key: string;
  from: string;
  to: string;
  kind: string;
  label?: string;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
}

export interface TopologyLayout {
  nodes: TopologyLayoutNode[];
  edges: TopologyLayoutEdge[];
  width: number;
  height: number;
  truncated: boolean;
  droppedEdges: number;
}

export interface TopologyLayoutOptions {
  maxNodes?: number;
  maxEdges?: number;
  width?: number;
  height?: number;
}

/** Defaults for the deterministic canvas layout. */
export const TOPOLOGY_LAYOUT_LIMITS = {
  maxNodes: 150,
  maxEdges: 300,
  width: 1200,
  height: 800,
} as const;

const TOPOLOGY_LAYOUT_PADDING = 60;
const TOPOLOGY_LABEL_MAX_LENGTH = 24;
const CHILDREN_PER_RING = 8;

function finitePositive(value: number | undefined, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : fallback;
}

function finiteCount(value: number | undefined, fallback: number): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  return Math.max(0, Math.floor(value));
}

function roundCoordinate(value: number): number {
  return Math.round(value * 100) / 100;
}

/** Keep a coordinate finite and inside `[0, max]`. */
function clampCoordinate(value: number, max: number): number {
  if (!Number.isFinite(value)) return 0;
  return roundCoordinate(Math.min(Math.max(value, 0), max));
}

/** Fixed-length node label used by the canvas, with an ellipsis when it is cut. */
export function truncateTopologyLabel(label: string, maxLength = TOPOLOGY_LABEL_MAX_LENGTH): string {
  const text = label || '';
  const limit = Math.max(1, Math.floor(maxLength));
  return text.length <= limit ? text : `${text.slice(0, limit - 1)}…`;
}

/** Marker radius by node kind; a host is the biggest marker. */
export function topologyNodeRadius(kind: string): number {
  if (kind === 'host') return 18;
  if (kind === 'vm') return 13;
  return 11;
}

/**
 * Deterministic node-link layout for the topology canvas.
 *
 * Hosts come first, in the order {@link groupTopologyNodes} produces, on a
 * `ceil(sqrt(n))`-column grid. Each host's VMs/containers sit on a small ring
 * around it, and any node without a group gets its own cell afterwards.
 * Coordinates are always finite and inside the `width x height` viewBox, even
 * for an empty graph. Stable sorts and fixed radii only: the same input returns
 * a deep-equal layout, with no randomness, clock or locale-dependent compare.
 */
export function layoutTopologyGraph(
  data: TopologyData,
  options: TopologyLayoutOptions = {}
): TopologyLayout {
  const width = finitePositive(options.width, TOPOLOGY_LAYOUT_LIMITS.width);
  const height = finitePositive(options.height, TOPOLOGY_LAYOUT_LIMITS.height);
  const maxNodes = finiteCount(options.maxNodes, TOPOLOGY_LAYOUT_LIMITS.maxNodes);
  const maxEdges = finiteCount(options.maxEdges, TOPOLOGY_LAYOUT_LIMITS.maxEdges);

  const groups = groupTopologyNodes(data.nodes, data.edges);

  // Stable priority order: hosts, then their children, then anything left.
  const ordered: TopologyNode[] = [];
  const orderedIds = new Set<string>();
  const pushOrdered = (node: TopologyNode) => {
    if (orderedIds.has(node.id)) return;
    orderedIds.add(node.id);
    ordered.push(node);
  };
  for (const group of groups) pushOrdered(group.host);
  for (const group of groups) for (const child of group.children) pushOrdered(child);
  for (const node of data.nodes) pushOrdered(node);

  const capped = ordered.slice(0, maxNodes);
  const cappedIds = new Set(capped.map(node => node.id));
  const truncatedNodes = ordered.length > capped.length;

  // Hosts keep the group order; children cluster under their own host.
  const hostIds: string[] = [];
  const hostSeen = new Set<string>();
  for (const group of groups) {
    if (cappedIds.has(group.host.id) && !hostSeen.has(group.host.id)) {
      hostSeen.add(group.host.id);
      hostIds.push(group.host.id);
    }
  }
  const childrenByHost = new Map<string, TopologyNode[]>();
  const childIds = new Set<string>();
  for (const group of groups) {
    const list = childrenByHost.get(group.host.id) || [];
    for (const child of group.children) {
      if (cappedIds.has(child.id) && !childIds.has(child.id) && child.id !== group.host.id) {
        childIds.add(child.id);
        list.push(child);
      }
    }
    childrenByHost.set(group.host.id, list);
  }
  const extras = capped.filter(node => !hostSeen.has(node.id) && !childIds.has(node.id));

  const positions = new Map<string, { x: number; y: number }>();
  const totalCells = hostIds.length + extras.length;
  const columns = Math.max(1, Math.ceil(Math.sqrt(Math.max(1, hostIds.length || totalCells))));
  const rows = Math.max(1, Math.ceil(totalCells / columns));
  const cellWidth = Math.max(0, width - TOPOLOGY_LAYOUT_PADDING * 2) / columns;
  const cellHeight = Math.max(0, height - TOPOLOGY_LAYOUT_PADDING * 2) / rows;

  const cellCenter = (index: number) => {
    const column = index % columns;
    const row = Math.floor(index / columns);
    return {
      x: clampCoordinate(TOPOLOGY_LAYOUT_PADDING + (column + 0.5) * cellWidth, width),
      y: clampCoordinate(TOPOLOGY_LAYOUT_PADDING + (row + 0.5) * cellHeight, height),
    };
  };

  hostIds.forEach((hostId, hostIndex) => {
    const center = cellCenter(hostIndex);
    positions.set(hostId, center);

    const children = childrenByHost.get(hostId) || [];
    children.forEach((child, childIndex) => {
      const ring = Math.floor(childIndex / CHILDREN_PER_RING);
      const slot = childIndex % CHILDREN_PER_RING;
      const inRing = Math.min(CHILDREN_PER_RING, children.length - ring * CHILDREN_PER_RING);
      const angle = -Math.PI / 2 + (2 * Math.PI * slot) / Math.max(1, inRing);
      const radius = 44 + ring * 26;
      positions.set(child.id, {
        x: clampCoordinate(center.x + Math.cos(angle) * radius, width),
        y: clampCoordinate(center.y + Math.sin(angle) * radius, height),
      });
    });
  });

  extras.forEach((node, extraIndex) => {
    positions.set(node.id, cellCenter(hostIds.length + extraIndex));
  });

  const nodes: TopologyLayoutNode[] = capped.map(node => {
    const position = positions.get(node.id) || { x: 0, y: 0 };
    return {
      id: node.id,
      x: position.x,
      y: position.y,
      kind: node.kind,
      label: truncateTopologyLabel(node.name),
    };
  });
  const nodeById = new Map(nodes.map(node => [node.id, node]));

  // Edges are still taken in a stable priority order: edges between early
  // nodes first, then by input order.
  const rank = new Map<string, number>();
  ordered.forEach((node, index) => {
    if (!rank.has(node.id)) rank.set(node.id, index);
  });
  const prioritized = data.edges
    .map((edge, index) => {
      const fromRank = rank.get(edge.from);
      const toRank = rank.get(edge.to);
      const priority =
        fromRank === undefined || toRank === undefined ? Number.MAX_SAFE_INTEGER : Math.max(fromRank, toRank);
      return { edge, index, priority };
    })
    .sort((a, b) => a.priority - b.priority || a.index - b.index);

  const edges: TopologyLayoutEdge[] = [];
  const seenEdges = new Set<string>();
  let droppedEdges = 0;
  let truncatedEdges = false;

  for (const { edge } of prioritized) {
    const from = nodeById.get(edge.from);
    const to = nodeById.get(edge.to);
    if (!from || !to) {
      droppedEdges += 1;
      continue;
    }
    const key = `${edge.from}|${edge.to}|${edge.kind}|${edge.label || ''}`;
    if (seenEdges.has(key)) continue;
    seenEdges.add(key);
    if (edges.length >= maxEdges) {
      truncatedEdges = true;
      continue;
    }

    if (from.id === to.id) {
      // Self-loop: a tiny diagonal loop beside the node instead of a segment.
      edges.push({
        key,
        from: edge.from,
        to: edge.to,
        kind: edge.kind,
        label: edge.label,
        x1: clampCoordinate(from.x - 9, width),
        y1: clampCoordinate(from.y - 9, height),
        x2: clampCoordinate(from.x + 9, width),
        y2: clampCoordinate(from.y + 9, height),
      });
      continue;
    }

    const dx = to.x - from.x;
    const dy = to.y - from.y;
    const length = Math.hypot(dx, dy) || 1;
    const ux = dx / length;
    const uy = dy / length;
    const startRadius = topologyNodeRadius(from.kind);
    const endRadius = topologyNodeRadius(to.kind) + 3;
    edges.push({
      key,
      from: edge.from,
      to: edge.to,
      kind: edge.kind,
      label: edge.label,
      x1: clampCoordinate(from.x + ux * startRadius, width),
      y1: clampCoordinate(from.y + uy * startRadius, height),
      x2: clampCoordinate(to.x - ux * endRadius, width),
      y2: clampCoordinate(to.y - uy * endRadius, height),
    });
  }

  return {
    nodes,
    edges,
    width,
    height,
    truncated: truncatedNodes || truncatedEdges,
    droppedEdges,
  };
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
  'cloudflare-mesh': 'bg-[#2d2118] text-[#ffb37a] border-[#ffb37a]/30',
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

const toggleButtonClass = (active: boolean): string =>
  `px-2 py-1 rounded text-[10px] font-mono font-bold uppercase tracking-wider border ${
    active
      ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30'
      : 'text-[#8d909b] border-transparent hover:text-[#dfe1fa]'
  }`;

/** Deterministic SVG node-link diagram for a {@link TopologyLayout}. */
export const TopologyCanvas: React.FC<{ layout: TopologyLayout }> = ({ layout }) => {
  const nodeKinds = Array.from(new Set(layout.nodes.map(node => node.kind))).sort((a, b) => {
    const rank = kindRank(a) - kindRank(b);
    return rank !== 0 ? rank : a < b ? -1 : a > b ? 1 : 0;
  });
  const linkKinds = Array.from(new Set(layout.edges.map(edge => edge.label || edge.kind)));

  return (
    <div className="flex flex-col gap-2">
      <div className="rounded bg-[#0a0d1f] border border-[#26293c] p-1 overflow-auto">
        <svg
          viewBox={`0 0 ${layout.width} ${layout.height}`}
          role="img"
          aria-label="Topology graph"
          data-testid="topology-canvas"
          className="w-full h-auto min-h-[320px]"
        >
          <title>Topology graph</title>
          <desc>
            {`${layout.nodes.length} node${layout.nodes.length === 1 ? '' : 's'} and ${
              layout.edges.length
            } link${layout.edges.length === 1 ? '' : 's'} drawn as a node-link diagram.`}
          </desc>
          <defs>
            <marker
              id="topology-arrow"
              viewBox="0 0 10 10"
              refX="9"
              refY="5"
              markerWidth="6"
              markerHeight="6"
              orient="auto-start-reverse"
            >
              <path d="M 0 0 L 10 5 L 0 10 z" fill="#8d909b" />
            </marker>
          </defs>

          <g data-testid="topology-canvas-edges">
            {layout.edges.map(edge => (
              <g key={edge.key} className={topologyLinkTone(edge.label || edge.kind)} stroke="currentColor">
                <line
                  data-testid="topology-canvas-edge"
                  data-edge-key={edge.key}
                  x1={edge.x1}
                  y1={edge.y1}
                  x2={edge.x2}
                  y2={edge.y2}
                  strokeWidth={edge.kind === 'network-link' ? 1.5 : 1.25}
                  strokeDasharray={edge.kind === 'network-link' ? '5 3' : undefined}
                  markerEnd={edge.kind === 'network-link' ? undefined : 'url(#topology-arrow)'}
                >
                  <title>
                    {edge.label
                      ? `${edge.from} → ${edge.to} (${edge.label})`
                      : `${edge.from} → ${edge.to} (${edge.kind})`}
                  </title>
                </line>
              </g>
            ))}
          </g>

          <g data-testid="topology-canvas-nodes">
            {layout.nodes.map(node => {
              const radius = topologyNodeRadius(node.kind);
              return (
                <g
                  key={node.id}
                  data-testid="topology-canvas-node"
                  data-node-id={node.id}
                  className={topologyKindTone(node.kind)}
                >
                  <circle
                    cx={node.x}
                    cy={node.y}
                    r={radius}
                    fill="#121528"
                    stroke="currentColor"
                    strokeWidth={1.5}
                  />
                  <text
                    x={node.x}
                    y={node.y + 4}
                    textAnchor="middle"
                    className="material-symbols-outlined"
                    fontSize={radius}
                    fill="currentColor"
                  >
                    {KIND_ICONS[node.kind] || 'help'}
                  </text>
                  <text
                    x={node.x}
                    y={node.y + radius + 12}
                    textAnchor="middle"
                    fontSize={9}
                    fontFamily="monospace"
                    fill="#c3c6d2"
                  >
                    {node.label}
                  </text>
                </g>
              );
            })}
          </g>
        </svg>
      </div>

      <div
        data-testid="topology-canvas-legend"
        className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono text-[#8d909b]"
      >
        <span className="uppercase tracking-wider">Legend</span>
        {nodeKinds.map(kind => (
          <span
            key={`node-${kind}`}
            data-testid={`topology-legend-node-${kind}`}
            className={`px-1.5 py-0.5 rounded border font-bold ${topologyKindTone(kind)}`}
          >
            {formatTopologyKind(kind)}
          </span>
        ))}
        {linkKinds.map(link => (
          <span
            key={`link-${link}`}
            data-testid={`topology-legend-link-${link}`}
            className={`px-1.5 py-0.5 rounded border font-bold ${topologyLinkTone(link)}`}
          >
            {link}
          </span>
        ))}
      </div>
    </div>
  );
};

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
  /** Optional starting view; production opens on the map. */
  initialView?: 'map' | 'list';
  /** Epoch seconds of the last successful refresh; 0 (default) hides the label. */
  updatedAt?: number;
  /** Auto-refresh toggle state (default on). */
  autoRefresh?: boolean;
  /** A topology fetch is in flight: the manual Refresh button is disabled. */
  refreshing?: boolean;
  /** Manual refresh handler. */
  onRefresh?: () => void;
  /** Auto-refresh toggle handler. */
  onAutoRefreshChange?: (enabled: boolean) => void;
}> = ({
  data,
  loading = false,
  error = '',
  initialFilters,
  initialView = 'map',
  updatedAt = 0,
  autoRefresh = true,
  refreshing = false,
  onRefresh,
  onAutoRefreshChange,
}) => {
  const [query, setQuery] = useState(initialFilters?.query || '');
  const [datacenter, setDatacenter] = useState(initialFilters?.datacenter || 'all');
  const [kind, setKind] = useState(initialFilters?.kind || 'all');
  const [view, setView] = useState<'map' | 'list'>(initialView);
  const updatedLabel = formatUpdatedAt(updatedAt);

  const datacenters = useMemo(() => listTopologyDatacenters(data.nodes), [data.nodes]);
  const kinds = useMemo(() => listTopologyKinds(data.nodes), [data.nodes]);
  const groups = useMemo(() => groupTopologyNodes(data.nodes, data.edges), [data.nodes, data.edges]);
  const visible = useMemo(
    () => filterTopologyGroups(groups, { query, datacenter, kind }),
    [groups, query, datacenter, kind]
  );

  // The canvas draws the filtered graph only: visible hosts and children, and
  // edges whose two endpoints survived the filters.
  const mapData = useMemo<TopologyData>(() => {
    const nodes: TopologyNode[] = [];
    const ids = new Set<string>();
    for (const group of visible) {
      if (!ids.has(group.host.id)) {
        ids.add(group.host.id);
        nodes.push(group.host);
      }
      for (const child of group.children) {
        if (!ids.has(child.id)) {
          ids.add(child.id);
          nodes.push(child);
        }
      }
    }
    return {
      nodes,
      edges: data.edges.filter(edge => ids.has(edge.from) && ids.has(edge.to)),
      summary: data.summary,
    };
  }, [visible, data.edges, data.summary]);
  const layout = useMemo(() => layoutTopologyGraph(mapData), [mapData]);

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

          <div
            role="group"
            aria-label="Topology view mode"
            className="flex items-center gap-1 rounded border border-[#26293c] bg-[#0a0d1f] p-0.5"
          >
            {(['map', 'list'] as const).map(mode => (
              <button
                key={mode}
                type="button"
                onClick={() => setView(mode)}
                aria-pressed={view === mode}
                data-testid={`topology-view-mode-${mode}`}
                className={toggleButtonClass(view === mode)}
              >
                {mode === 'map' ? 'Map' : 'List'}
              </button>
            ))}
          </div>

          <button
            type="button"
            onClick={onRefresh}
            disabled={refreshing}
            data-testid="topology-refresh"
            className="flex items-center gap-1 px-2 py-1 rounded text-[10px] font-mono font-bold uppercase tracking-wider border border-[#26293c] bg-[#0a0d1f] text-[#b0c9ff] hover:bg-[#171a2d] disabled:opacity-50 disabled:cursor-not-allowed"
          >
            <span className="material-symbols-outlined text-[14px]">refresh</span>
            Refresh
          </button>

          <label className="flex items-center gap-1.5 px-2 py-1 rounded border border-[#26293c] bg-[#0a0d1f] text-[10px] font-mono text-[#8d909b] cursor-pointer select-none">
            <input
              type="checkbox"
              checked={autoRefresh}
              onChange={event => onAutoRefreshChange?.(event.target.checked)}
              data-testid="topology-auto-refresh"
              className="accent-[#8cd6cb]"
            />
            <span className="uppercase tracking-wider">Auto-refresh</span>
          </label>

          {updatedLabel && (
            <span
              data-testid="topology-updated"
              title="Last successful refresh (UTC)"
              className="text-[10px] font-mono text-[#8d909b]"
            >
              {updatedLabel}
            </span>
          )}
        </div>

        {error && data.nodes.length > 0 && (
          <div
            data-testid="topology-refresh-warning"
            role="status"
            className="px-3 py-2 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[10px] font-mono text-[#ffd580] flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[14px]">warning</span>
            <span>Refresh failed: {error}. Showing the last successful graph.</span>
          </div>
        )}

        {loading ? (
          <div
            data-testid="topology-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the topology graph from the daemon…
          </div>
        ) : error && data.nodes.length === 0 ? (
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
        ) : view === 'map' ? (
          <div className="flex flex-col gap-2" data-testid="topology-map-panel">
            <TopologyCanvas layout={layout} />

            {layout.truncated && (
              <div
                data-testid="topology-truncation"
                className="px-3 py-2 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[10px] font-mono text-[#ffd580] flex items-center gap-2"
              >
                <span className="material-symbols-outlined text-[14px]">filter_alt</span>
                <span>
                  Map capped at {TOPOLOGY_LAYOUT_LIMITS.maxNodes} nodes and {TOPOLOGY_LAYOUT_LIMITS.maxEdges}{' '}
                  links (hosts first). Showing {layout.nodes.length} node{layout.nodes.length === 1 ? '' : 's'} and{' '}
                  {layout.edges.length} link{layout.edges.length === 1 ? '' : 's'}.
                </span>
              </div>
            )}

            <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
              <span>
                Canvas: {layout.nodes.length} of {mapData.nodes.length} node
                {mapData.nodes.length === 1 ? '' : 's'} • {layout.edges.length} link
                {layout.edges.length === 1 ? '' : 's'}
                {layout.droppedEdges > 0
                  ? ` • ${layout.droppedEdges} link${layout.droppedEdges === 1 ? '' : 's'} dropped without a known endpoint`
                  : ''}
              </span>
              <span>
                Caps: {TOPOLOGY_LAYOUT_LIMITS.maxNodes} nodes / {TOPOLOGY_LAYOUT_LIMITS.maxEdges} links
              </span>
            </div>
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
 * Datacenter-level topology page. Reads the read-only daemon route once on
 * mount, then every {@link TOPOLOGY_REFRESH_MS} while auto-refresh is on (and
 * the page is visible), plus on demand. A request generation counter drops
 * stale responses; all timer and DOM access stays inside effects so the view
 * is SSR-safe.
 */
export const TopologyView: React.FC = () => {
  const [data, setData] = useState<TopologyData>(EMPTY_TOPOLOGY_DATA);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState('');
  const [updatedAt, setUpdatedAt] = useState(0);
  const [autoRefresh, setAutoRefresh] = useState(true);
  const [pageVisible, setPageVisible] = useState(true);
  const generation = useRef(0);

  const load = useCallback(() => {
    const request = (generation.current = nextTopologyGeneration(generation.current));
    setRefreshing(true);
    safeFetchJson<unknown>('/api/topology', { timeoutMs: 15000 }).then(res => {
      // A slow older response must never replace newer data.
      if (!isTopologyGenerationCurrent(request, generation.current)) return;
      setRefreshing(false);
      setLoading(false);
      if (!res.success) {
        setError(res.error || 'Failed to load the topology graph from the daemon');
        return;
      }
      setData(parseTopologyResponse(res.data));
      setError('');
      setUpdatedAt(Math.floor(Date.now() / 1000));
    });
  }, []);

  // First fetch immediately on mount.
  useEffect(() => {
    load();
  }, [load]);

  // Pause polling while the tab is hidden. Guarded: SSR has no document.
  useEffect(() => {
    if (typeof document === 'undefined' || typeof document.addEventListener !== 'function') return;
    const sync = () => setPageVisible(!document.hidden);
    sync();
    document.addEventListener('visibilitychange', sync);
    return () => document.removeEventListener('visibilitychange', sync);
  }, []);

  // Poll while auto-refresh is on and the page is visible; cleanup clears it.
  useEffect(() => {
    if (!shouldPollTopology(autoRefresh, pageVisible)) return;
    if (typeof setInterval !== 'function') return;
    const interval = setInterval(load, TOPOLOGY_REFRESH_MS);
    return () => clearInterval(interval);
  }, [autoRefresh, pageVisible, load]);

  const handleAutoRefreshChange = (enabled: boolean) => {
    setAutoRefresh(enabled);
    // Resuming fetches once immediately; the polling effect then takes over.
    if (enabled) load();
  };

  return (
    <TopologyMap
      data={data}
      loading={loading}
      error={error}
      updatedAt={updatedAt}
      autoRefresh={autoRefresh}
      refreshing={refreshing}
      onRefresh={load}
      onAutoRefreshChange={handleAutoRefreshChange}
    />
  );
};

export default TopologyView;
