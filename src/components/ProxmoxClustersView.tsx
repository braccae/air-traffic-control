import React, { useEffect, useMemo, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Read-only cross-host Proxmox VE overview served by `GET /api/proxmox`.
 *
 * The daemon merges the cached `proxmox` section of every ATC host, so this
 * view never contacts a PVE endpoint and never mutates a cluster. Every field
 * except the identifying ones is optional on the wire: an older daemon may not
 * send newer fields, so {@link parseProxmoxResponse} normalizes everything and
 * never throws.
 */
export interface ProxmoxClusterNode {
  name: string;
  online: boolean;
  /** PVE health level; unknown enum text is kept as-is. */
  level: string;
  haState?: string;
  cpuCores: number;
  memUsed: number;
  memTotal: number;
  pveVersion?: string;
}

export interface ProxmoxHAResource {
  id: string;
  type: string;
  state: string;
  activeNode?: string;
  statusText?: string;
  error: boolean;
}

export interface ProxmoxMigration {
  taskId: string;
  type: string;
  vmid: number;
  vmName?: string;
  sourceNode?: string;
  targetNode?: string;
  running: boolean;
  failed: boolean;
  ok: boolean;
}

export interface ProxmoxGuests {
  vms: number;
  containers: number;
  running: number;
}

export interface ProxmoxCluster {
  endpoint: string;
  version?: string;
  release?: string;
  hostIds: string[];
  hostnames: string[];
  quorate: boolean;
  quorumKnown: boolean;
  nodes: ProxmoxClusterNode[];
  guests: ProxmoxGuests;
  haResources: ProxmoxHAResource[];
  migrations: ProxmoxMigration[];
  warnings: string[];
}

export interface ProxmoxSummary {
  clusters: number;
  hosts: number;
  nodes: number;
  nodesOnline: number;
  guests: number;
  guestsRunning: number;
  haResources: number;
  migrations: number;
  warnings: number;
}

export interface ProxmoxData {
  generatedAt?: string;
  readOnly: boolean;
  summary: ProxmoxSummary;
  clusters: ProxmoxCluster[];
  warnings: string[];
}

export const EMPTY_PROXMOX_SUMMARY: ProxmoxSummary = {
  clusters: 0,
  hosts: 0,
  nodes: 0,
  nodesOnline: 0,
  guests: 0,
  guestsRunning: 0,
  haResources: 0,
  migrations: 0,
  warnings: 0,
};

export const EMPTY_PROXMOX_DATA: ProxmoxData = {
  readOnly: true,
  summary: EMPTY_PROXMOX_SUMMARY,
  clusters: [],
  warnings: [],
};

/* ------------------------------------------------------------------ *
 * Defensive decoding helpers
 * ------------------------------------------------------------------ */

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

/** Finite, non-negative number; numeric strings are accepted, everything else is 0. */
function toNumber(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) return Math.max(0, value);
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) {
    return Math.max(0, Number(value));
  }
  return 0;
}

function toCount(value: unknown): number {
  return Math.trunc(toNumber(value));
}

function toBoolean(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'string') {
    const normalized = value.trim().toLowerCase();
    return normalized === 'true' || normalized === '1';
  }
  if (typeof value === 'number') return value === 1;
  return false;
}

/** String list with blanks dropped and duplicates removed, order preserved. */
function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<string>();
  const list: string[] = [];
  for (const entry of value) {
    const text = toText(entry);
    if (!text || seen.has(text)) continue;
    seen.add(text);
    list.push(text);
  }
  return list;
}

function optionalText(value: unknown): string | undefined {
  return toText(value) || undefined;
}

/** Prefer an explicit daemon number (including 0) and fall back when absent/garbage. */
function pickCount(value: unknown, fallback: number): number {
  if (typeof value === 'number' && Number.isFinite(value) && value >= 0) return Math.trunc(value);
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value)) && Number(value) >= 0) {
    return Math.trunc(Number(value));
  }
  return fallback;
}

/* ------------------------------------------------------------------ *
 * Parsers
 * ------------------------------------------------------------------ */

/** Tolerant parser for one cluster member. Nodes without a name are dropped. */
export function parseProxmoxNode(raw: unknown): ProxmoxClusterNode | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;
  return {
    name,
    online: toBoolean(obj.online),
    level: toText(obj.level),
    haState: optionalText(obj.haState),
    cpuCores: toCount(obj.cpuCores),
    memUsed: toNumber(obj.memUsed),
    memTotal: toNumber(obj.memTotal),
    pveVersion: optionalText(obj.pveVersion),
  };
}

