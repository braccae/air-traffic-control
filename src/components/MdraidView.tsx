import React, { useEffect, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Cross-host Linux md software RAID overview as returned by `GET /api/mdraid`.
 *
 * The daemon aggregates the cached `mdraid` section of every host (written by
 * the read-only `storage/mdraid` plugin) and never probes a host itself. Every
 * field is optional on the wire because an older daemon may omit newer fields;
 * {@link parseMdraidResponse} normalizes them and never throws.
 */
export interface MdraidMember {
  device: string;
  slot: number;
  failed: boolean;
  spare: boolean;
  replacement: boolean;
}

export interface MdraidRebuild {
  action: string;
  percent: number;
  finishMinutes: number;
  speed: string;
}

export interface MdraidArray {
  name: string;
  level: string;
  state: string[];
  raidDevices: number;
  workingDevices: number;
  failedDevices: number;
  spareDevices: number;
  degraded: boolean;
  sizeBlocks: number;
  rebuild?: MdraidRebuild;
  devices: MdraidMember[];
}

export interface MdraidHost {
  hostId: string;
  hostname: string;
  datacenter?: string;
  arrays: MdraidArray[];
  warnings: string[];
}

export interface MdraidTotals {
  hosts: number;
  hostsWithArrays: number;
  arrays: number;
  degraded: number;
  rebuilding: number;
  failedDevices: number;
  healthy: number;
}

export interface MdraidData {
  hosts: MdraidHost[];
  totals: MdraidTotals;
  warnings: string[];
}

export const EMPTY_MDRAID_TOTALS: MdraidTotals = {
  hosts: 0,
  hostsWithArrays: 0,
  arrays: 0,
  degraded: 0,
  rebuilding: 0,
  failedDevices: 0,
  healthy: 0,
};

export const EMPTY_MDRAID_DATA: MdraidData = {
  hosts: [],
  totals: EMPTY_MDRAID_TOTALS,
  warnings: [],
};

export type MdraidSeverity = 'critical' | 'warning' | 'ok';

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

function toCount(value: unknown): number {
  return Math.max(0, Math.trunc(toNumber(value)));
}

function toTextList(value: unknown): string[] {
  if (Array.isArray(value)) {
    return value
      .filter((entry): entry is string => typeof entry === 'string')
      .map(entry => entry.trim())
      .filter(Boolean);
  }
  if (typeof value === 'string') {
    return value
      .split(/[\s,]+/)
      .map(part => part.trim())
      .filter(Boolean);
  }
  return [];
}

/** Tolerant parser for one member; entries without a device name are dropped. */
export function parseMdraidMember(raw: unknown): MdraidMember | null {
  const obj = asRecord(raw);
  const device = toText(obj.device);
  if (!device) return null;
  return {
    device,
    slot: toCount(obj.slot),
    failed: obj.failed === true,
    spare: obj.spare === true,
    replacement: obj.replacement === true,
  };
}

/** Tolerant parser for one rebuild block; an empty block becomes undefined. */
export function parseMdraidRebuild(raw: unknown): MdraidRebuild | undefined {
  const obj = asRecord(raw);
  const rebuild: MdraidRebuild = {
    action: toText(obj.action),
    percent: toNumber(obj.percent),
    finishMinutes: toNumber(obj.finishMinutes),
    speed: toText(obj.speed),
  };
  if (!rebuild.action && rebuild.percent <= 0 && rebuild.finishMinutes <= 0 && !rebuild.speed) {
    return undefined;
  }
  return rebuild;
}

/** Tolerant parser for one array; arrays without a name are dropped. */
export function parseMdraidArray(raw: unknown): MdraidArray | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;

  const raidDevices = toCount(obj.raidDevices);
  const workingDevices = toCount(obj.workingDevices);
  const devices = Array.isArray(obj.devices)
    ? obj.devices
        .map(parseMdraidMember)
        .filter((member): member is MdraidMember => member !== null)
        .sort((a, b) => a.slot - b.slot || a.device.localeCompare(b.device))
    : [];

  return {
    name,
    level: toText(obj.level),
    state: toTextList(obj.state),
    raidDevices,
    workingDevices,
    failedDevices: toCount(obj.failedDevices),
    spareDevices: toCount(obj.spareDevices),
    // The payload flag can never hide a missing member.
    degraded: obj.degraded === true || workingDevices < raidDevices,
    sizeBlocks: Math.max(0, toNumber(obj.sizeBlocks)),
    rebuild: parseMdraidRebuild(obj.rebuild),
    devices,
  };
}

