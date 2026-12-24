import React, { useEffect, useMemo, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * IP address map (IPAM) as returned by `GET /api/ipam`.
 *
 * The daemon aggregates addresses from state it already cached (hosts,
 * interfaces/VM sections, container lists) and flags conflicts. Every field is
 * optional on the wire except the IP, because an older daemon may not send
 * newer fields yet; {@link parseIpamResponse} normalizes them.
 */
export interface IpamAddress {
  ip: string;
  mac?: string;
  nodeId: string;
  nodeName: string;
  datacenter?: string;
  source: string;
  interface?: string;
  owner?: string;
}

export interface IpamConflict {
  kind: string;
  value: string;
  owners: string[];
  addresses: IpamAddress[];
}

export interface IpamSkippedCount {
  reason: string;
  count: number;
}

/**
 * One CIDR derived from cached interface addresses. `observedUsed` counts
 * addresses ATC already knows about; it is an inventory lower bound, not a
 * scan of the subnet.
 */
export interface IpamSubnet {
  cidr: string;
  family: string;
  prefixLen: number;
  usableHosts: number;
  observedUsed: number;
  utilizationPct: number;
}

export interface IpamSummary {
  total: number;
  bySource: Record<string, number>;
  conflictCount: number;
  skipped: number;
  skippedByReason: IpamSkippedCount[];
  subnetCount?: number;
  truncatedSubnets?: number;
}

/** One observed neighbor row that nothing in the address map claims. */
export interface IpamDiscoveredDevice {
  ip: string;
  mac?: string;
  /** Most specific cached interface prefix containing the IP, as canonical CIDR. */
  segment?: string;
  /** 802.1Q hint parsed from an interface name; a hint, not an authoritative VLAN id. */
  vlan?: number;
  /** Reporting host display names, sorted and unique. */
  seenBy: string[];
  state?: string;
}

/** Aggregate of the neighbor reconciliation; `truncated` counts capped devices. */
export interface IpamDiscoverySummary {
  neighborCount: number;
  knownCount: number;
  unknownCount: number;
  truncated: number;
  skipped: number;
  skippedByReason: IpamSkippedCount[];
}

/** Cached ARP/NDP neighbors reconciled against the address map. */
export interface IpamDiscovery {
  unknownDevices: IpamDiscoveredDevice[];
  summary: IpamDiscoverySummary;
}

export interface IpamMapData {
  addresses: IpamAddress[];
  conflicts: IpamConflict[];
  subnets: IpamSubnet[];
  summary: IpamSummary;
  /** Additive block: absent on older daemons, always present on current ones. */
  discovery?: IpamDiscovery;
}

export const EMPTY_IPAM_SUMMARY: IpamSummary = {
  total: 0,
  bySource: {},
  conflictCount: 0,
  skipped: 0,
  skippedByReason: [],
  subnetCount: 0,
  truncatedSubnets: 0,
};

export const EMPTY_IPAM_DISCOVERY: IpamDiscovery = {
  unknownDevices: [],
  summary: {
    neighborCount: 0,
    knownCount: 0,
    unknownCount: 0,
    truncated: 0,
    skipped: 0,
    skippedByReason: [],
  },
};

export const EMPTY_IPAM_DATA: IpamMapData = {
  addresses: [],
  conflicts: [],
  subnets: [],
  summary: EMPTY_IPAM_SUMMARY,
  discovery: EMPTY_IPAM_DISCOVERY,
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

/** Tolerant parser for one address row. Rows without an IP are dropped. */
export function parseIpamAddress(raw: unknown): IpamAddress | null {
  const obj = asRecord(raw);
  const ip = toText(obj.ip);
  if (!ip) return null;
  return {
    ip,
    mac: toText(obj.mac) || undefined,
    nodeId: toText(obj.nodeId),
    nodeName: toText(obj.nodeName),
    datacenter: toText(obj.datacenter) || undefined,
    source: toLabel(obj.source) || 'unknown',
    interface: toText(obj.interface) || undefined,
    owner: toText(obj.owner) || undefined,
  };
}

/** Tolerant parser for one conflict group. Groups without a value are dropped. */
export function parseIpamConflict(raw: unknown): IpamConflict | null {
  const obj = asRecord(raw);
  const value = toText(obj.value);
  if (!value) return null;
  const owners = Array.isArray(obj.owners) ? obj.owners.map(toText).filter(Boolean) : [];
  const addresses = Array.isArray(obj.addresses)
    ? obj.addresses.map(parseIpamAddress).filter((a): a is IpamAddress => a !== null)
    : [];
  return {
    kind: toLabel(obj.kind) || 'ip',
    value,
    owners,
    addresses,
  };
}

/** Tolerant parser for one subnet row. Rows without a CIDR are dropped. */
export function parseIpamSubnet(raw: unknown): IpamSubnet | null {
  const obj = asRecord(raw);
  const cidr = toText(obj.cidr);
  if (!cidr) return null;
  const whole = (value: unknown): number => Math.max(0, Math.trunc(toNumber(value)));
  const pct = toNumber(obj.utilizationPct);
  return {
    cidr,
    family: toLabel(obj.family) || 'ipv4',
    prefixLen: Math.min(128, whole(obj.prefixLen)),
    usableHosts: whole(obj.usableHosts),
    observedUsed: whole(obj.observedUsed),
    utilizationPct: Number.isFinite(pct) ? Math.min(100, Math.max(0, pct)) : 0,
  };
}

/**
 * Tolerant parser for one unknown device. Rows without an IP are dropped;
 * `seenBy` keeps only non-empty strings, deduped and sorted for determinism.
 * `segment` is kept only as a non-empty string and `vlan` only as an integer in
 * 1..4094: anything else is dropped, never coerced.
 */
export function parseIpamDiscoveredDevice(raw: unknown): IpamDiscoveredDevice | null {
  const obj = asRecord(raw);
  const ip = toText(obj.ip);
  if (!ip) return null;
  const seenBy = Array.isArray(obj.seenBy)
    ? Array.from(new Set(obj.seenBy.map(toLabel).filter(Boolean))).sort()
    : [];
  const segment = toLabel(obj.segment);
  const vlan =
    typeof obj.vlan === 'number' && Number.isInteger(obj.vlan) && obj.vlan >= 1 && obj.vlan <= 4094
      ? obj.vlan
      : undefined;
  return {
    ip,
    mac: toText(obj.mac) || undefined,
    ...(segment ? { segment } : {}),
    ...(vlan !== undefined ? { vlan } : {}),
    seenBy,
    state: toText(obj.state) || undefined,
  };
}

/**
 * Tolerant normalizer for the additive `discovery` block. Never throws: a
 * missing block, wrong member types or garbage all collapse to the empty shape,
 * and every count is a non-negative integer.
 */
export function parseIpamDiscovery(raw: unknown): IpamDiscovery {
  const obj = asRecord(raw);
  const summaryRaw = asRecord(obj.summary);
  const whole = (value: unknown): number => Math.max(0, Math.trunc(toNumber(value)));

  const unknownDevices = Array.isArray(obj.unknownDevices)
    ? obj.unknownDevices
        .map(parseIpamDiscoveredDevice)
        .filter((device): device is IpamDiscoveredDevice => device !== null)
    : [];
  const skippedByReason = Array.isArray(summaryRaw.skippedByReason)
    ? summaryRaw.skippedByReason
        .map(entry => {
          const e = asRecord(entry);
          return { reason: toText(e.reason), count: whole(e.count) };
        })
        .filter(entry => entry.reason && entry.count > 0)
    : [];

  return {
    unknownDevices,
    summary: {
      neighborCount: whole(summaryRaw.neighborCount),
      knownCount: whole(summaryRaw.knownCount),
      unknownCount: whole(summaryRaw.unknownCount),
      truncated: whole(summaryRaw.truncated),
      skipped: whole(summaryRaw.skipped),
      skippedByReason,
    },
  };
}

/** Devices of one discovered segment; `segment` is empty for unmatched devices. */
export interface IpamDiscoveryGroup {
  segment: string;
  /** Smallest non-zero VLAN hint in the group, 0 when none is known. */
  vlan: number;
  devices: IpamDiscoveredDevice[];
}

/**
 * Groups discovered devices by segment, preserving the API order inside each
 * group. Groups are ordered by VLAN ascending with VLAN-less groups last, then
 * by segment; devices without a segment collect under `Other networks`.
 */
export function groupDiscoveredDevices(devices: IpamDiscoveredDevice[]): IpamDiscoveryGroup[] {
  const bySegment = new Map<string, IpamDiscoveryGroup>();
  for (const device of devices) {
    const segment = device.segment || '';
    let group = bySegment.get(segment);
    if (!group) {
      group = { segment, vlan: 0, devices: [] };
      bySegment.set(segment, group);
    }
    if (device.vlan && (group.vlan === 0 || device.vlan < group.vlan)) {
      group.vlan = device.vlan;
    }
    group.devices.push(device);
  }

  const groups = Array.from(bySegment.values());
  groups.sort((a, b) => {
    if (a.vlan !== b.vlan) {
      if (a.vlan === 0) return 1;
      if (b.vlan === 0) return -1;
      return a.vlan - b.vlan;
    }
    if (a.segment === b.segment) return 0;
    return a.segment < b.segment ? -1 : 1;
  });
  return groups;
}

/** Heading for one group: `VLAN <n> · <segment>`, `<segment>` or `Other networks`. */
export function discoveryGroupLabel(group: IpamDiscoveryGroup): string {
  if (!group.segment) return 'Other networks';
  return group.vlan > 0 ? `VLAN ${group.vlan} · ${group.segment}` : group.segment;
}

/**
 * Tolerant normalizer for the `/api/ipam` payload. Never throws: a daemon that
 * is down, returns HTML or omits fields all collapse to an empty map.
 */
export function parseIpamResponse(raw: unknown): IpamMapData {
  const obj = asRecord(raw);

  const addresses = Array.isArray(obj.addresses)
    ? obj.addresses.map(parseIpamAddress).filter((a): a is IpamAddress => a !== null)
    : [];
  const conflicts = Array.isArray(obj.conflicts)
    ? obj.conflicts.map(parseIpamConflict).filter((c): c is IpamConflict => c !== null)
    : [];
  const subnets = Array.isArray(obj.subnets)
    ? obj.subnets.map(parseIpamSubnet).filter((s): s is IpamSubnet => s !== null)
    : [];

  const summaryRaw = asRecord(obj.summary);
  const bySource: Record<string, number> = {};
  for (const [key, value] of Object.entries(asRecord(summaryRaw.bySource))) {
    const count = toNumber(value);
    if (key && count > 0) bySource[key] = count;
  }
  const skippedByReason = Array.isArray(summaryRaw.skippedByReason)
    ? summaryRaw.skippedByReason
        .map(entry => {
          const e = asRecord(entry);
          return { reason: toText(e.reason), count: toNumber(e.count) };
        })
        .filter(entry => entry.reason && entry.count > 0)
    : [];

  return {
    addresses,
    conflicts,
    subnets,
    summary: {
      total: toNumber(summaryRaw.total) || addresses.length,
      bySource,
      conflictCount: toNumber(summaryRaw.conflictCount) || conflicts.length,
      skipped: toNumber(summaryRaw.skipped),
      skippedByReason,
      subnetCount: toNumber(summaryRaw.subnetCount) || subnets.length,
      truncatedSubnets: toNumber(summaryRaw.truncatedSubnets),
    },
    discovery: parseIpamDiscovery(obj.discovery),
  };
}

/** Stable identity for an address row, shared by filters and conflict lookup. */
export function addressKey(address: IpamAddress): string {
  return [
    address.ip,
    address.source,
    address.owner || '',
    address.interface || '',
    address.nodeId,
  ].join('|');
}

/** Keys of every address that participates in a conflict group. */
export function conflictedAddressKeys(conflicts: IpamConflict[]): Set<string> {
  const keys = new Set<string>();
  for (const conflict of conflicts) {
    for (const address of conflict.addresses) {
      keys.add(addressKey(address));
    }
  }
  return keys;
}

export interface IpamFilters {
  query?: string;
  /** Exact source match; empty or `all` keeps every source. */
  source?: string;
  /** Exact datacenter match; empty or `all` keeps every datacenter. */
  datacenter?: string;
  conflictsOnly?: boolean;
}

/** Pure filter used by the table. Exported so it is testable without a DOM. */
export function filterIpamAddresses(
  addresses: IpamAddress[],
  filters: IpamFilters = {},
  conflicts: IpamConflict[] = [],
): IpamAddress[] {
  const query = (filters.query || '').trim().toLowerCase();
  const source = filters.source && filters.source !== 'all' ? filters.source : '';
  const datacenter = filters.datacenter && filters.datacenter !== 'all' ? filters.datacenter : '';
  const conflicted = filters.conflictsOnly ? conflictedAddressKeys(conflicts) : null;

  return addresses.filter(address => {
    if (source && address.source !== source) return false;
    if (datacenter && (address.datacenter || '') !== datacenter) return false;
    if (conflicted && !conflicted.has(addressKey(address))) return false;
    if (!query) return true;
    return [
      address.ip,
      address.mac,
      address.nodeName,
      address.nodeId,
      address.source,
      address.interface,
      address.owner,
      address.datacenter,
    ].some(value => (value || '').toLowerCase().includes(query));
  });
}

/** Sorted distinct sources present in the map. */
export function listIpamSources(addresses: IpamAddress[]): string[] {
  return Array.from(new Set(addresses.map(a => a.source).filter(Boolean))).sort();
}

/** Sorted distinct datacenters present in the map. */
export function listIpamDatacenters(addresses: IpamAddress[]): string[] {
  return Array.from(new Set(addresses.map(a => a.datacenter || '').filter(Boolean))).sort();
}

/** Human label for a source id (`tailscale` -> `Tailscale`). */
export function formatIpamSource(source: string): string {
  if (!source) return 'Unknown';
  return source.charAt(0).toUpperCase() + source.slice(1);
}

const SOURCE_TONES: Record<string, string> = {
  host: 'bg-[#182030] text-[#b0c9ff] border-[#b0c9ff]/30',
  tailscale: 'bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30',
  interface: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
  vm: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  lease: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/30',
  container: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
};

/** Badge tone for a source; unknown sources fall back to the neutral chip. */
export function sourceTone(source: string): string {
  return SOURCE_TONES[source] || SOURCE_TONES.container;
}

const cellDash = <span className="text-[#575a68]">—</span>;

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

/**
 * Presentational address map. Takes already-parsed data plus the loading/error
 * flags so it renders (and is asserted) without a DOM, fetch or effects.
 */
export const IpamAddressMap: React.FC<{
  data: IpamMapData;
  loading?: boolean;
  error?: string;
}> = ({ data, loading = false, error = '' }) => {
  const [query, setQuery] = useState('');
  const [source, setSource] = useState('all');
  const [datacenter, setDatacenter] = useState('all');
  const [conflictsOnly, setConflictsOnly] = useState(false);

  const sources = useMemo(() => listIpamSources(data.addresses), [data.addresses]);
  const datacenters = useMemo(() => listIpamDatacenters(data.addresses), [data.addresses]);
  const conflicted = useMemo(() => conflictedAddressKeys(data.conflicts), [data.conflicts]);
  const visible = useMemo(
    () => filterIpamAddresses(data.addresses, { query, source, datacenter, conflictsOnly }, data.conflicts),
    [data.addresses, data.conflicts, query, source, datacenter, conflictsOnly],
  );

  // Discovery is a separate reconciliation view: it is independent of the
  // address filters above and only renders when there is something to say.
  const discovery = data.discovery ?? EMPTY_IPAM_DISCOVERY;
  const hasDiscovery = discovery.summary.neighborCount > 0 || discovery.unknownDevices.length > 0;
  // Older daemons send no segment at all: keep the flat table then, and group
  // only when the payload actually carries a segment.
  const discoveryGroups = discovery.unknownDevices.some(device => device.segment)
    ? groupDiscoveredDevices(discovery.unknownDevices)
    : null;

  const discoveryRow = (device: IpamDiscoveredDevice, key: string) => (
    <tr key={key} data-testid="ipam-discovery-row" className="hover:bg-[#171a2d]/60">
      <td className="py-2 px-3 font-bold text-[#dfe1fa]">{device.ip}</td>
      <td className="py-2 px-3 text-[#c3c6d2]">{device.mac || cellDash}</td>
      <td className="py-2 px-3 text-[#b0c9ff]">{device.seenBy.join(', ') || cellDash}</td>
      <td className="py-2 px-3 text-[#8d909b]">{device.state || cellDash}</td>
    </tr>
  );

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="ipam-view">
      {/* Aggregate stats */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">lan</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Address Inventory</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>

          <div className="flex items-center gap-2">
            <div className="px-3 py-1.5 rounded-md bg-[#171a2d] border border-[#26293c] flex items-center gap-2 text-xs font-mono">
              <span className="text-[#8d909b]">ADDRESSES:</span>
              <span className="font-bold text-[#8cd6cb]">{data.summary.total}</span>
            </div>
            <div
              className={`px-3 py-1.5 rounded-md border flex items-center gap-2 text-xs font-mono ${
                data.summary.conflictCount > 0
                  ? 'bg-[#311c1c] border-[#ffb4ab]/40 text-[#ffb4ab]'
                  : 'bg-[#171a2d] border-[#26293c] text-[#8d909b]'
              }`}
            >
              <span>CONFLICTS:</span>
              <span className="font-bold">{data.summary.conflictCount}</span>
            </div>
            <a
              href="/api/ipam/export"
              download
              data-testid="ipam-export-csv"
              className="px-2.5 py-1.5 rounded-md bg-[#171a2d] border border-[#313447] text-[11px] font-mono text-[#b0c9ff] hover:bg-[#26293c] hover:text-[#dfe1fa] transition-colors"
            >
              Export CSV
            </a>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-4 gap-2 pt-2 border-t border-[#26293c]/60">
          {[
            { label: 'Hosts', value: data.summary.bySource.host || 0, color: 'text-[#b0c9ff]' },
            { label: 'Tailscale', value: data.summary.bySource.tailscale || 0, color: 'text-[#d9b9ff]' },
            { label: 'Interfaces', value: data.summary.bySource.interface || 0, color: 'text-[#8cd6cb]' },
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
      </div>

      {/* Conflicts */}
      {data.conflicts.length > 0 && (
        <div
          className="rounded-lg bg-[#121528] border border-[#ffb4ab]/30 p-4 shadow-md flex flex-col gap-2"
          data-testid="ipam-conflicts"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffb4ab]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Conflicts ({data.conflicts.length})
            </h2>
            <span className="text-[10px] font-mono text-[#8d909b]">same address or MAC claimed by different owners</span>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
            {data.conflicts.map(conflict => (
              <div
                key={`${conflict.kind}:${conflict.value}`}
                data-testid={`ipam-conflict-${conflict.kind}-${conflict.value}`}
                className="p-2.5 rounded bg-[#171a2d] border border-[#ffb4ab]/30 flex flex-col gap-1 font-mono text-[11px]"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="px-1.5 py-0.5 rounded text-[10px] font-bold bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 uppercase">
                    {conflict.kind}
                  </span>
                  <span className="text-[#f0f2ff] font-bold truncate" title={conflict.value}>
                    {conflict.value}
                  </span>
                </div>
                <div className="text-[#8d909b] truncate" title={conflict.owners.join(', ')}>
                  claimed by <span className="text-[#ffd580]">{conflict.owners.join(', ') || 'unknown'}</span>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Subnets */}
      {data.subnets.length > 0 && (
        <div
          className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
          data-testid="ipam-subnets"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">account_tree</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Subnets ({data.subnets.length})
            </h2>
            {(data.summary.truncatedSubnets || 0) > 0 && (
              <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30">
                +{data.summary.truncatedSubnets} over the cap
              </span>
            )}
          </div>

          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table className="w-full text-left border-collapse font-mono text-xs">
              <thead>
                <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                  <th className="py-2 px-3">CIDR</th>
                  <th className="py-2 px-3">Family</th>
                  <th className="py-2 px-3">Observed / usable</th>
                  <th className="py-2 px-3">Utilization</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {data.subnets.map(subnet => {
                  // IPv6 (and any block without a safe host count) shows
                  // observed usage only: a percentage would be meaningless.
                  const showPct = subnet.family === 'ipv4' && subnet.usableHosts > 0;
                  const pct = Math.min(100, Math.max(0, subnet.utilizationPct));
                  return (
                    <tr key={subnet.cidr} data-testid="ipam-subnet-row" className="hover:bg-[#171a2d]/60">
                      <td className="py-2 px-3 font-bold text-[#dfe1fa]">{subnet.cidr}</td>
                      <td className="py-2 px-3">
                        <span
                          className={`px-1.5 py-0.5 rounded text-[10px] font-bold border ${
                            subnet.family === 'ipv6' ? SOURCE_TONES.tailscale : SOURCE_TONES.interface
                          }`}
                        >
                          {subnet.family}
                        </span>
                      </td>
                      <td className="py-2 px-3 text-[#c3c6d2]">
                        {subnet.observedUsed}
                        {showPct ? <span className="text-[#575a68]"> / {subnet.usableHosts}</span> : null}
                      </td>
                      <td className="py-2 px-3">
                        {showPct ? (
                          <div className="flex items-center gap-2" data-testid="ipam-subnet-utilization">
                            <div className="h-1.5 w-24 rounded bg-[#26293c] overflow-hidden">
                              <div className="h-full bg-[#8cd6cb]" style={{ width: `${pct}%` }} />
                            </div>
                            <span className="text-[#8cd6cb]">{pct.toFixed(1)}%</span>
                          </div>
                        ) : (
                          cellDash
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>

          <div className="text-[10px] font-mono text-[#8d909b]">
            Observed from ATC inventory (cached host, interface, VM and container records) — not a subnet scan.
          </div>
        </div>
      )}

      {/* Discovered devices (ARP/NDP neighbors not in the address map) */}
      {hasDiscovery && (
        <div
          className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
          data-testid="ipam-discovery"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">radar</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Discovered Devices ({discovery.unknownDevices.length})
            </h2>
            <span className="text-[10px] font-mono text-[#8d909b]">
              observed neighbors nothing in the map claims
            </span>
          </div>

          <div
            data-testid="ipam-discovery-summary"
            className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] font-mono text-[#c3c6d2]"
          >
            <span>{discovery.summary.neighborCount} neighbor rows</span>
            <span className="text-[#575a68]">·</span>
            <span>{discovery.summary.knownCount} known</span>
            <span className="text-[#575a68]">·</span>
            <span className="text-[#ffd580]">{discovery.summary.unknownCount} unknown</span>
            {discovery.summary.truncated > 0 && (
              <>
                <span className="text-[#575a68]">·</span>
                <span className="text-[#ffb4ab]">{discovery.summary.truncated} not shown</span>
              </>
            )}
            {discovery.summary.skipped > 0 && (
              <>
                <span className="text-[#575a68]">·</span>
                <span>{discovery.summary.skipped} skipped</span>
                {discovery.summary.skippedByReason.map(entry => (
                  <span
                    key={entry.reason}
                    className="px-1.5 py-0.5 rounded text-[10px] bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30"
                  >
                    {entry.reason}: {entry.count}
                  </span>
                ))}
              </>
            )}
          </div>

          {discovery.unknownDevices.length === 0 ? (
            <div
              data-testid="ipam-discovery-empty"
              className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
            >
              No unknown devices - every observed neighbor matches a known address.
            </div>
          ) : (
            <div className="overflow-x-auto rounded border border-[#26293c]">
              <table className="w-full text-left border-collapse font-mono text-xs">
                <thead>
                  <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                    <th className="py-2 px-3">IP</th>
                    <th className="py-2 px-3">MAC</th>
                    <th className="py-2 px-3">Seen by</th>
                    <th className="py-2 px-3">State</th>
                  </tr>
                </thead>
                {discoveryGroups ? (
                  discoveryGroups.map(group => (
                    <tbody key={group.segment || 'other'} className="divide-y divide-[#26293c]/60">
                      <tr data-testid="ipam-discovery-group" className="bg-[#171a2d]/80">
                        <td colSpan={4} className="py-2 px-3 text-[10px] font-bold uppercase tracking-wider text-[#8cd6cb]">
                          {`${discoveryGroupLabel(group)} (${group.devices.length})`}
                        </td>
                      </tr>
                      {group.devices.map((device, index) =>
                        discoveryRow(device, `${group.segment}|${device.ip}|${device.mac || ''}|${index}`),
                      )}
                    </tbody>
                  ))
                ) : (
                  <tbody className="divide-y divide-[#26293c]/60">
                    {discovery.unknownDevices.map((device, index) =>
                      discoveryRow(device, `${device.ip}|${device.mac || ''}|${index}`),
                    )}
                  </tbody>
                )}
              </table>
            </div>
          )}

          <div className="text-[10px] font-mono text-[#8d909b]">
            Observed from cached ARP/NDP neighbor rows - not a scan, ping sweep or reservation.
          </div>
        </div>
      )}

      {/* Filters + table */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
            <span className="material-symbols-outlined text-[16px] text-[#8d909b]">search</span>
            <input
              type="text"
              value={query}
              onChange={e => setQuery(e.target.value)}
              placeholder="Filter IP, MAC, node, owner, interface…"
              data-testid="ipam-filter-query"
              className={`${filterInputClass} w-full`}
            />
          </div>

          <select
            value={source}
            onChange={e => setSource(e.target.value)}
            data-testid="ipam-filter-source"
            className={filterInputClass}
            aria-label="Filter by source"
          >
            <option value="all">All sources</option>
            {sources.map(s => (
              <option key={s} value={s}>
                {formatIpamSource(s)}
              </option>
            ))}
          </select>

          <select
            value={datacenter}
            onChange={e => setDatacenter(e.target.value)}
            data-testid="ipam-filter-datacenter"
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

          <button
            type="button"
            onClick={() => setConflictsOnly(prev => !prev)}
            aria-pressed={conflictsOnly}
            data-testid="ipam-filter-conflicts"
            className={`px-2.5 py-1.5 rounded text-[11px] font-mono border transition-colors cursor-pointer ${
              conflictsOnly
                ? 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/40'
                : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
            }`}
          >
            Conflicts only
          </button>
        </div>

        {loading ? (
          <div
            data-testid="ipam-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the address map from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="ipam-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.addresses.length === 0 ? (
          <div
            data-testid="ipam-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No addresses recorded yet. Hosts appear once the inventory has at least one IP, Tailscale address or
            probed interface.
          </div>
        ) : visible.length === 0 ? (
          <div
            data-testid="ipam-no-matches"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No addresses match the current filters.
          </div>
        ) : (
          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table className="w-full text-left border-collapse font-mono text-xs">
              <thead>
                <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                  <th className="py-2 px-3">IP address</th>
                  <th className="py-2 px-3">MAC</th>
                  <th className="py-2 px-3">Node</th>
                  <th className="py-2 px-3">Source</th>
                  <th className="py-2 px-3">Interface / Owner</th>
                  <th className="py-2 px-3">Datacenter</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {visible.map(address => {
                  const key = addressKey(address);
                  const isConflicted = conflicted.has(key);
                  return (
                    <tr
                      key={key}
                      data-testid="ipam-address-row"
                      data-address-key={key}
                      className={`transition-colors ${isConflicted ? 'bg-[#311c1c]/30 hover:bg-[#311c1c]/50' : 'hover:bg-[#171a2d]/60'}`}
                    >
                      <td className="py-2 px-3 font-bold text-[#dfe1fa]">
                        <div className="flex items-center gap-1.5">
                          <span>{address.ip}</span>
                          {isConflicted && (
                            <span
                              data-testid="ipam-conflict-badge"
                              className="px-1 py-0.2 rounded text-[9px] font-bold bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30"
                            >
                              CONFLICT
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="py-2 px-3 text-[#c3c6d2]">{address.mac || cellDash}</td>
                      <td className="py-2 px-3 text-[#b0c9ff]">
                        {address.nodeName || address.nodeId || cellDash}
                      </td>
                      <td className="py-2 px-3">
                        <span className={`px-1.5 py-0.5 rounded text-[10px] font-bold border ${sourceTone(address.source)}`}>
                          {formatIpamSource(address.source)}
                        </span>
                      </td>
                      <td className="py-2 px-3 text-[#c3c6d2]">
                        {address.interface && <span className="text-[#8cd6cb]">{address.interface}</span>}
                        {address.interface && address.owner && <span className="text-[#575a68]"> · </span>}
                        {address.owner || (!address.interface ? cellDash : null)}
                      </td>
                      <td className="py-2 px-3 text-[#8d909b]">{address.datacenter || cellDash}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            Showing {visible.length} of {data.addresses.length} address{data.addresses.length === 1 ? '' : 'es'}
            {data.summary.skipped > 0 ? ` • ${data.summary.skipped} entr${data.summary.skipped === 1 ? 'y' : 'ies'} skipped without an address` : ''}
          </span>
          <span>Read-only • gathered from cached host, interface, VM and container state • no host is probed</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Datacenter-level IPAM page. Fetches once from the read-only daemon route and
 * renders {@link IpamAddressMap}; all DOM access stays inside the effect so the
 * view is SSR-safe.
 */
export const IpamView: React.FC = () => {
  const [data, setData] = useState<IpamMapData>(EMPTY_IPAM_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/ipam', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load the address map from the daemon');
        setLoading(false);
        return;
      }
      setData(parseIpamResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <IpamAddressMap data={data} loading={loading} error={error} />;
};

export default IpamView;