/** Tolerant parser for one HA resource. Resources without an id are dropped. */
export function parseProxmoxHAResource(raw: unknown): ProxmoxHAResource | null {
  const obj = asRecord(raw);
  const id = toText(obj.id);
  if (!id) return null;
  return {
    id,
    type: toText(obj.type),
    state: toText(obj.state),
    activeNode: optionalText(obj.activeNode),
    statusText: optionalText(obj.statusText),
    error: toBoolean(obj.error),
  };
}

/** Tolerant parser for one migration task. Tasks without a task id are dropped. */
export function parseProxmoxMigration(raw: unknown): ProxmoxMigration | null {
  const obj = asRecord(raw);
  const taskId = toText(obj.taskId);
  if (!taskId) return null;
  return {
    taskId,
    type: toText(obj.type),
    vmid: toCount(obj.vmid),
    vmName: optionalText(obj.vmName),
    sourceNode: optionalText(obj.sourceNode),
    targetNode: optionalText(obj.targetNode),
    running: toBoolean(obj.running),
    failed: toBoolean(obj.failed),
    ok: toBoolean(obj.ok),
  };
}

/** Tolerant parser for one cluster. Clusters without an endpoint are dropped. */
export function parseProxmoxCluster(raw: unknown): ProxmoxCluster | null {
  const obj = asRecord(raw);
  const endpoint = toText(obj.endpoint);
  if (!endpoint) return null;

  const nodes = Array.isArray(obj.nodes)
    ? obj.nodes.map(parseProxmoxNode).filter((n): n is ProxmoxClusterNode => n !== null)
    : [];
  const haResources = Array.isArray(obj.haResources)
    ? obj.haResources.map(parseProxmoxHAResource).filter((r): r is ProxmoxHAResource => r !== null)
    : [];
  const migrations = Array.isArray(obj.migrations)
    ? obj.migrations.map(parseProxmoxMigration).filter((m): m is ProxmoxMigration => m !== null)
    : [];
  const guests = asRecord(obj.guests);

  return {
    endpoint,
    version: optionalText(obj.version),
    release: optionalText(obj.release),
    hostIds: toStringList(obj.hostIds),
    hostnames: toStringList(obj.hostnames),
    quorate: toBoolean(obj.quorate),
    quorumKnown: toBoolean(obj.quorumKnown),
    nodes,
    guests: {
      vms: toCount(guests.vms),
      containers: toCount(guests.containers),
      running: toCount(guests.running),
    },
    haResources,
    migrations,
    warnings: toStringList(obj.warnings),
  };
}

/** Summary recomputed from the cluster entries, used when the daemon omits it. */
export function computeProxmoxSummary(
  clusters: ProxmoxCluster[],
  warnings: string[] = [],
): ProxmoxSummary {
  const summary: ProxmoxSummary = { ...EMPTY_PROXMOX_SUMMARY, clusters: clusters.length };
  summary.warnings = warnings.length;
  for (const cluster of clusters) {
    summary.hosts += cluster.hostIds.length;
    summary.nodes += cluster.nodes.length;
    summary.nodesOnline += cluster.nodes.filter(node => node.online).length;
    summary.guests += cluster.guests.vms + cluster.guests.containers;
    summary.guestsRunning += cluster.guests.running;
    summary.haResources += cluster.haResources.length;
    summary.migrations += cluster.migrations.length;
  }
  return summary;
}

/**
 * Tolerant normalizer for the `/api/proxmox` payload. Accepts the
 * `{ success: true, ... }` envelope (fields at the top level or under `data`)
 * and a bare payload. Never throws: a daemon that is down, returns HTML or
 * omits fields all collapse to an empty overview.
 */