/** Tolerant parser for one host entry. Hosts with no id and no name are dropped. */
export function parseMdraidHost(raw: unknown): MdraidHost | null {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const hostname = toText(obj.hostname) || hostId;
  if (!hostId && !hostname) return null;

  const arrays = Array.isArray(obj.arrays)
    ? obj.arrays.map(parseMdraidArray).filter((array): array is MdraidArray => array !== null)
    : [];

  return {
    hostId: hostId || hostname,
    hostname,
    datacenter: toText(obj.datacenter) || undefined,
    arrays,
    warnings: toTextList(obj.warnings),
  };
}

/** Totals recomputed from the hosts, used when the daemon omits them. */
export function computeMdraidTotals(hosts: MdraidHost[]): MdraidTotals {
  const totals: MdraidTotals = { ...EMPTY_MDRAID_TOTALS, hosts: hosts.length };
  for (const host of hosts) {
    if (host.arrays.length > 0) totals.hostsWithArrays += 1;
    totals.arrays += host.arrays.length;
    for (const array of host.arrays) {
      if (array.degraded) totals.degraded += 1;
      if (array.rebuild) totals.rebuilding += 1;
      totals.failedDevices += array.failedDevices;
    }
  }
  totals.healthy = Math.max(0, totals.arrays - totals.degraded);
  return totals;
}

/**
 * Tolerant normalizer for the `/api/mdraid` payload. Never throws: a daemon
 * that is down, returns HTML or omits fields all collapse to an empty overview.
 */
export function parseMdraidResponse(raw: unknown): MdraidData {
  const obj = asRecord(raw);
  const hosts = Array.isArray(obj.hosts)
    ? obj.hosts.map(parseMdraidHost).filter((host): host is MdraidHost => host !== null)
    : [];

  const computed = computeMdraidTotals(hosts);
  const totalsRaw = asRecord(obj.totals);
  const pick = (key: keyof MdraidTotals): number =>
    Math.max(0, Math.round(toNumber(totalsRaw[key]))) || computed[key];

  return {
    hosts,
    totals: {
      hosts: pick('hosts'),
      hostsWithArrays: pick('hostsWithArrays'),
      arrays: pick('arrays'),
      degraded: pick('degraded'),
      rebuilding: pick('rebuilding'),
      failedDevices: pick('failedDevices'),
      healthy: pick('healthy'),
    },
    warnings: toTextList(obj.warnings),
  };
}

/** `sizeBlocks` is 1 KiB kernel blocks; format it as a human size. */
export function formatMdraidSize(sizeBlocks: number): string {
  if (!Number.isFinite(sizeBlocks) || sizeBlocks <= 0) return '';
  const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let value = sizeBlocks;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  const text = Number.isInteger(value) ? String(value) : value.toFixed(1);
  return `${text} ${units[unit]}`;
}

/** One line of rebuild progress: action, percent, speed and remaining time. */
export function formatMdraidRebuild(rebuild: MdraidRebuild): string {
  const parts = [rebuild.action || 'rebuild'];
  if (rebuild.percent > 0) parts.push(`${rebuild.percent.toFixed(1)}%`);
  if (rebuild.speed) parts.push(rebuild.speed);
  if (rebuild.finishMinutes > 0) parts.push(`${Math.round(rebuild.finishMinutes)} min left`);
  return parts.join(' · ');
}

/** Worst condition of one array: an inactive/empty array is critical. */
export function arraySeverity(array: MdraidArray): MdraidSeverity {
  const inactive = array.state.some(word => /inactive/i.test(word));
  if (inactive || (array.raidDevices > 0 && array.workingDevices === 0)) return 'critical';
  if (array.degraded) return 'warning';
  return 'ok';
}

const SEVERITY_RANK: Record<MdraidSeverity, number> = { ok: 0, warning: 1, critical: 2 };

/** Worst condition across a host's arrays (ok when it has none). */
export function hostSeverity(host: MdraidHost): MdraidSeverity {
  let worst: MdraidSeverity = 'ok';
  for (const array of host.arrays) {
    const severity = arraySeverity(array);
    if (SEVERITY_RANK[severity] > SEVERITY_RANK[worst]) worst = severity;
  }
  return worst;
}

const SEVERITY_CARD: Record<MdraidSeverity, string> = {
  ok: 'border-[#26293c]',
  warning: 'border-[#ffd580]/40',
  critical: 'border-[#ffb4ab]/40',
};

const SEVERITY_TEXT: Record<MdraidSeverity, string> = {
  ok: 'text-[#7ee787]',
  warning: 'text-[#ffd580]',
  critical: 'text-[#ffb4ab]',
};