export function parseProxmoxResponse(raw: unknown): ProxmoxData {
  const obj = asRecord(raw);
  const payload =
    obj.clusters === undefined && obj.summary === undefined && obj.data !== undefined
      ? asRecord(obj.data)
      : obj;

  const clusters = Array.isArray(payload.clusters)
    ? payload.clusters.map(parseProxmoxCluster).filter((c): c is ProxmoxCluster => c !== null)
    : [];
  const warnings = toStringList(payload.warnings);
  const computed = computeProxmoxSummary(clusters, warnings);
  const summaryRaw = asRecord(payload.summary);

  return {
    generatedAt: optionalText(payload.generatedAt),
    readOnly: payload.readOnly === undefined ? true : toBoolean(payload.readOnly),
    summary: {
      clusters: pickCount(summaryRaw.clusters, computed.clusters),
      hosts: pickCount(summaryRaw.hosts, computed.hosts),
      nodes: pickCount(summaryRaw.nodes, computed.nodes),
      nodesOnline: pickCount(summaryRaw.nodesOnline, computed.nodesOnline),
      guests: pickCount(summaryRaw.guests, computed.guests),
      guestsRunning: pickCount(summaryRaw.guestsRunning, computed.guestsRunning),
      haResources: pickCount(summaryRaw.haResources, computed.haResources),
      migrations: pickCount(summaryRaw.migrations, computed.migrations),
      warnings: pickCount(summaryRaw.warnings, computed.warnings),
    },
    clusters,
    warnings,
  };
}

/* ------------------------------------------------------------------ *
 * Derived view helpers
 * ------------------------------------------------------------------ */

/** Clamped memory percentage for the bar; 0 when the total is unknown. */
export function memoryPercent(used: number, total: number): number {
  if (!Number.isFinite(total) || total <= 0 || !Number.isFinite(used) || used <= 0) return 0;
  return Math.min(100, Math.round((used / total) * 100));
}

/** Compact binary bytes, e.g. `1.5 GiB`, `512 MiB`; em dash when unknown. */
export function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0 || !Number.isFinite(bytes)) return '—';
  const mib = bytes / 1024 / 1024;
  if (mib >= 1024) {
    const gib = mib / 1024;
    return `${gib.toFixed(gib >= 10 ? 0 : 1)} GiB`;
  }
  return `${mib.toFixed(0)} MiB`;
}

export type QuorumStatus = 'quorate' | 'quorum-lost' | 'quorum-unknown';

/** Quorum badge state: unknown wins when the daemon could not read quorum. */
export function quorumStatus(cluster: Pick<ProxmoxCluster, 'quorate' | 'quorumKnown'>): QuorumStatus {
  if (!cluster.quorumKnown) return 'quorum-unknown';
  return cluster.quorate ? 'quorate' : 'quorum-lost';
}

export type MigrationStatus = 'running' | 'failed' | 'ok' | 'unknown';

/** Migration badge state; failed wins over running, then ok. */
export function migrationStatus(
  migration: Pick<ProxmoxMigration, 'running' | 'failed' | 'ok'>,
): MigrationStatus {
  if (migration.failed) return 'failed';
  if (migration.running) return 'running';
  if (migration.ok) return 'ok';
  return 'unknown';
}

function clusterSearchText(cluster: ProxmoxCluster): string {
  return [cluster.endpoint, ...cluster.nodes.map(node => node.name), ...cluster.haResources.map(res => res.id)]
    .join(' ')
    .toLowerCase();
}

/** Pure free-text filter: endpoint, node name or HA resource id. */
export function filterProxmoxClusters(clusters: ProxmoxCluster[], query = ''): ProxmoxCluster[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return clusters;
  return clusters.filter(cluster => clusterSearchText(cluster).includes(needle));
}

export interface SummaryStat {
  key: string;
  label: string;
  value: string;
  hint: string;
}

/** Summary cards, derived only from the daemon summary (or its computed fallback). */
export function buildSummaryStats(summary: ProxmoxSummary): SummaryStat[] {
  return [
    { key: 'clusters', label: 'Clusters', value: String(summary.clusters), hint: '' },
    { key: 'hosts', label: 'Hosts', value: String(summary.hosts), hint: 'ATC hosts merged' },
    {
      key: 'nodes-online',
      label: 'Nodes online',
      value: `${summary.nodesOnline}/${summary.nodes}`,
      hint: `${Math.max(0, summary.nodes - summary.nodesOnline)} offline`,
    },
    {
      key: 'guests-running',
      label: 'Guests running',
      value: `${summary.guestsRunning}/${summary.guests}`,
      hint: 'VMs + containers',
    },
    { key: 'ha-resources', label: 'HA resources', value: String(summary.haResources), hint: '' },
    { key: 'migrations', label: 'Migrations', value: String(summary.migrations), hint: 'recent tasks' },
    {
      key: 'warnings',
      label: 'Warnings',
      value: String(summary.warnings),
      hint: summary.warnings > 0 ? 'needs attention' : 'none',
    },
  ];
}

/* ------------------------------------------------------------------ *
 * Rendering
 * ------------------------------------------------------------------ */

const dash = <span className="text-[#575a68]">—</span>;

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

const mutedBadge = 'bg-[#1b1e31] text-[#8d909b] border-[#26293c]';
const okBadge = 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30';
const warnBadge = 'bg-[#2b2310] text-[#ffd479] border-[#ffd479]/30';
const errorBadge = 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30';

const levelClasses: Record<string, string> = {
  ok: okBadge,
  warning: warnBadge,
  error: errorBadge,
  offline: mutedBadge,
};

const levelClass = (level: string): string => levelClasses[level.trim().toLowerCase()] || mutedBadge;

const quorumClasses: Record<QuorumStatus, string> = {
  quorate: okBadge,
  'quorum-lost': errorBadge,
  'quorum-unknown': mutedBadge,
};

const quorumLabels: Record<QuorumStatus, string> = {
  quorate: 'Quorate',
  'quorum-lost': 'Quorum lost',
  'quorum-unknown': 'Quorum unknown',
};

const migrationClasses: Record<MigrationStatus, string> = {
  running: warnBadge,
  failed: errorBadge,
  ok: okBadge,
  unknown: mutedBadge,
};

const badgeBase = 'px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border';

const HA_PREVIEW_LIMIT = 8;