const SEVERITY_BADGE: Record<MdraidSeverity, string> = {
  ok: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/30',
  warning: 'bg-[#3a2a12] text-[#ffd580] border-[#ffd580]/30',
  critical: 'bg-[#3a1618] text-[#ffb4ab] border-[#ffb4ab]/30',
};

const retryButtonClass =
  'px-2.5 py-1 rounded text-[11px] font-mono border border-[#26293c] bg-[#171a2d] text-[#dfe1fa] hover:border-[#b0c9ff] cursor-pointer';

/**
 * Presentational mdraid overview. Takes already-parsed data plus
 * loading/error flags and a retry callback so it renders (and is asserted)
 * without a DOM, fetch or effects.
 */
export const MdraidOverview: React.FC<{
  data: MdraidData;
  loading?: boolean;
  error?: string;
  onRetry?: () => void;
}> = ({ data, loading = false, error = '', onRetry }) => {
  const stats = [
    { label: 'Arrays', value: data.totals.arrays, tone: 'text-[#b0c9ff]' },
    { label: 'Degraded', value: data.totals.degraded, tone: 'text-[#ffb4ab]' },
    { label: 'Rebuilding', value: data.totals.rebuilding, tone: 'text-[#79c0ff]' },
    { label: 'Failed devices', value: data.totals.failedDevices, tone: 'text-[#ffb4ab]' },
    { label: 'Hosts', value: data.totals.hosts, tone: 'text-[#8cd6cb]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="mdraid-view">
      {/* Aggregate stats */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">storage</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Software RAID
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
          <span className="text-[10px] font-mono text-[#8d909b]">
            {data.totals.hostsWithArrays} host{data.totals.hostsWithArrays === 1 ? '' : 's'} with arrays
          </span>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.label}
              data-testid={`mdraid-stat-${stat.label.toLowerCase().replace(/\s+/g, '-')}`}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.tone}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {/* Aggregated warnings: malformed sections, mdstat parse warnings, ... */}
      {data.warnings.length > 0 && (
        <div
          data-testid="mdraid-warnings"
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-1.5"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Warnings ({data.warnings.length})
            </h2>
          </div>
          <ul className="flex flex-col gap-1 font-mono text-[11px] text-[#c3c6d2]">
            {data.warnings.map((warning, index) => (
              <li key={`${index}:${warning}`} className="truncate" title={warning}>
                {warning}
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* Host cards */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        {loading ? (
          <div
            data-testid="mdraid-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading software RAID state from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="mdraid-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center justify-between gap-2"
          >
            <span className="flex items-center gap-2 min-w-0">
              <span className="material-symbols-outlined text-[16px]">error</span>
              <span className="truncate" title={error}>
                {error}
              </span>
            </span>
            {onRetry && (
              <button type="button" onClick={onRetry} data-testid="mdraid-retry" className={retryButtonClass}>
                Retry
              </button>
            )}
          </div>
        ) : data.hosts.length === 0 ? (
          <div
            data-testid="mdraid-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] flex flex-col items-center gap-3"
          >
            <span>
              No host has reported software RAID data yet. A host appears once the read-only storage/mdraid
              plugin has cached its /proc/mdstat state.
            </span>
            {onRetry && (
              <button type="button" onClick={onRetry} data-testid="mdraid-retry" className={retryButtonClass}>
                Retry
              </button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-3">
            {data.hosts.map(host => {
              const severity = hostSeverity(host);
              return (
                <div
                  key={host.hostId}
                  data-testid="mdraid-host-card"
                  data-host-id={host.hostId}
                  className={`rounded-lg bg-[#171a2d] border ${SEVERITY_CARD[severity]} p-3 flex flex-col gap-2`}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span className={`material-symbols-outlined text-[16px] ${SEVERITY_TEXT[severity]}`}>
                        {severity === 'ok' ? 'storage' : 'warning'}
                      </span>
                      <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={host.hostname}>
                        {host.hostname}
                      </span>
                      <span className="px-1.5 py-0.5 rounded text-[9px] font-mono bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
                        {host.datacenter || 'no datacenter'}
                      </span>
                    </div>
                    <span className="text-[10px] font-mono text-[#8d909b]">
                      {host.arrays.length} array{host.arrays.length === 1 ? '' : 's'}
                    </span>
                  </div>

                  {host.arrays.length === 0 ? (
                    <div className="text-[11px] font-mono text-[#8d909b] px-1 py-2">No md arrays reported.</div>
                  ) : (
                    <div className="flex flex-col divide-y divide-[#26293c]/60">
                      {host.arrays.map(array => {
                        const arraySeverityValue = arraySeverity(array);
                        return (
                          <div
                            key={array.name}
                            data-testid="mdraid-array-row"
                            data-array-name={array.name}
                            className="py-2 first:pt-0 last:pb-0 flex flex-col gap-1.5"
                          >
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-[11px] font-mono font-bold text-[#dfe1fa]">{array.name}</span>
                              {array.level && (
                                <span className="px-1.5 py-0.5 rounded text-[9px] font-mono uppercase bg-[#21262d] text-[#8d909b] border border-[#30363d]">
                                  {array.level}
                                </span>
                              )}
                              {array.state.map(word => (
                                <span
                                  key={word}
                                  data-testid="mdraid-state-badge"
                                  className="px-1.5 py-0.5 rounded text-[9px] font-mono uppercase bg-[#16283a] text-[#79c0ff] border border-[#79c0ff]/30"
                                >
                                  {word}
                                </span>
                              ))}
                              <span
                                data-testid="mdraid-redundancy"
                                className={`text-[10px] font-mono ${array.degraded ? 'text-[#ffd580]' : 'text-[#8d909b]'}`}
                              >
                                [{array.workingDevices}/{array.raidDevices}]
                              </span>
                              <span
                                data-testid="mdraid-array-severity"
                                className={`px-1.5 py-0.5 rounded text-[9px] font-mono uppercase border ${SEVERITY_BADGE[arraySeverityValue]}`}
                              >
                                {array.degraded ? 'degraded' : arraySeverityValue}
                              </span>
                              {formatMdraidSize(array.sizeBlocks) && (
                                <span className="text-[10px] font-mono text-[#8d909b]">
                                  {formatMdraidSize(array.sizeBlocks)}
                                </span>
                              )}
                            </div>

                            {array.rebuild && (
                              <div data-testid="mdraid-rebuild" className="flex flex-col gap-1">
                                <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#79c0ff]">
                                  <span>{formatMdraidRebuild(array.rebuild)}</span>
                                </div>
                                <div className="h-1 rounded bg-[#26293c] overflow-hidden">
                                  <div
                                    className="h-full bg-[#79c0ff]"
                                    style={{ width: `${Math.max(0, Math.min(100, array.rebuild.percent))}%` }}
                                  />
                                </div>
                              </div>
                            )}

                            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[10px] font-mono text-[#8d909b]">
                              <span data-testid="mdraid-member-counts">
                                {array.failedDevices} failed · {array.spareDevices} spare
                              </span>
                              {array.devices.map(member => (
                                <span
                                  key={`${member.slot}:${member.device}`}
                                  data-testid="mdraid-member"
                                  data-member-device={member.device}
                                  className={`px-1.5 py-0.5 rounded border ${
                                    member.failed
                                      ? 'bg-[#3a1618] text-[#ffb4ab] border-[#ffb4ab]/30'
                                      : member.spare
                                        ? 'bg-[#16283a] text-[#79c0ff] border-[#79c0ff]/30'
                                        : 'bg-[#171a2d] text-[#c3c6d2] border-[#26293c]'
                                  }`}
                                  title={`slot ${member.slot}${member.failed ? ' · failed' : member.spare ? ' · spare' : ''}`}
                                >
                                  {member.device}
                                </span>
                              ))}
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  )}

                  {host.warnings.length > 0 && (
                    <ul
                      data-testid="mdraid-host-warnings"
                      className="flex flex-col gap-1 border-t border-[#26293c]/60 pt-2 font-mono text-[10px] text-[#ffd580]"
                    >
                      {host.warnings.map((warning, index) => (
                        <li key={`${index}:${warning}`} className="truncate" title={warning}>
                          {warning}
                        </li>
                      ))}
                    </ul>
                  )}
                </div>
              );
            })}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'} · {data.totals.arrays} array
            {data.totals.arrays === 1 ? '' : 's'} · {data.totals.healthy} healthy
          </span>
          <span>Read-only • gathered from cached /proc/mdstat state • no host is probed</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Datacenter-level software RAID page. Fetches once from the read-only daemon
 * route and renders {@link MdraidOverview}; the fetch stays inside the effect
 * so the view is SSR-safe.
 */
export const MdraidView: React.FC = () => {
  const [data, setData] = useState<MdraidData>(EMPTY_MDRAID_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError('');

    safeFetchJson<unknown>('/api/mdraid', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load software RAID state from the daemon');
        setLoading(false);
        return;
      }
      setData(parseMdraidResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, [attempt]);

  return (
    <MdraidOverview
      data={data}
      loading={loading}
      error={error}
      onRetry={() => setAttempt(previous => previous + 1)}
    />
  );
};

export default MdraidView;