const WarningsBlock: React.FC<{
  warnings: string[];
  open: boolean;
  onToggle: () => void;
  testId: string;
  toggleTestId: string;
}> = ({ warnings, open, onToggle, testId, toggleTestId }) => {
  if (warnings.length === 0) return null;
  return (
    <div
      data-testid={testId}
      className="rounded border border-[#ffd479]/30 bg-[#2b2310]/40 px-2 py-1.5 flex flex-col gap-1"
    >
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        data-testid={toggleTestId}
        className="flex items-center gap-1.5 text-[10px] font-mono font-bold uppercase tracking-wider text-[#ffd479] cursor-pointer"
      >
        <span className="material-symbols-outlined text-[13px]">
          {open ? 'expand_less' : 'expand_more'}
        </span>
        Warnings ({warnings.length})
      </button>
      {open && (
        <ul className="flex flex-col gap-0.5 pl-5 list-disc">
          {warnings.map(warning => (
            <li key={warning} className="text-[10px] font-mono text-[#ffd479]">
              {warning}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
};

export interface ProxmoxClustersOverviewProps {
  data: ProxmoxData;
  loading?: boolean;
  error?: string;
  /** Refresh/retry handler owned by the fetching container. */
  onRefresh?: () => void;
  /** Seed the free-text filter (deep links and SSR tests). */
  initialQuery?: string;
  /** Cluster endpoints whose HA list starts expanded. */
  initialExpandedHa?: string[];
  /** Warning blocks that start open: `global` or a cluster endpoint. */
  initialOpenWarnings?: string[];
}

/**
 * Presentational cross-host overview. It takes already-parsed data plus the
 * loading/error flags, so it renders (and is asserted) without a DOM, fetch or
 * effects. The `initial*` props seed interactive state for deep links and SSR
 * tests; nothing reads `window` or `document` while rendering.
 */
export const ProxmoxClustersOverview: React.FC<ProxmoxClustersOverviewProps> = ({
  data,
  loading = false,
  error = '',
  onRefresh,
  initialQuery = '',
  initialExpandedHa = [],
  initialOpenWarnings = [],
}) => {
  const [query, setQuery] = useState(initialQuery);
  const [expandedHa, setExpandedHa] = useState<Set<string>>(() => new Set(initialExpandedHa));
  const [openWarnings, setOpenWarnings] = useState<Set<string>>(() => new Set(initialOpenWarnings));

  const visible = useMemo(() => filterProxmoxClusters(data.clusters, query), [data.clusters, query]);
  const stats = useMemo(() => buildSummaryStats(data.summary), [data.summary]);

  const toggle = (setter: React.Dispatch<React.SetStateAction<Set<string>>>, key: string) => {
    setter(prev => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="proxmox-clusters-view">
      {/* Header + aggregate stats */}
      <div
        className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
        data-testid="proxmox-summary"
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">hub</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Proxmox Clusters
            </h2>
            <span className={`${badgeBase} ${okBadge}`}>Read-only</span>
          </div>
          <div className="flex items-center gap-2">
            {data.generatedAt && (
              <span className="text-[10px] font-mono text-[#8d909b]">generated {data.generatedAt}</span>
            )}
            <button
              type="button"
              onClick={onRefresh}
              data-testid="proxmox-refresh"
              className="px-2.5 py-1.5 rounded text-[11px] font-mono border bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa] transition-colors cursor-pointer flex items-center gap-1"
            >
              <span className="material-symbols-outlined text-[14px]">refresh</span>
              Refresh
            </button>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-7 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.key}
              data-testid={`proxmox-summary-${stat.key}`}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5"
            >
              <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">
                {stat.label}
              </span>
              <div className="flex items-baseline gap-1.5">
                <span className="text-sm font-mono font-bold text-[#dfe1fa]">{stat.value}</span>
                {stat.hint && <span className="text-[9px] font-mono text-[#575a68]">{stat.hint}</span>}
              </div>
            </div>
          ))}
        </div>
      </div>

      {/* Global warnings, collapsible */}
      <WarningsBlock
        warnings={data.warnings}
        open={openWarnings.has('global')}
        onToggle={() => toggle(setOpenWarnings, 'global')}
        testId="proxmox-global-warnings"
        toggleTestId="proxmox-global-warnings-toggle"
      />

      {/* Single free-text filter */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[16px] text-[#8d909b]">search</span>
          <input
            type="text"
            value={query}
            onChange={event => setQuery(event.target.value)}
            placeholder="Filter by endpoint, node or HA resource id…"
            data-testid="proxmox-filter-query"
            className={`${filterInputClass} w-full`}
          />
        </div>

        {loading ? (
          <div
            data-testid="proxmox-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the Proxmox overview from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="proxmox-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex flex-wrap items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span className="flex-1 min-w-[180px]">{error}</span>
            <button
              type="button"
              onClick={onRefresh}
              data-testid="proxmox-retry"
              className="px-2 py-1 rounded border border-[#ffb4ab]/40 bg-[#311c1c] text-[#ffb4ab] text-[10px] font-mono uppercase cursor-pointer"
            >
              Retry
            </button>
          </div>
        ) : data.clusters.length === 0 ? (
          <div
            data-testid="proxmox-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No Proxmox clusters cached yet. A cluster appears here after a host's read-only Proxmox
            inventory has run.
          </div>
        ) : visible.length === 0 ? (
          <div
            data-testid="proxmox-no-matches"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No clusters match the current filter.
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {visible.map(cluster => {
              const quorum = quorumStatus(cluster);
              const haExpanded = expandedHa.has(cluster.endpoint);
              const haVisible = haExpanded
                ? cluster.haResources
                : cluster.haResources.slice(0, HA_PREVIEW_LIMIT);

              return (
                <div
                  key={cluster.endpoint}
                  data-testid="proxmox-cluster-card"
                  data-endpoint={cluster.endpoint}
                  className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-3"
                >
                  {/* Cluster identity */}
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <div className="flex flex-col gap-1 min-w-0">
                      <div className="flex flex-wrap items-center gap-2 min-w-0">
                        <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">hub</span>
                        <span
                          data-testid="proxmox-cluster-endpoint"
                          className="text-xs font-mono font-bold text-[#dfe1fa] truncate"
                          title={cluster.endpoint}
                        >
                          {cluster.endpoint}
                        </span>
                        <span
                          data-testid="proxmox-quorum-badge"
                          data-quorum={quorum}
                          className={`${badgeBase} ${quorumClasses[quorum]}`}
                        >
                          {quorumLabels[quorum]}
                        </span>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
                          version <span className="text-[#8cd6cb]">{cluster.version || 'unknown'}</span>
                        </span>
                        <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
                          release <span className="text-[#8cd6cb]">{cluster.release || 'unknown'}</span>
                        </span>
                        <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
                          guests{' '}
                          <span className="text-[#b0c9ff]">
                            {cluster.guests.running}/{cluster.guests.vms + cluster.guests.containers}
                          </span>
                        </span>
                        {cluster.hostnames.map(hostname => (
                          <span
                            key={hostname}
                            data-testid="proxmox-host-chip"
                            className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/30"
                          >
                            {hostname}
                          </span>
                        ))}
                      </div>
                    </div>
                  </div>

                  {/* Nodes */}
                  <div className="flex flex-col gap-1.5">
                    <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">
                      Nodes ({cluster.nodes.length})
                    </div>
                    {cluster.nodes.length === 0 ? (
                      <div className="text-[10px] font-mono text-[#575a68]">
                        No cluster nodes reported.
                      </div>
                    ) : (
                      <div className="overflow-x-auto rounded border border-[#26293c]">
                        <table className="w-full text-left border-collapse font-mono text-[11px]">
                          <thead>
                            <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                              <th className="py-1.5 px-2">Node</th>
                              <th className="py-1.5 px-2">Online</th>
                              <th className="py-1.5 px-2">Level</th>
                              <th className="py-1.5 px-2">HA state</th>
                              <th className="py-1.5 px-2">CPU</th>
                              <th className="py-1.5 px-2">Memory</th>
                              <th className="py-1.5 px-2">PVE</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[#26293c]/60">
                            {cluster.nodes.map(node => {
                              const pct = memoryPercent(node.memUsed, node.memTotal);
                              const level = node.level || 'unknown';
                              return (
                                <tr
                                  key={node.name}
                                  data-testid="proxmox-node-row"
                                  data-node-name={node.name}
                                >
                                  <td className="py-1.5 px-2 text-[#dfe1fa] font-bold">{node.name}</td>
                                  <td className="py-1.5 px-2">
                                    <span
                                      data-testid="proxmox-node-online"
                                      data-online={node.online ? 'true' : 'false'}
                                      title={node.online ? 'online' : 'offline'}
                                      className={`inline-block w-2 h-2 rounded-full ${
                                        node.online ? 'bg-[#8cd6cb]' : 'bg-[#575a68]'
                                      }`}
                                    />
                                  </td>
                                  <td className="py-1.5 px-2">
                                    <span
                                      data-testid="proxmox-node-level"
                                      data-level={level}
                                      className={`${badgeBase} ${levelClass(level)}`}
                                    >
                                      {level}
                                    </span>
                                  </td>
                                  <td className="py-1.5 px-2 text-[#c3c6d2]">
                                    {node.haState || dash}
                                  </td>
                                  <td className="py-1.5 px-2 text-[#c3c6d2]">{node.cpuCores}</td>
                                  <td className="py-1.5 px-2">
                                    <div className="flex items-center gap-1.5">
                                      <div
                                        data-testid="proxmox-node-memory-bar"
                                        data-percent={pct}
                                        role="img"
                                        aria-label={`memory ${pct}%`}
                                        className="h-1.5 w-20 rounded bg-[#26293c] overflow-hidden"
                                      >
                                        <div
                                          className={`h-full ${
                                            pct >= 90 ? 'bg-[#ffb4ab]' : pct >= 75 ? 'bg-[#ffd479]' : 'bg-[#8cd6cb]'
                                          }`}
                                          style={{ width: `${pct}%` }}
                                        />
                                      </div>
                                      <span className="text-[#8d909b] text-[10px]">
                                        {formatBytes(node.memUsed)} / {formatBytes(node.memTotal)}
                                      </span>
                                    </div>
                                  </td>
                                  <td className="py-1.5 px-2 text-[#8d909b]">
                                    {node.pveVersion || dash}
                                  </td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>

                  {/* HA resources */}
                  <div className="flex flex-col gap-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">
                        HA resources ({cluster.haResources.length})
                      </div>
                      {cluster.haResources.length > HA_PREVIEW_LIMIT && (
                        <button
                          type="button"
                          onClick={() => toggle(setExpandedHa, cluster.endpoint)}
                          data-testid="proxmox-ha-toggle"
                          aria-expanded={haExpanded}
                          className="text-[10px] font-mono text-[#b0c9ff] hover:text-[#dfe1fa] cursor-pointer"
                        >
                          {haExpanded ? 'Show fewer' : `Show all (${cluster.haResources.length})`}
                        </button>
                      )}
                    </div>
                    {cluster.haResources.length === 0 ? (
                      <div className="text-[10px] font-mono text-[#575a68]">
                        No HA resources; HA may be disabled.
                      </div>
                    ) : (
                      <div className="overflow-x-auto rounded border border-[#26293c]">
                        <table className="w-full text-left border-collapse font-mono text-[11px]">
                          <thead>
                            <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                              <th className="py-1.5 px-2">Resource</th>
                              <th className="py-1.5 px-2">Type</th>
                              <th className="py-1.5 px-2">State</th>
                              <th className="py-1.5 px-2">Active node</th>
                              <th className="py-1.5 px-2">Status</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[#26293c]/60">
                            {haVisible.map(resource => (
                              <tr
                                key={resource.id}
                                data-testid="proxmox-ha-row"
                                data-ha-id={resource.id}
                              >
                                <td className="py-1.5 px-2 text-[#dfe1fa] font-bold">{resource.id}</td>
                                <td className="py-1.5 px-2 text-[#8d909b]">{resource.type || dash}</td>
                                <td className="py-1.5 px-2 text-[#c3c6d2]">{resource.state || dash}</td>
                                <td className="py-1.5 px-2 text-[#b0c9ff]">
                                  {resource.activeNode || dash}
                                </td>
                                <td className="py-1.5 px-2">
                                  <div className="flex flex-wrap items-center gap-1">
                                    <span className="text-[#8d909b]">{resource.statusText || dash}</span>
                                    {resource.error && (
                                      <span
                                        data-testid="proxmox-ha-error"
                                        className={`${badgeBase} ${errorBadge}`}
                                      >
                                        error
                                      </span>
                                    )}
                                  </div>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>

                  {/* Migrations: API order (newest first) is preserved */}
                  <div className="flex flex-col gap-1.5">
                    <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">
                      Migrations ({cluster.migrations.length})
                    </div>
                    {cluster.migrations.length === 0 ? (
                      <div className="text-[10px] font-mono text-[#575a68]">
                        No recent migrations.
                      </div>
                    ) : (
                      <div className="flex flex-col gap-1">
                        {cluster.migrations.map(migration => {
                          const state = migrationStatus(migration);
                          const guest = migration.vmName
                            ? `${migration.vmid} · ${migration.vmName}`
                            : String(migration.vmid);
                          return (
                            <div
                              key={migration.taskId}
                              data-testid="proxmox-migration-row"
                              data-task-id={migration.taskId}
                              className="flex flex-wrap items-center gap-2 rounded border border-[#26293c] bg-[#121528] px-2 py-1 text-[10px] font-mono"
                            >
                              <span
                                data-testid="proxmox-migration-badge"
                                data-state={state}
                                className={`${badgeBase} ${migrationClasses[state]}`}
                              >
                                {state}
                              </span>
                              <span className="text-[#c3c6d2]">{migration.type || 'migration'}</span>
                              <span className="text-[#dfe1fa] font-bold">{guest}</span>
                              <span data-testid="proxmox-migration-route" className="text-[#8d909b]">
                                {migration.sourceNode || '?'} -&gt; {migration.targetNode || '?'}
                              </span>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  {/* Per-cluster warnings, collapsible */}
                  <WarningsBlock
                    warnings={cluster.warnings}
                    open={openWarnings.has(cluster.endpoint)}
                    onToggle={() => toggle(setOpenWarnings, cluster.endpoint)}
                    testId="proxmox-cluster-warnings"
                    toggleTestId="proxmox-cluster-warnings-toggle"
                  />
                </div>
              );
            })}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            Showing {visible.length} of {data.clusters.length} cluster
            {data.clusters.length === 1 ? '' : 's'}
          </span>
          <span>Read-only · gathered from cached Proxmox sections · no host or cluster is queried</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Datacenter-level Proxmox page. Fetches once on mount (and again on Refresh)
 * from the read-only daemon route and renders {@link ProxmoxClustersOverview};
 * all DOM access stays inside the effect so the view is SSR-safe.
 */
export const ProxmoxClustersView: React.FC = () => {
  const [data, setData] = useState<ProxmoxData>(EMPTY_PROXMOX_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [reloadToken, setReloadToken] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);

    safeFetchJson<unknown>('/api/proxmox', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load the Proxmox overview from the daemon');
        setLoading(false);
        return;
      }
      setData(parseProxmoxResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, [reloadToken]);

  return (
    <ProxmoxClustersOverview
      data={data}
      loading={loading}
      error={error}
      onRefresh={() => setReloadToken(token => token + 1)}
    />
  );
};

export default ProxmoxClustersView;
